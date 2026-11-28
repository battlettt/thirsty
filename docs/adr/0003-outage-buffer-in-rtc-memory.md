# 0003: Outage buffer in RTC memory, forgotten only after a PUBACK

**Status:** accepted

## Context

Home Wi-Fi goes down: router reboots, ISP outages, the device at the edge of range. A plant monitor that loses the readings from those hours has holes exactly where something might have gone wrong. Each reading must reach the database exactly once, without spending the battery on it.

## Decision

- Readings are 16-byte fixed-point records in a ring of 288 (72 hours at 15 minutes) in RTC slow memory, which keeps its contents through deep sleep and `esp_restart()` at no extra energy cost. No flash writes, so no flash wear.
- The ring and the rest of the wake state are sealed with a CRC-32. After a power loss RTC memory holds garbage; the CRC catches it and the state starts fresh instead of uploading nonsense.
- Uploads send the oldest readings first, up to 24 per MQTT message, at QoS 1. A batch leaves the ring only after the broker's PUBACK for that message. A session that fails halfway keeps everything not yet acknowledged.
- A resend (PUBACK lost after the broker stored the message) is harmless: the database key is `(device_id, ts)` and inserts use `ON CONFLICT DO NOTHING`.
- When the ring is full the oldest reading is overwritten and counted; the count is sent with every batch so a long outage is visible on the dashboard, not silent.
- Failed connection attempts back off 1, 2, 4, 8, 16 readings, because a failed attempt costs four times a successful upload ([power budget](../power-budget.md)).

## Alternatives

- **Flash (NVS or a raw partition).** Survives power loss, but each reading would be a flash write: wear, and ~20 ms at flash-write current per reading. Worth it only if outages longer than 3 days matter more than battery life.
- **QoS 0 and hope.** What most hobby sketches do; a reading sent while the broker restarts is gone.
- **End-to-end acknowledgement from the backend.** Stronger (the device would know the database has it), but needs a reply topic and a longer radio-on window per upload. The broker's persistent session for the backend covers the gap in practice: the broker queues for the backend while it is down.

## Consequences

The end-to-end test cuts one device's Wi-Fi for 30 hours and checks that every reading taken during the outage is in TimescaleDB, with no gap larger than 15 minutes. A unit test fails the second of three PUBACKs and checks that exactly the unacknowledged readings remain.

The weak spot is the broker: with `autosave_interval 60`, a broker crash can lose up to a minute of messages it had already acknowledged.
