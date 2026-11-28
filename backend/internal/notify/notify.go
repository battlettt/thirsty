// Package notify delivers alerts. Text messages need a paid gateway account
// (Twilio and the like), so the default channel is ntfy: free, open source,
// push notifications to the ntfy phone app, and self-hostable (docker compose
// runs one). Email over SMTP and a generic webhook are the other channels.
// An SMS channel is one more Notifier: nothing else would change.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/smtp"
	"strings"
	"time"

	"github.com/battlettt/thirsty/backend/internal/alert"
)

type Notifier interface {
	Notify(ctx context.Context, a alert.Alert) error
	Name() string
}

// ---------------------------------------------------------------- ntfy

// Ntfy posts to an ntfy topic (https://ntfy.sh/<topic> or a self-hosted
// server). Anyone who knows a topic name on the public server can read it,
// so use a long random one, or self-host with access control.
type Ntfy struct {
	URL    string // e.g. http://ntfy/thirsty-7f3a...
	Token  string // optional access token for a protected server
	Client *http.Client
}

func (n Ntfy) Name() string { return "ntfy" }

func (n Ntfy) Notify(ctx context.Context, a alert.Alert) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.URL, strings.NewReader(a.Message))
	if err != nil {
		return err
	}
	title, prio, tags := "Water soon", "default", "potted_plant"
	switch a.Kind {
	case alert.Dry:
		title, prio, tags = "Thirsty plant", "high", "potted_plant,warning"
	case alert.BatteryLow:
		title, prio, tags = "Battery low", "low", "battery"
	}
	req.Header.Set("Title", title+": "+a.Device)
	req.Header.Set("Priority", prio)
	req.Header.Set("Tags", tags)
	if n.Token != "" {
		req.Header.Set("Authorization", "Bearer "+n.Token)
	}
	return do(n.Client, req)
}

// -------------------------------------------------------------- webhook

type Webhook struct {
	URL    string
	Client *http.Client
}

func (w Webhook) Name() string { return "webhook" }

func (w Webhook) Notify(ctx context.Context, a alert.Alert) error {
	body, _ := json.Marshal(map[string]any{
		"device": a.Device, "kind": a.Kind, "at": a.At, "moisture": a.Moisture,
		"cross_at": nullTime(a.CrossAt), "message": a.Message,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return do(w.Client, req)
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func do(c *http.Client, req *http.Request) error {
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", req.URL.Host, resp.StatusCode)
	}
	return nil
}

// ----------------------------------------------------------------- email

type SMTP struct {
	Addr     string // host:port, STARTTLS is used when the server offers it
	User     string
	Password string
	From, To string
	send     func(addr string, a smtp.Auth, from string, to []string, msg []byte) error
}

func (s SMTP) Name() string { return "email" }

func (s SMTP) Notify(ctx context.Context, a alert.Alert) error {
	host := strings.Split(s.Addr, ":")[0]
	var auth smtp.Auth
	if s.User != "" {
		auth = smtp.PlainAuth("", s.User, s.Password, host)
	}
	subject := map[string]string{alert.WaterSoon: "Water soon", alert.Dry: "Thirsty plant", alert.BatteryLow: "Battery low"}[a.Kind]
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s: %s\r\n\r\n%s\r\n", s.From, s.To, subject, a.Device, a.Message)
	send := s.send
	if send == nil {
		send = smtp.SendMail
	}
	return send(s.Addr, auth, s.From, []string{s.To}, []byte(msg))
}

// ------------------------------------------------------------------- log

type Log struct{ L *slog.Logger }

func (l Log) Name() string { return "log" }
func (l Log) Notify(_ context.Context, a alert.Alert) error {
	l.L.Info("alert", "device", a.Device, "kind", a.Kind, "message", a.Message)
	return nil
}

// ----------------------------------------------------------------- fanout

// Multi sends to every channel and reports the ones that failed. One broken
// channel does not stop the others.
type Multi []Notifier

func (m Multi) Name() string { return "multi" }

func (m Multi) Notify(ctx context.Context, a alert.Alert) error {
	var errs []error
	for _, n := range m {
		if err := n.Notify(ctx, a); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", n.Name(), err))
		}
	}
	return errors.Join(errs...)
}
