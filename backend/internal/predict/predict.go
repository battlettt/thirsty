// Package predict forecasts when a pot will cross its dry threshold.
//
// Soil in a pot dries by evapotranspiration, and the drier it gets the more
// tightly the remaining water is held, so the loss slows down: moisture decays
// roughly exponentially toward a residual level,
//
//	m(t) = residual + (m0 - residual) * exp(-lambda * t)
//
// A straight line through the last day of readings therefore under-estimates
// the time left early in a cycle and over-reacts to one sunny afternoon. This
// package fits the exponential to the whole current drying cycle (everything
// since the last watering), in log space, which averages over the day/night
// rhythm. A new cycle with less than MinFitHours of data borrows the drying
// rate learned from this plant's previous cycle. docs/eval.md compares it
// with the straight line and with plain "alert when dry".
package predict

import (
	"math"
	"sort"
	"time"
)

type Point struct {
	T time.Time
	M float64 // moisture %
}

type Config struct {
	Threshold    float64       // dry below this (%)
	Residual     float64       // where an air-dry pot settles (%)
	WaterJump    float64       // a rise this big within JumpWindow is a watering
	JumpWindow   time.Duration //
	MinFitHours  float64       // need this much of the current cycle to fit it
	FitWindow    time.Duration // fit at most this much history
	LinearWindow time.Duration // for the linear baseline
}

func DefaultConfig() Config {
	return Config{
		Threshold:    30,
		Residual:     5,
		WaterJump:    8,
		JumpWindow:   3 * time.Hour,
		MinFitHours:  16,
		FitWindow:    4 * 24 * time.Hour,
		LinearWindow: 24 * time.Hour,
	}
}

type Method int

const (
	Exponential Method = iota
	Linear
)

func (m Method) String() string {
	if m == Linear {
		return "linear (last 24 h)"
	}
	return "exponential (whole cycle)"
}

const (
	StateLearning = "learning" // not enough of this cycle yet, and no history
	StateDrying   = "drying"   // CrossAt is set
	StateSteady   = "steady"   // not measurably drying
	StateDry      = "dry"      // already below the threshold
)

type Forecast struct {
	State     string
	Level     float64   // current moisture, median of the last 5 readings
	CrossAt   time.Time // when it is expected to cross Threshold
	Rate      float64   // lambda per hour (exponential) or % per hour (linear)
	Basis     string    // "fit" (this cycle) or "prior" (previous cycle's rate)
	WateredAt time.Time // the watering that started this cycle, zero if none in view
	CycleFrom time.Time // first reading of this cycle that is in view
}

// LastWatering returns the index of the reading where the most recent
// watering was seen, or -1.
func LastWatering(pts []Point, c Config) int {
	last := -1
	lo := 0
	minQ := []int{} // indexes in the window, increasing M (monotonic deque)
	for i := range pts {
		for lo < i && pts[i].T.Sub(pts[lo].T) > c.JumpWindow {
			lo++
		}
		for len(minQ) > 0 && minQ[0] < lo {
			minQ = minQ[1:]
		}
		if len(minQ) > 0 && pts[i].M-pts[minQ[0]].M >= c.WaterJump {
			// Only count the start of the rise once.
			if last == -1 || pts[i].T.Sub(pts[last].T) > c.JumpWindow {
				last = i
			}
		}
		for len(minQ) > 0 && pts[minQ[len(minQ)-1]].M >= pts[i].M {
			minQ = minQ[:len(minQ)-1]
		}
		minQ = append(minQ, i)
	}
	return last
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return math.NaN()
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// fit returns slope and intercept of y on x by least squares.
func fit(x, y []float64) (slope, icept float64, ok bool) {
	n := float64(len(x))
	if n < 3 {
		return 0, 0, false
	}
	var sx, sy, sxx, sxy float64
	for i := range x {
		sx += x[i]
		sy += y[i]
		sxx += x[i] * x[i]
		sxy += x[i] * y[i]
	}
	d := n*sxx - sx*sx
	if d == 0 {
		return 0, 0, false
	}
	slope = (n*sxy - sx*sy) / d
	return slope, (sy - slope*sx) / n, true
}

// Predict forecasts from readings sorted by time. prior is the drying rate
// (lambda per hour) learned from this plant's previous cycle, or 0.
func Predict(pts []Point, c Config, m Method, prior float64) Forecast {
	var f Forecast
	if len(pts) == 0 {
		f.State = StateLearning
		return f
	}
	start := 0
	if w := LastWatering(pts, c); w >= 0 {
		f.WateredAt = pts[w].T
		// Skip the first hour after watering: excess water drains out of the
		// pot, which is fast and says nothing about drying.
		start = w
		for start < len(pts) && pts[start].T.Sub(pts[w].T) < time.Hour {
			start++
		}
	}
	now := pts[len(pts)-1].T
	tail := pts[max(0, len(pts)-5):]
	vals := make([]float64, len(tail))
	for i, p := range tail {
		vals[i] = p.M
	}
	f.Level = median(vals)
	if start >= len(pts) {
		f.State = StateLearning
		return f
	}
	f.CycleFrom = pts[start].T
	if f.Level < c.Threshold {
		f.State = StateDry
		return f
	}

	window := c.FitWindow
	if m == Linear {
		window = c.LinearWindow
	}
	var xs, ys []float64
	for _, p := range pts[start:] {
		if now.Sub(p.T) > window {
			continue
		}
		h := p.T.Sub(now).Hours() // <= 0
		xs = append(xs, h)
		if m == Exponential {
			ys = append(ys, math.Log(math.Max(p.M-c.Residual, 0.5)))
		} else {
			ys = append(ys, p.M)
		}
	}
	span := 0.0
	if len(xs) > 0 {
		span = -xs[0]
	}
	minSpan := c.MinFitHours
	if m == Linear {
		minSpan = 12
	}

	if m == Linear {
		slope, icept, ok := fit(xs, ys)
		if span < minSpan || !ok {
			f.State = StateLearning
			return f
		}
		f.Basis, f.Rate = "fit", slope
		if slope > -0.01 {
			f.State = StateSteady
			return f
		}
		hours := (icept - c.Threshold) / -slope
		f.State, f.CrossAt = StateDrying, now.Add(time.Duration(math.Max(hours, 0)*float64(time.Hour)))
		return f
	}

	level := f.Level
	lambda := 0.0
	if slope, icept, ok := fit(xs, ys); ok && span >= minSpan {
		lambda = -slope
		level = c.Residual + math.Exp(icept) // the fitted curve at "now", less noisy than one reading
		f.Basis = "fit"
	} else if prior > 0 {
		lambda = prior
		f.Basis = "prior"
	} else {
		f.State = StateLearning
		return f
	}
	f.Rate = lambda
	if lambda < 1e-4 {
		f.State = StateSteady
		return f
	}
	hours := math.Log((level-c.Residual)/(c.Threshold-c.Residual)) / lambda
	f.State, f.CrossAt = StateDrying, now.Add(time.Duration(math.Max(hours, 0)*float64(time.Hour)))
	return f
}
