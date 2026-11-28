// Package alert decides when to tell the owner something. It is a pure
// function of the readings and a small per-device state, so it runs the same
// way in the ingest service, in tests and in the offline eval.
package alert

import (
	"fmt"
	"time"

	"github.com/battlettt/thirsty/backend/internal/predict"
)

const (
	WaterSoon  = "water_soon"
	Dry        = "dry"
	BatteryLow = "battery_low"
)

type Alert struct {
	Device   string
	Kind     string
	At       time.Time // data time of the reading that triggered it
	Cycle    time.Time // which drying cycle (for at-most-once per cycle)
	CrossAt  time.Time // forecast, for water_soon
	Moisture float64
	Message  string
}

// State is persisted per device between evaluations.
type State struct {
	Cycle            time.Time // start of the current drying cycle
	SentSoon         bool
	SentDry          bool
	CycleLambda      float64 // drying rate fitted on the current cycle
	PriorLambda      float64 // rate from the previous cycle
	LastBatteryAlert time.Time
}

type Engine struct {
	Predict      predict.Config
	Method       predict.Method
	Horizon      time.Duration // warn when the forecast crossing is this close
	BatteryLowMV int
	Loc          *time.Location
}

func NewEngine(loc *time.Location) Engine {
	return Engine{
		Predict:      predict.DefaultConfig(),
		Method:       predict.Exponential,
		Horizon:      24 * time.Hour,
		BatteryLowMV: 3600,
		Loc:          loc,
	}
}

// Evaluate looks at a device's recent readings (sorted, typically the last
// week) after new data arrived and returns alerts to send and the new state.
func (e Engine) Evaluate(device string, pts []predict.Point, batteryMV int, st State) ([]Alert, State, predict.Forecast) {
	fc := predict.Predict(pts, e.Predict, e.Method, st.PriorLambda)
	if len(pts) == 0 {
		return nil, st, fc
	}
	now := pts[len(pts)-1].T

	// A watering we have not seen before starts a new cycle. Without one in
	// view, the cycle we already know about continues.
	switch {
	case st.Cycle.IsZero():
		st.Cycle = pts[0].T
		if !fc.WateredAt.IsZero() {
			st.Cycle = fc.WateredAt
		}
	case !fc.WateredAt.IsZero() && fc.WateredAt.After(st.Cycle):
		if st.CycleLambda > 0 {
			st.PriorLambda = st.CycleLambda
		}
		st.Cycle, st.SentSoon, st.SentDry, st.CycleLambda = fc.WateredAt, false, false, 0
	}
	if fc.Basis == "fit" && e.Method == predict.Exponential {
		st.CycleLambda = fc.Rate
	}

	var out []Alert
	a := Alert{Device: device, At: now, Cycle: st.Cycle, Moisture: fc.Level}
	switch {
	case fc.State == predict.StateDry && !st.SentDry:
		a.Kind = Dry
		a.Message = fmt.Sprintf("%s is dry (%.0f%%). Water it today.", device, fc.Level)
		st.SentDry, st.SentSoon = true, true
		out = append(out, a)
	case fc.State == predict.StateDrying && !st.SentSoon && fc.CrossAt.Sub(now) <= e.Horizon:
		a.Kind = WaterSoon
		a.CrossAt = fc.CrossAt
		hours := fc.CrossAt.Sub(now).Hours()
		a.Message = fmt.Sprintf("%s will need water in about %s (around %s). Now %.0f%%.",
			device, humanHours(hours), fc.CrossAt.In(e.Loc).Format("Mon 15:04"), fc.Level)
		st.SentSoon = true
		out = append(out, a)
	}

	if batteryMV > 0 && batteryMV < e.BatteryLowMV && now.Sub(st.LastBatteryAlert) > 7*24*time.Hour {
		out = append(out, Alert{Device: device, Kind: BatteryLow, At: now, Cycle: now, Moisture: fc.Level,
			Message: fmt.Sprintf("%s battery is low (%.2f V). Charge it this week.", device, float64(batteryMV)/1000)})
		st.LastBatteryAlert = now
	}
	return out, st, fc
}

func humanHours(h float64) string {
	switch {
	case h < 1:
		return "under an hour"
	case h < 1.5:
		return "1 hour"
	case h < 36:
		return fmt.Sprintf("%.0f hours", h)
	default:
		return fmt.Sprintf("%.1f days", h/24)
	}
}
