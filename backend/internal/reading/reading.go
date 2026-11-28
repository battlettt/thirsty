// Package reading parses the batches devices publish on thirsty/<id>/up.
//
// The device sends integers only (no float formatting on a microcontroller):
//
//	{"v":1,"id":"fern-01","fw":"1.0.0","dropped":0,
//	 "r":[[ts, moisture_x10, temp_x10, rh_x10, lux, battery_mv, flags], ...]}
//
// Parsing is strict: a batch is accepted whole or rejected whole, and the id
// inside must match the topic (which the broker has already tied to the
// device's certificate).
package reading

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Error bits set by the firmware when a sensor did not answer.
const (
	SoilErr  = 0x01
	LightErr = 0x02
	AirErr   = 0x04
)

type Reading struct {
	Device    string
	TS        time.Time
	Moisture  float64 // %, 0 = dry air, 100 = water
	TempC     float64
	RH        float64
	Lux       int
	BatteryMV int
	Flags     int
}

func (r Reading) HasMoisture() bool { return r.Flags&SoilErr == 0 }

type Batch struct {
	Device   string
	Firmware string
	Dropped  int64
	Readings []Reading
}

type wire struct {
	V       int       `json:"v"`
	ID      string    `json:"id"`
	FW      string    `json:"fw"`
	Dropped int64     `json:"dropped"`
	R       [][]int64 `json:"r"`
}

// DeviceFromTopic returns <id> for "thirsty/<id>/up".
func DeviceFromTopic(topic string) (string, error) {
	p := strings.Split(topic, "/")
	if len(p) != 3 || p[0] != "thirsty" || p[2] != "up" || p[1] == "" {
		return "", fmt.Errorf("unexpected topic %q", topic)
	}
	return p[1], nil
}

// Parse validates a payload received on topic. now bounds how far in the
// future a timestamp may be (a device with a broken clock should be noticed,
// not trusted).
func Parse(topic string, payload []byte, now time.Time) (Batch, error) {
	dev, err := DeviceFromTopic(topic)
	if err != nil {
		return Batch{}, err
	}
	var w wire
	if err := json.Unmarshal(payload, &w); err != nil {
		return Batch{}, fmt.Errorf("bad json: %w", err)
	}
	if w.V != 1 {
		return Batch{}, fmt.Errorf("unsupported version %d", w.V)
	}
	if w.ID != dev {
		return Batch{}, fmt.Errorf("payload id %q does not match topic device %q", w.ID, dev)
	}
	if len(w.R) == 0 || len(w.R) > 64 {
		return Batch{}, fmt.Errorf("batch of %d readings", len(w.R))
	}
	b := Batch{Device: dev, Firmware: w.FW, Dropped: w.Dropped}
	earliest := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	latest := now.Add(10 * time.Minute)
	for i, row := range w.R {
		if len(row) != 7 {
			return Batch{}, fmt.Errorf("reading %d has %d fields", i, len(row))
		}
		ts := time.Unix(row[0], 0).UTC()
		if ts.Before(earliest) || ts.After(latest) {
			return Batch{}, fmt.Errorf("reading %d timestamp %s out of range", i, ts.Format(time.RFC3339))
		}
		if row[1] < 0 || row[1] > 1000 || row[3] < 0 || row[3] > 1000 || row[4] < 0 || row[4] > 65535 {
			return Batch{}, fmt.Errorf("reading %d out of range", i)
		}
		b.Readings = append(b.Readings, Reading{
			Device:    dev,
			TS:        ts,
			Moisture:  float64(row[1]) / 10,
			TempC:     float64(row[2]) / 10,
			RH:        float64(row[3]) / 10,
			Lux:       int(row[4]),
			BatteryMV: int(row[5]),
			Flags:     int(row[6]),
		})
	}
	return b, nil
}
