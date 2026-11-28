// Package ingest turns one MQTT message into stored readings, an updated
// forecast and, when it is time, a notification.
package ingest

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/battlettt/thirsty/backend/internal/alert"
	"github.com/battlettt/thirsty/backend/internal/notify"
	"github.com/battlettt/thirsty/backend/internal/predict"
	"github.com/battlettt/thirsty/backend/internal/reading"
)

type Repo interface {
	Insert(ctx context.Context, b reading.Batch) (int, error)
	Moisture(ctx context.Context, device string, since time.Time) ([]predict.Point, error)
	LoadState(ctx context.Context, device string) (alert.State, error)
	SaveAlerts(ctx context.Context, device string, st alert.State, alerts []alert.Alert) ([]alert.Alert, error)
	MarkDelivered(ctx context.Context, a alert.Alert, errText string) error
}

type Stats struct {
	Messages, Rejected, Inserted, Duplicates, Alerts, NotifyErrors atomic.Int64
}

type Handler struct {
	Repo     Repo
	Engine   alert.Engine
	Notifier notify.Notifier
	Log      *slog.Logger
	Now      func() time.Time
	Stats    Stats
}

// ErrRejected marks a message that can never succeed (bad payload). The
// caller acknowledges it so it is not redelivered forever.
var ErrRejected = errors.New("rejected")

func (h *Handler) Handle(ctx context.Context, topic string, payload []byte) error {
	h.Stats.Messages.Add(1)
	b, err := reading.Parse(topic, payload, h.Now())
	if err != nil {
		h.Stats.Rejected.Add(1)
		h.Log.Warn("rejected message", "topic", topic, "err", err)
		return errors.Join(ErrRejected, err)
	}
	n, err := h.Repo.Insert(ctx, b)
	if err != nil {
		return err
	}
	h.Stats.Inserted.Add(int64(n))
	h.Stats.Duplicates.Add(int64(len(b.Readings) - n))
	if b.Dropped > 0 {
		h.Log.Warn("device lost readings to a full buffer", "device", b.Device, "dropped", b.Dropped)
	}

	last := b.Readings[len(b.Readings)-1]
	pts, err := h.Repo.Moisture(ctx, b.Device, last.TS.Add(-7*24*time.Hour))
	if err != nil {
		return err
	}
	// Evaluate only up to this batch's last reading. During catch-up after an
	// outage, batches arrive oldest first, so the engine sees time move
	// forward exactly as it would have live.
	for len(pts) > 0 && pts[len(pts)-1].T.After(last.TS) {
		pts = pts[:len(pts)-1]
	}
	st, err := h.Repo.LoadState(ctx, b.Device)
	if err != nil {
		return err
	}
	alerts, st, _ := h.Engine.Evaluate(b.Device, pts, last.BatteryMV, st)
	fresh, err := h.Repo.SaveAlerts(ctx, b.Device, st, alerts)
	if err != nil {
		return err
	}
	for _, a := range fresh {
		h.Stats.Alerts.Add(1)
		h.deliver(ctx, a)
	}
	return nil
}

// deliver tries a few times; the alert is already stored, so a notification
// service outage loses the push, not the alert (it stays on the dashboard
// with its delivery error).
func (h *Handler) deliver(ctx context.Context, a alert.Alert) {
	var err error
	for i, wait := 0, time.Second; i < 3; i, wait = i+1, wait*3 {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = h.Notifier.Notify(cctx, a)
		cancel()
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
	msg := ""
	if err != nil {
		h.Stats.NotifyErrors.Add(1)
		msg = err.Error()
		h.Log.Error("notify failed", "device", a.Device, "kind", a.Kind, "err", err)
	} else {
		h.Log.Info("alert sent", "device", a.Device, "kind", a.Kind, "message", a.Message)
	}
	if err := h.Repo.MarkDelivered(ctx, a, msg); err != nil {
		h.Log.Error("mark delivered", "err", err)
	}
}
