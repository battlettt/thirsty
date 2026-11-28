package notify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"strings"
	"testing"
	"time"

	"github.com/battlettt/thirsty/backend/internal/alert"
)

var a = alert.Alert{Device: "fern-01", Kind: alert.WaterSoon, At: time.Unix(1795000000, 0), Moisture: 41,
	CrossAt: time.Unix(1795036000, 0), Message: "fern-01 will need water in about 10 hours"}

func TestNtfy(t *testing.T) {
	var got *http.Request
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()
	if err := (Ntfy{URL: srv.URL + "/plants", Token: "tk"}).Notify(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/plants" || got.Header.Get("Title") != "Water soon: fern-01" ||
		got.Header.Get("Authorization") != "Bearer tk" || body != a.Message {
		t.Fatalf("path %s headers %v body %q", got.URL.Path, got.Header, body)
	}
}

func TestWebhookErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Content-Type"), "json") {
			t.Error("content type")
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	if err := (Webhook{URL: srv.URL}).Notify(context.Background(), a); err == nil {
		t.Fatal("502 treated as success")
	}
}

func TestSMTPMessage(t *testing.T) {
	var msg string
	s := SMTP{Addr: "mail:587", From: "plants@home", To: "me@home",
		send: func(addr string, _ smtp.Auth, from string, to []string, m []byte) error {
			msg = string(m)
			return nil
		}}
	if err := s.Notify(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "Subject: Water soon: fern-01") || !strings.Contains(msg, a.Message) {
		t.Fatal(msg)
	}
}

type failing struct{}

func (failing) Name() string                              { return "broken" }
func (failing) Notify(context.Context, alert.Alert) error { return errors.New("down") }

type counting struct{ n int }

func (c *counting) Name() string                              { return "count" }
func (c *counting) Notify(context.Context, alert.Alert) error { c.n++; return nil }

func TestMultiKeepsGoing(t *testing.T) {
	c := &counting{}
	err := Multi{failing{}, c}.Notify(context.Background(), a)
	if err == nil || c.n != 1 || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("err %v, delivered %d", err, c.n)
	}
}
