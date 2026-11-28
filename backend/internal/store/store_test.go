package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/battlettt/thirsty/backend/internal/alert"
	"github.com/battlettt/thirsty/backend/internal/reading"
)

// Runs against a real TimescaleDB when TEST_DATABASE_URL is set (CI does).
func open(t *testing.T) *Store {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil { // idempotent
		t.Fatal(err)
	}
	s.DB.Exec(ctx, `TRUNCATE readings, devices, alerts, alert_state`)
	return s
}

func TestInsertDedupesAndQueries(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	t0 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	var b reading.Batch
	b.Device, b.Firmware = "fern-01", "1.0.0"
	for i := 0; i < 8; i++ {
		b.Readings = append(b.Readings, reading.Reading{Device: "fern-01", TS: t0.Add(time.Duration(i) * 15 * time.Minute),
			Moisture: 50 - float64(i), TempC: 21, RH: 50, Lux: 900, BatteryMV: 3950})
	}
	b.Readings[3].Flags = reading.SoilErr
	n, err := s.Insert(ctx, b)
	if err != nil || n != 8 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	n, err = s.Insert(ctx, b)
	if err != nil || n != 0 {
		t.Fatalf("resend stored %d rows (err %v)", n, err)
	}
	pts, err := s.Moisture(ctx, "fern-01", t0)
	if err != nil || len(pts) != 7 { // the probe error is not a 0% reading
		t.Fatalf("pts %d err %v", len(pts), err)
	}
	ds, err := s.Devices(ctx)
	if err != nil || len(ds) != 1 || !ds[0].LastSeen.Equal(t0.Add(105*time.Minute)) {
		t.Fatalf("devices %+v err %v", ds, err)
	}
	h, err := s.History(ctx, "fern-01", t0, t0.Add(3*time.Hour))
	if err != nil || len(h) != 8 {
		t.Fatalf("history %d err %v", len(h), err)
	}
	long, err := s.History(ctx, "fern-01", t0.Add(-10*24*time.Hour), t0.Add(3*time.Hour))
	if err != nil || len(long) != 2 { // two hourly buckets, from the continuous aggregate
		t.Fatalf("hourly %d err %v", len(long), err)
	}
}

func TestAlertsAtMostOncePerCycle(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	cyc := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	a := alert.Alert{Device: "fern-01", Kind: alert.WaterSoon, At: cyc.Add(30 * time.Hour), Cycle: cyc,
		CrossAt: cyc.Add(50 * time.Hour), Moisture: 41, Message: "soon"}
	st := alert.State{Cycle: cyc, SentSoon: true, PriorLambda: 0.02}
	fresh, err := s.SaveAlerts(ctx, "fern-01", st, []alert.Alert{a})
	if err != nil || len(fresh) != 1 {
		t.Fatalf("fresh %d err %v", len(fresh), err)
	}
	fresh, err = s.SaveAlerts(ctx, "fern-01", st, []alert.Alert{a})
	if err != nil || len(fresh) != 0 {
		t.Fatalf("replayed alert was new again: %d %v", len(fresh), err)
	}
	got, err := s.LoadState(ctx, "fern-01")
	if err != nil || !got.Cycle.Equal(cyc) || !got.SentSoon || got.PriorLambda != 0.02 {
		t.Fatalf("state %+v err %v", got, err)
	}
	if err := s.MarkDelivered(ctx, a, ""); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Alerts(ctx, "", 10)
	if err != nil || len(rows) != 1 || rows[0].DeliveredAt == nil {
		t.Fatalf("alerts %+v err %v", rows, err)
	}
}
