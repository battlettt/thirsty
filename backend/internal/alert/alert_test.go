package alert

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/battlettt/thirsty/backend/internal/predict"
)

var t0 = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

func dryCurve(from time.Time, m0, lambda, hours float64) []predict.Point {
	var p []predict.Point
	for t := 0.0; t <= hours; t += 0.25 {
		p = append(p, predict.Point{T: from.Add(time.Duration(t * float64(time.Hour))), M: 5 + (m0-5)*math.Exp(-lambda*t)})
	}
	return p
}

// replay feeds readings hourly, as the ingest service sees them.
func replay(e Engine, pts []predict.Point, st State) ([]Alert, State) {
	var all []Alert
	for i := 4; i <= len(pts); i += 4 {
		var a []Alert
		a, st, _ = e.Evaluate("fern-01", pts[:i], 3900, st)
		all = append(all, a...)
	}
	return all, st
}

func TestWaterSoonThenDryOncePerCycle(t *testing.T) {
	e := NewEngine(time.UTC)
	// 80% -> 30% at lambda 0.02/h takes ~55 h.
	pts := dryCurve(t0, 80, 0.02, 70)
	alerts, st := replay(e, pts, State{})
	if len(alerts) != 2 || alerts[0].Kind != WaterSoon || alerts[1].Kind != Dry {
		t.Fatalf("got %+v", alerts)
	}
	cross := t0.Add(time.Duration(math.Log(3) / 0.02 * float64(time.Hour)))
	lead := cross.Sub(alerts[0].At)
	if lead < 20*time.Hour || lead > 25*time.Hour {
		t.Fatalf("water_soon %v before crossing, want about 24 h", lead)
	}
	if !strings.Contains(alerts[0].Message, "will need water in about") {
		t.Fatal(alerts[0].Message)
	}

	// Watering starts a new cycle: alerts may fire again, and the old rate is kept as the prior.
	w := pts[len(pts)-1].T.Add(15 * time.Minute)
	more := append(pts, dryCurve(w, 80, 0.02, 70)...)
	alerts2, st2 := replay(e, more, st)
	var soon int
	for _, a := range alerts2 {
		if a.Kind == WaterSoon && a.Cycle.Equal(w) {
			soon++
		}
	}
	if soon != 1 || math.Abs(st2.PriorLambda-0.02) > 1e-3 {
		t.Fatalf("second cycle: %d water_soon, prior %.4f", soon, st2.PriorLambda)
	}
}

func TestSlidingWindowKeepsTheCycle(t *testing.T) {
	// The ingest service only loads a week. When the watering scrolls out of
	// view, the cycle must not "restart" and repeat its alerts.
	e := NewEngine(time.UTC)
	pts := dryCurve(t0, 80, 0.004, 24*12) // a slow pot over 12 days
	var st State
	count := 0
	for i := 4; i <= len(pts); i += 4 {
		lo := 0
		for pts[i-1].T.Sub(pts[lo].T) > 7*24*time.Hour {
			lo++
		}
		var a []Alert
		a, st, _ = e.Evaluate("p", pts[lo:i], 3900, st)
		count += len(a)
	}
	if count != 2 { // water_soon then dry, nothing repeated
		t.Fatalf("%d alerts", count)
	}
}

func TestBatteryLowAtMostWeekly(t *testing.T) {
	e := NewEngine(time.UTC)
	pts := dryCurve(t0, 80, 0.001, 10)
	a, st, _ := e.Evaluate("p", pts, 3500, State{})
	if len(a) != 1 || a[0].Kind != BatteryLow {
		t.Fatalf("got %+v", a)
	}
	a, _, _ = e.Evaluate("p", pts, 3500, st)
	if len(a) != 0 {
		t.Fatal("repeated battery alert")
	}
}
