-- Idempotent: runs on every start.
CREATE EXTENSION IF NOT EXISTS timescaledb;

CREATE TABLE IF NOT EXISTS readings (
    device_id   text        NOT NULL,
    ts          timestamptz NOT NULL,
    moisture    real,        -- NULL when the probe failed
    temp_c      real,
    rh          real,
    lux         integer,
    battery_mv  integer,
    flags       smallint    NOT NULL DEFAULT 0,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, ts)
);
SELECT create_hypertable('readings', 'ts', chunk_time_interval => interval '7 days', if_not_exists => true);

-- Old chunks shrink about 10x; a reading is 16 bytes on the device and
-- should not be 100 bytes forever on the server.
ALTER TABLE readings SET (timescaledb.compress, timescaledb.compress_segmentby = 'device_id');
SELECT add_compression_policy('readings', interval '30 days', if_not_exists => true);

CREATE MATERIALIZED VIEW IF NOT EXISTS readings_hourly
WITH (timescaledb.continuous, timescaledb.materialized_only = false) AS
SELECT device_id,
       time_bucket(interval '1 hour', ts) AS bucket,
       avg(moisture)::float8 AS moisture,
       avg(temp_c)::float8   AS temp_c,
       avg(lux)::float8      AS lux
FROM readings
GROUP BY device_id, bucket
WITH NO DATA;
SELECT add_continuous_aggregate_policy('readings_hourly',
    start_offset => interval '30 days', end_offset => interval '1 hour',
    schedule_interval => interval '30 minutes', if_not_exists => true);

CREATE TABLE IF NOT EXISTS devices (
    device_id      text PRIMARY KEY,
    firmware       text        NOT NULL,
    first_seen     timestamptz NOT NULL,
    last_seen      timestamptz NOT NULL, -- data time of the newest reading
    last_upload_at timestamptz NOT NULL, -- wall-clock time of the last batch
    dropped        bigint      NOT NULL DEFAULT 0,
    battery_mv     integer     NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS alert_state (
    device_id          text PRIMARY KEY,
    cycle_start        timestamptz,
    sent_soon          boolean NOT NULL DEFAULT false,
    sent_dry           boolean NOT NULL DEFAULT false,
    cycle_lambda       double precision NOT NULL DEFAULT 0,
    prior_lambda       double precision NOT NULL DEFAULT 0,
    last_battery_alert timestamptz
);

CREATE TABLE IF NOT EXISTS alerts (
    id              bigserial PRIMARY KEY,
    device_id       text        NOT NULL,
    kind            text        NOT NULL,
    cycle_start     timestamptz NOT NULL,
    at              timestamptz NOT NULL,
    predicted_cross timestamptz,
    moisture        real,
    message         text        NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    delivered_at    timestamptz,
    delivery_error  text,
    UNIQUE (device_id, kind, cycle_start)
);
