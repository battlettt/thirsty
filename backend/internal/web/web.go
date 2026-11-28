// Package web serves the dashboard and its JSON API.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/battlettt/thirsty/backend/internal/alert"
	"github.com/battlettt/thirsty/backend/internal/ingest"
	"github.com/battlettt/thirsty/backend/internal/predict"
	"github.com/battlettt/thirsty/backend/internal/store"
)

//go:embed static
var static embed.FS

// OTAPublisher posts a retained firmware offer for a device.
type OTAPublisher func(ctx context.Context, device string, offer []byte) error

type Server struct {
	Store      *store.Store
	Engine     alert.Engine
	Stats      *ingest.Stats
	AdminToken string
	PublishOTA OTAPublisher
	Log        *slog.Logger
}

var deviceID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(static, "static")
	mux.Handle("GET /", http.FileServerFS(sub))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Store.DB.Ping(r.Context()); err != nil {
			http.Error(w, "db down", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /api/devices", s.devices)
	mux.HandleFunc("GET /api/devices/{id}/history", s.history)
	mux.HandleFunc("GET /api/alerts", s.alerts)
	mux.HandleFunc("GET /api/stats", s.stats)
	mux.HandleFunc("POST /api/devices/{id}/ota", s.ota)
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

type forecastJSON struct {
	State     string     `json:"state"`
	Level     float64    `json:"level"`
	CrossAt   *time.Time `json:"cross_at"`
	Lambda    float64    `json:"lambda_per_hour"`
	Basis     string     `json:"basis"`
	At        time.Time  `json:"at"`
	Threshold float64    `json:"threshold"`
	Residual  float64    `json:"residual"`
}

type deviceJSON struct {
	store.Device
	Forecast forecastJSON `json:"forecast"`
}

func (s *Server) forecast(ctx context.Context, d store.Device) (forecastJSON, error) {
	pts, err := s.Store.Moisture(ctx, d.ID, d.LastSeen.Add(-7*24*time.Hour))
	if err != nil {
		return forecastJSON{}, err
	}
	st, err := s.Store.LoadState(ctx, d.ID)
	if err != nil {
		return forecastJSON{}, err
	}
	fc := predict.Predict(pts, s.Engine.Predict, s.Engine.Method, st.PriorLambda)
	out := forecastJSON{State: fc.State, Level: fc.Level, Lambda: fc.Rate, Basis: fc.Basis,
		At: d.LastSeen, Threshold: s.Engine.Predict.Threshold, Residual: s.Engine.Predict.Residual}
	if !fc.CrossAt.IsZero() {
		out.CrossAt = &fc.CrossAt
	}
	return out, nil
}

func (s *Server) devices(w http.ResponseWriter, r *http.Request) {
	ds, err := s.Store.Devices(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]deviceJSON, 0, len(ds))
	for _, d := range ds {
		fc, err := s.forecast(r.Context(), d)
		if err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, deviceJSON{d, fc})
	}
	writeJSON(w, out)
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !deviceID.MatchString(id) {
		http.Error(w, "bad device id", http.StatusBadRequest)
		return
	}
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours <= 0 || hours > 24*90 {
		hours = 96
	}
	to := time.Now()
	if v := r.URL.Query().Get("to"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			to = t
		}
	}
	h, err := s.Store.History(r.Context(), id, to.Add(-time.Duration(hours)*time.Hour), to)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, h)
}

func (s *Server) alerts(w http.ResponseWriter, r *http.Request) {
	dev := r.URL.Query().Get("device")
	if dev != "" && !deviceID.MatchString(dev) {
		http.Error(w, "bad device id", http.StatusBadRequest)
		return
	}
	a, err := s.Store.Alerts(r.Context(), dev, 50)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, a)
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]int64{
		"messages":      s.Stats.Messages.Load(),
		"rejected":      s.Stats.Rejected.Load(),
		"inserted":      s.Stats.Inserted.Load(),
		"duplicates":    s.Stats.Duplicates.Load(),
		"alerts":        s.Stats.Alerts.Load(),
		"notify_errors": s.Stats.NotifyErrors.Load(),
	})
}

// ota publishes a retained firmware offer. The device decides for itself
// whether to take it (version, battery) and verifies the image's SHA-256.
func (s *Server) ota(w http.ResponseWriter, r *http.Request) {
	if s.AdminToken == "" || r.Header.Get("Authorization") != "Bearer "+s.AdminToken {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := r.PathValue("id")
	if !deviceID.MatchString(id) {
		http.Error(w, "bad device id", http.StatusBadRequest)
		return
	}
	var offer struct {
		Version string `json:"version"`
		URL     string `json:"url"`
		SHA256  string `json:"sha256"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&offer); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(offer.Version) ||
		!regexp.MustCompile(`^https://\S{1,180}$`).MatchString(offer.URL) ||
		!regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(offer.SHA256) {
		http.Error(w, "offer needs version x.y.z, an https url and a lowercase sha256", http.StatusBadRequest)
		return
	}
	body, _ := json.Marshal(offer)
	if err := s.PublishOTA(r.Context(), id, body); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.Log.Error("api", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
