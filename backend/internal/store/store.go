// Package store keeps readings in TimescaleDB.
//
// readings is a hypertable keyed by (device_id, ts). A device that resends a
// batch (it never got the PUBACK, or it is catching up after an outage)
// produces rows that already exist; ON CONFLICT DO NOTHING drops them, so a
// reading is stored once however many times it arrives. readings_hourly is a
// continuous aggregate for long-range charts, and old chunks are compressed.
package store

import (
	"context"
	_ "embed"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/battlettt/thirsty/backend/internal/alert"
	"github.com/battlettt/thirsty/backend/internal/predict"
	"github.com/battlettt/thirsty/backend/internal/reading"
)

//go:embed schema.sql
var schema string

type Store struct{ DB *pgxpool.Pool }

func Open(ctx context.Context, url string) (*Store, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	// The database may still be starting (docker compose, CI).
	deadline := time.Now().Add(60 * time.Second)
	for {
		if err = pool.Ping(ctx); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		time.Sleep(time.Second)
	}
	return &Store{DB: pool}, nil
}

func (s *Store) Migrate(ctx context.Context) error {
	_, err := s.DB.Exec(ctx, schema)
	return err
}

// Insert stores a batch in one transaction and returns how many rows were
// new (the rest were duplicates). It also records the device as seen.
func (s *Store) Insert(ctx context.Context, b reading.Batch) (int, error) {
	n := len(b.Readings)
	devs, ts := make([]string, n), make([]time.Time, n)
	moist, temp, rh := make([]*float64, n), make([]*float64, n), make([]*float64, n)
	lux, batt, flags := make([]*int32, n), make([]int32, n), make([]int16, n)
	for i, r := range b.Readings {
		devs[i], ts[i] = r.Device, r.TS
		if r.HasMoisture() {
			m := r.Moisture
			moist[i] = &m
		}
		if r.Flags&reading.AirErr == 0 {
			t, h := r.TempC, r.RH
			temp[i], rh[i] = &t, &h
		}
		if r.Flags&reading.LightErr == 0 {
			l := int32(r.Lux)
			lux[i] = &l
		}
		batt[i], flags[i] = int32(r.BatteryMV), int16(r.Flags)
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		INSERT INTO readings (device_id, ts, moisture, temp_c, rh, lux, battery_mv, flags)
		SELECT * FROM unnest($1::text[], $2::timestamptz[], $3::real[], $4::real[], $5::real[], $6::int[], $7::int[], $8::smallint[])
		ON CONFLICT (device_id, ts) DO NOTHING`,
		devs, ts, moist, temp, rh, lux, batt, flags)
	if err != nil {
		return 0, err
	}
	last := b.Readings[n-1]
	_, err = tx.Exec(ctx, `
		INSERT INTO devices (device_id, firmware, first_seen, last_seen, last_upload_at, dropped, battery_mv)
		VALUES ($1, $2, now(), $3, now(), $4, $5)
		ON CONFLICT (device_id) DO UPDATE SET
			firmware = EXCLUDED.firmware,
			last_seen = GREATEST(devices.last_seen, EXCLUDED.last_seen),
			last_upload_at = now(),
			dropped = EXCLUDED.dropped,
			battery_mv = CASE WHEN EXCLUDED.last_seen >= devices.last_seen THEN EXCLUDED.battery_mv ELSE devices.battery_mv END`,
		b.Device, b.Firmware, last.TS, b.Dropped, last.BatteryMV)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), tx.Commit(ctx)
}

// Moisture returns a device's moisture readings since t, oldest first.
func (s *Store) Moisture(ctx context.Context, device string, since time.Time) ([]predict.Point, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT ts, moisture FROM readings
		WHERE device_id = $1 AND ts >= $2 AND moisture IS NOT NULL ORDER BY ts`, device, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (predict.Point, error) {
		var p predict.Point
		var m float32
		err := r.Scan(&p.T, &m)
		p.M = float64(m)
		return p, err
	})
}

type Device struct {
	ID          string    `json:"id"`
	Firmware    string    `json:"firmware"`
	LastSeen    time.Time `json:"last_seen"`
	LastUpload  time.Time `json:"last_upload_at"`
	Dropped     int64     `json:"dropped"`
	BatteryMV   int       `json:"battery_mv"`
	Moisture    *float64  `json:"moisture"`
	TempC       *float64  `json:"temp_c"`
	Lux         *int      `json:"lux"`
	Readings24h int       `json:"readings_24h"`
}

func (s *Store) Devices(ctx context.Context) ([]Device, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT d.device_id, d.firmware, d.last_seen, d.last_upload_at, d.dropped, d.battery_mv,
		       r.moisture::float8, r.temp_c::float8, r.lux,
		       (SELECT count(*) FROM readings x WHERE x.device_id = d.device_id AND x.ts > d.last_seen - interval '24 hours')
		FROM devices d
		LEFT JOIN LATERAL (
			SELECT moisture, temp_c, lux FROM readings
			WHERE device_id = d.device_id ORDER BY ts DESC LIMIT 1) r ON true
		ORDER BY d.device_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Device, error) {
		var d Device
		err := r.Scan(&d.ID, &d.Firmware, &d.LastSeen, &d.LastUpload, &d.Dropped, &d.BatteryMV,
			&d.Moisture, &d.TempC, &d.Lux, &d.Readings24h)
		return d, err
	})
}

type Sample struct {
	T        time.Time `json:"t"`
	Moisture *float64  `json:"m"`
	TempC    *float64  `json:"c"`
	Lux      *float64  `json:"l"`
}

// History returns raw readings for spans up to 7 days, hourly averages from
// the continuous aggregate beyond that.
func (s *Store) History(ctx context.Context, device string, from, to time.Time) ([]Sample, error) {
	q := `SELECT ts, moisture::float8, temp_c::float8, lux::float8 FROM readings
	      WHERE device_id = $1 AND ts BETWEEN $2 AND $3 ORDER BY ts`
	if to.Sub(from) > 7*24*time.Hour {
		q = `SELECT bucket, moisture, temp_c, lux FROM readings_hourly
		     WHERE device_id = $1 AND bucket BETWEEN $2 AND $3 ORDER BY bucket`
	}
	rows, err := s.DB.Query(ctx, q, device, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Sample, error) {
		var x Sample
		err := r.Scan(&x.T, &x.Moisture, &x.TempC, &x.Lux)
		return x, err
	})
}

func (s *Store) LoadState(ctx context.Context, device string) (alert.State, error) {
	var st alert.State
	var cyc, bat *time.Time
	err := s.DB.QueryRow(ctx, `
		SELECT cycle_start, sent_soon, sent_dry, cycle_lambda, prior_lambda, last_battery_alert
		FROM alert_state WHERE device_id = $1`, device).
		Scan(&cyc, &st.SentSoon, &st.SentDry, &st.CycleLambda, &st.PriorLambda, &bat)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	if cyc != nil {
		st.Cycle = *cyc
	}
	if bat != nil {
		st.LastBatteryAlert = *bat
	}
	return st, err
}

// SaveAlerts stores the new state and the alerts in one transaction. It
// returns the alerts that were actually new: the unique key (device, kind,
// cycle) makes a replayed evaluation harmless.
func (s *Store) SaveAlerts(ctx context.Context, device string, st alert.State, alerts []alert.Alert) ([]alert.Alert, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		INSERT INTO alert_state (device_id, cycle_start, sent_soon, sent_dry, cycle_lambda, prior_lambda, last_battery_alert)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (device_id) DO UPDATE SET cycle_start = $2, sent_soon = $3, sent_dry = $4,
			cycle_lambda = $5, prior_lambda = $6, last_battery_alert = $7`,
		device, nullable(st.Cycle), st.SentSoon, st.SentDry, st.CycleLambda, st.PriorLambda, nullable(st.LastBatteryAlert))
	if err != nil {
		return nil, err
	}
	var fresh []alert.Alert
	for _, a := range alerts {
		tag, err := tx.Exec(ctx, `
			INSERT INTO alerts (device_id, kind, cycle_start, at, predicted_cross, moisture, message)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
			a.Device, a.Kind, a.Cycle, a.At, nullable(a.CrossAt), a.Moisture, a.Message)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 1 {
			fresh = append(fresh, a)
		}
	}
	return fresh, tx.Commit(ctx)
}

func (s *Store) MarkDelivered(ctx context.Context, a alert.Alert, errText string) error {
	_, err := s.DB.Exec(ctx, `
		UPDATE alerts SET delivered_at = CASE WHEN $4 = '' THEN now() END, delivery_error = NULLIF($4, '')
		WHERE device_id = $1 AND kind = $2 AND cycle_start = $3`, a.Device, a.Kind, a.Cycle, errText)
	return err
}

type AlertRow struct {
	Device         string     `json:"device"`
	Kind           string     `json:"kind"`
	At             time.Time  `json:"at"`
	PredictedCross *time.Time `json:"predicted_cross"`
	Moisture       float64    `json:"moisture"`
	Message        string     `json:"message"`
	DeliveredAt    *time.Time `json:"delivered_at"`
	DeliveryError  *string    `json:"delivery_error"`
}

func (s *Store) Alerts(ctx context.Context, device string, limit int) ([]AlertRow, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT device_id, kind, at, predicted_cross, moisture::float8, message, delivered_at, delivery_error
		FROM alerts WHERE ($1 = '' OR device_id = $1) ORDER BY at DESC LIMIT $2`, device, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AlertRow, error) {
		var a AlertRow
		err := r.Scan(&a.Device, &a.Kind, &a.At, &a.PredictedCross, &a.Moisture, &a.Message, &a.DeliveredAt, &a.DeliveryError)
		return a, err
	})
}

func nullable(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
