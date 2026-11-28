package predict

import (
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

// curve samples m(t) = 5 + (m0-5) e^{-lambda t} every 15 minutes for hours h.
func curve(m0, lambda, hours float64, from time.Time) []Point {
	var p []Point
	for t := 0.0; t <= hours; t += 0.25 {
		p = append(p, Point{from.Add(time.Duration(t * float64(time.Hour))), 5 + (m0-5)*math.Exp(-lambda*t)})
	}
	return p
}

func TestExponentialRecoversTheCurve(t *testing.T) {
	c := DefaultConfig()
	lambda := 0.02
	pts := curve(80, lambda, 30, t0)
	f := Predict(pts, c, Exponential, 0)
	if f.State != StateDrying || f.Basis != "fit" {
		t.Fatalf("got %+v", f)
	}
	if math.Abs(f.Rate-lambda) > 1e-6 {
		t.Fatalf("lambda %.5f, want %.5f", f.Rate, lambda)
	}
	want := t0.Add(time.Duration(math.Log(75.0/25.0) / lambda * float64(time.Hour)))
	if d := f.CrossAt.Sub(want); d.Abs() > time.Minute {
		t.Fatalf("cross %s, want %s", f.CrossAt, want)
	}
}

func TestLinearIsEarlyOnACurve(t *testing.T) {
	// The reason the exponential exists: a straight line through a slowing
	// curve says "dry" too soon.
	pts := curve(80, 0.02, 30, t0)
	lin := Predict(pts, DefaultConfig(), Linear, 0)
	exp := Predict(pts, DefaultConfig(), Exponential, 0)
	if !lin.CrossAt.Before(exp.CrossAt.Add(-6 * time.Hour)) {
		t.Fatalf("linear %s, exponential %s", lin.CrossAt, exp.CrossAt)
	}
}

func TestWateringStartsANewCycle(t *testing.T) {
	c := DefaultConfig()
	pts := curve(80, 0.03, 40, t0)
	w := pts[len(pts)-1].T.Add(15 * time.Minute)
	pts = append(pts, curve(78, 0.03, 4, w)...)
	if i := LastWatering(pts, c); i < 0 || !pts[i].T.Equal(w) {
		t.Fatalf("watering at %d", i)
	}
	// Only 4 hours into the new cycle: no fit yet, and no history.
	if f := Predict(pts, c, Exponential, 0); f.State != StateLearning || !f.WateredAt.Equal(w) {
		t.Fatalf("got %+v", f)
	}
	// With last cycle's rate it can still forecast.
	f := Predict(pts, c, Exponential, 0.03)
	if f.State != StateDrying || f.Basis != "prior" {
		t.Fatalf("got %+v", f)
	}
}

func TestNoiseIsNotAWatering(t *testing.T) {
	pts := curve(60, 0.01, 48, t0)
	for i := range pts {
		pts[i].M += []float64{-1.5, 0.8, 1.9, -0.4, 0}[i%5] // probe noise, a few %
	}
	if i := LastWatering(pts, DefaultConfig()); i != -1 {
		t.Fatalf("noise read as watering at %d", i)
	}
}

func TestDryAndSteady(t *testing.T) {
	c := DefaultConfig()
	if f := Predict(curve(40, 0.05, 30, t0), c, Exponential, 0); f.State != StateDry {
		t.Fatalf("want dry, got %+v", f)
	}
	flat := curve(60, 0, 30, t0)
	if f := Predict(flat, c, Exponential, 0); f.State != StateSteady {
		t.Fatalf("want steady, got %+v", f)
	}
	if f := Predict(nil, c, Exponential, 0); f.State != StateLearning {
		t.Fatal("empty")
	}
}
