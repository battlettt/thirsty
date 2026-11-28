// Command thirsty is the backend: it subscribes to every device's readings on
// the MQTT broker, stores them in TimescaleDB, runs the alert engine after
// each batch, sends notifications, and serves the dashboard.
//
// Configuration is by environment variable (see deploy/docker-compose.yml).
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/battlettt/thirsty/backend/internal/alert"
	"github.com/battlettt/thirsty/backend/internal/ingest"
	"github.com/battlettt/thirsty/backend/internal/notify"
	"github.com/battlettt/thirsty/backend/internal/store"
	"github.com/battlettt/thirsty/backend/internal/web"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func notifiers(log *slog.Logger) notify.Notifier {
	m := notify.Multi{notify.Log{L: log}}
	if u := os.Getenv("NTFY_URL"); u != "" {
		m = append(m, notify.Ntfy{URL: u, Token: os.Getenv("NTFY_TOKEN")})
	}
	if u := os.Getenv("WEBHOOK_URL"); u != "" {
		m = append(m, notify.Webhook{URL: u})
	}
	if a := os.Getenv("SMTP_ADDR"); a != "" {
		m = append(m, notify.SMTP{Addr: a, User: os.Getenv("SMTP_USER"), Password: os.Getenv("SMTP_PASSWORD"),
			From: os.Getenv("SMTP_FROM"), To: os.Getenv("SMTP_TO")})
	}
	return m
}

func tlsConfig(dir string) (*tls.Config, error) {
	ca, err := os.ReadFile(dir + "/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("bad CA certificate")
	}
	cert, err := tls.LoadX509KeyPair(dir+"/ingest.crt", dir+"/ingest.key")
	if err != nil {
		return nil, err
	}
	return &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	loc, err := time.LoadLocation(env("TZ_DISPLAY", "America/Toronto"))
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, env("DATABASE_URL", "postgres://thirsty:thirsty@localhost:5432/thirsty"))
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	engine := alert.NewEngine(loc)
	h := &ingest.Handler{Repo: st, Engine: engine, Notifier: notifiers(log), Log: log, Now: time.Now}

	tc, err := tlsConfig(env("CERT_DIR", "/certs"))
	if err != nil {
		return fmt.Errorf("certificates: %w", err)
	}
	// One goroutine handles messages in order, so batches from a device that
	// is catching up are evaluated oldest first. A message is acknowledged
	// only after it is committed: if the database is down, ingest waits and
	// the broker holds the backlog in this persistent session.
	msgs := make(chan mqtt.Message, 256)
	opts := mqtt.NewClientOptions().
		AddBroker(env("MQTT_URL", "ssl://localhost:8883")).
		SetClientID("thirsty-ingest").
		SetTLSConfig(tc).
		SetCleanSession(false).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(2 * time.Second).
		SetOrderMatters(false).
		SetAutoAckDisabled(true).
		SetOnConnectHandler(func(c mqtt.Client) {
			log.Info("mqtt connected")
			c.Subscribe("thirsty/+/up", 1, func(_ mqtt.Client, m mqtt.Message) { msgs <- m })
		}).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) { log.Warn("mqtt connection lost", "err", err) })
	client := mqtt.NewClient(opts)
	client.Connect()

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-msgs:
				for wait := time.Second; ; wait = min(wait*2, 30*time.Second) {
					err := h.Handle(ctx, m.Topic(), m.Payload())
					if err == nil || errors.Is(err, ingest.ErrRejected) {
						m.Ack()
						break
					}
					log.Error("ingest failed, retrying", "topic", m.Topic(), "err", err, "in", wait)
					select {
					case <-ctx.Done():
						return
					case <-time.After(wait):
					}
				}
			}
		}
	}()

	srv := &web.Server{
		Store: st, Engine: engine, Stats: &h.Stats, Log: log,
		AdminToken: os.Getenv("ADMIN_TOKEN"),
		PublishOTA: func(ctx context.Context, device string, offer []byte) error {
			t := client.Publish("thirsty/"+device+"/ota", 1, true, offer)
			if !t.WaitTimeout(5 * time.Second) {
				return errors.New("publish timeout")
			}
			return t.Error()
		},
	}
	hs := &http.Server{Addr: env("HTTP_ADDR", ":8080"), Handler: srv.Routes(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hs.Shutdown(sc)
		client.Disconnect(250)
	}()
	var channels []string
	for _, n := range h.Notifier.(notify.Multi) {
		channels = append(channels, n.Name())
	}
	log.Info("listening", "addr", hs.Addr, "notify", strings.Join(channels, ","))
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
