# thirsty

**A smart plant monitor that tells you a day before your plant needs water.**

An ESP32 with soil-moisture, light and temperature sensors wakes every 15 minutes, takes a reading and goes back to deep sleep. Once an hour it sends its readings over MQTT with mutual TLS to a small backend, which stores them in TimescaleDB, forecasts when the soil will cross the dry line, and pushes a "water soon" notification to your phone through ntfy (free, self-hosted).

| | |
|---|---|
| **Warns ahead** | In 510 simulated drying cycles (60 plants, 45 days), the forecast warned 6+ hours before the soil went dry in 99.6% of them, median 21.8 h ahead. Plain "alert when dry" fires a median 0.8 h *after*. ([eval](docs/eval.md)) |
| **Survives outages** | A device lost Wi-Fi for 30 hours: all 120 readings taken offline reached the database, largest gap 15 minutes, 0 lost, 0 duplicated. |
| **Battery** | 2.86 mAh/day in simulation: about 560 days on the radio budget, about a year once LiPo self-discharge is counted. ([power budget](docs/power-budget.md)) |
| **Secure by default** | Per-device certificates; a device's certificate cannot publish as another device (tested end to end). |

![Dashboard after a simulated 4-day run: four plants, one needs water within a day, history chart with the forecast drawn to the dry line](docs/img/dashboard.png)

No hardware needed: the firmware's logic runs on a laptop against simulated sensors and a simulated plant, and CI runs the whole system end to end.

## How it works

1. **Firmware** ([firmware/](firmware)), ESP-IDF in C. Drivers for the BH1750 (light), SHT31 (air temperature and humidity, CRC-checked) and a capacitive soil probe sit behind a hardware abstraction layer. Readings go into a 72-hour ring buffer in RTC memory, which survives deep sleep; a reading is forgotten only after the broker acknowledges it (MQTT QoS 1). Failed Wi-Fi attempts back off to save battery. OTA updates are SHA-256 checked, refused on low battery, and roll back automatically if the new image cannot publish.
2. **Simulator** ([firmware/host/](firmware/host)). The same firmware code compiled for a laptop, with fake I2C chips that answer with real register bytes, a plant model (drying driven by light and warmth, owners who water late), scripted Wi-Fi outages, and an energy meter.
3. **Broker**: Mosquitto, TLS only, client certificates, an ACL so each device writes only its own topic.
4. **Backend** ([backend/](backend)), Go: ingests batches (duplicates dropped by key), runs the alert engine, sends notifications (ntfy, email, webhook; SMS would be one more `Notifier`), and serves the dashboard with history charts and the forecast drawn forward to the dry line.
5. **TimescaleDB**: readings hypertable, hourly continuous aggregate, compression after 30 days.

Decisions and alternatives are in [docs/adr](docs/adr). Wiring and a priced bill of materials (about US$45) are in [docs/hardware.md](docs/hardware.md).

## Run it

```bash
make test     # firmware unit tests (host, sanitizers) + backend tests
make eval     # forecast eval -> docs/eval.md
make e2e      # whole stack in Docker + 4 simulated devices for 4 days (heavy; CI runs it)
```

## Limits

Nothing has run on a physical board yet: the ESP32 build compiles in CI, but drivers were tested only against simulated chips, and the plant model is my own. The device key is compiled into the image (production would use encrypted NVS, flash encryption and secure boot).

MIT licensed.
