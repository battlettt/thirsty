package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/battlettt/thirsty/backend/internal/alert"
	"github.com/battlettt/thirsty/backend/internal/predict"
	"github.com/battlettt/thirsty/backend/internal/reading"
)

// memRepo is an in-memory Repo with the same dedupe rules as the database.
type memRepo struct {
	rows       map[string]map[int64]reading.Reading
	state      map[string]alert.State
	alerts     map[string]alert.Alert
	failInsert bool
}

func newMem() *memRepo {
	return &memRepo{rows: map[string]map[int64]reading.Reading{}, state: map[string]alert.State{}, alerts: map[string]alert.Alert{}}
}

func (m *memRepo) Insert(_ context.Context, b reading.Batch) (int, error) {
	if m.failInsert {
		return 0, errors.New("db down")
	}
	if m.rows[b.Device] == nil {
		m.rows[b.Device] = map[int64]reading.Reading{}
	}
	n := 0
	for _, r := range b.Readings {
		if _, ok := m.rows[b.Device][r.TS.Unix()]; !ok {
			m.rows[b.Device][r.TS.Unix()] = r
			n++
		}
	}
	return n, nil
}

func (m *memRepo) Moisture(_ context.Context, dev string, since time.Time) ([]predict.Point, error) {
	var p []predict.Point
	for _, r := range m.rows[dev] {
		if !r.TS.Before(since) && r.HasMoisture() {
			p = append(p, predict.Point{T: r.TS, M: r.Moisture})
		}
	}
	sort.Slice(p, func(i, j int) bool { return p[i].T.Before(p[j].T) })
	return p, nil
}

func (m *memRepo) LoadState(_ context.Context, dev string) (alert.State, error) {
	return m.state[dev], nil
}

func (m *memRepo) SaveAlerts(_ context.Context, dev string, st alert.State, as []alert.Alert) ([]alert.Alert, error) {
	m.state[dev] = st
	var fresh []alert.Alert
	for _, a := range as {
		k := fmt.Sprint(a.Device, a.Kind, a.Cycle.Unix())
		if _, ok := m.alerts[k]; !ok {
			m.alerts[k] = a
			fresh = append(fresh, a)
		}
	}
	return fresh, nil
}

func (m *memRepo) MarkDelivered(context.Context, alert.Alert, string) error { return nil }

type sink struct{ got []alert.Alert }

func (s *sink) Name() string { return "sink" }
func (s *sink) Notify(_ context.Context, a alert.Alert) error {
	s.got = append(s.got, a)
	return nil
}

func batch(dev string, from time.Time, n int, m func(h float64) float64, t0 time.Time) string {
	var rows []string
	for i := 0; i < n; i++ {
		ts := from.Add(time.Duration(i) * 15 * time.Minute)
		h := ts.Sub(t0).Hours()
		rows = append(rows, fmt.Sprintf("[%d,%d,215,500,800,3950,0]", ts.Unix(), int(math.Round(m(h)*10))))
	}
	return fmt.Sprintf(`{"v":1,"id":"%s","fw":"1.0.0","dropped":0,"r":[%s]}`, dev, strings.Join(rows, ","))
}

func handler(repo Repo, s *sink, now time.Time) *Handler {
	return &Handler{Repo: repo, Engine: alert.NewEngine(time.UTC), Notifier: s,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }}
}

func TestOutageCatchUpAlertsOnceAndDedupes(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	curve := func(h float64) float64 { return 5 + 75*math.Exp(-0.02*h) } // dry at ~55 h
	repo, s := newMem(), &sink{}
	h := handler(repo, s, t0.Add(100*time.Hour))
	ctx := context.Background()

	// 20 hours live, hourly.
	for i := 0; i < 20; i++ {
		if err := h.Handle(ctx, "thirsty/fern-01/up", []byte(batch("fern-01", t0.Add(time.Duration(i)*time.Hour), 4, curve, t0))); err != nil {
			t.Fatal(err)
		}
	}
	// A 40-hour outage, then the device catches up in 24-reading batches, oldest first.
	from := t0.Add(20 * time.Hour)
	for i := 0; i < 160; i += 24 {
		n := min(24, 160-i)
		p := batch("fern-01", from.Add(time.Duration(i)*15*time.Minute), n, curve, t0)
		if err := h.Handle(ctx, "thirsty/fern-01/up", []byte(p)); err != nil {
			t.Fatal(err)
		}
		// The PUBACK was lost: the device sends the same batch again.
		if i == 48 {
			if err := h.Handle(ctx, "thirsty/fern-01/up", []byte(p)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := len(repo.rows["fern-01"]); got != 80+160 {
		t.Fatalf("stored %d readings, want 240", got)
	}
	if h.Stats.Duplicates.Load() != 24 {
		t.Fatalf("duplicates %d", h.Stats.Duplicates.Load())
	}
	if len(s.got) != 2 || s.got[0].Kind != alert.WaterSoon || s.got[1].Kind != alert.Dry {
		t.Fatalf("notifications: %+v", s.got)
	}
	// The forecast is made in data time, so the late-arriving water_soon
	// still names a crossing ~1 day after the reading that triggered it.
	if lead := s.got[0].CrossAt.Sub(s.got[0].At); lead < 18*time.Hour || lead > 24*time.Hour {
		t.Fatalf("lead %v", lead)
	}
}

func TestRejectedAndRetryable(t *testing.T) {
	repo, s := newMem(), &sink{}
	h := handler(repo, s, time.Now())
	err := h.Handle(context.Background(), "thirsty/fern-01/up", []byte(`{"v":1,"id":"basil-02","r":[]}`))
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("spoofed id: %v", err)
	}
	repo.failInsert = true
	p := batch("fern-01", time.Now().Add(-time.Hour), 4, func(float64) float64 { return 50 }, time.Now())
	if err := h.Handle(context.Background(), "thirsty/fern-01/up", []byte(p)); err == nil || errors.Is(err, ErrRejected) {
		t.Fatalf("db outage must be retryable, got %v", err)
	}
}
