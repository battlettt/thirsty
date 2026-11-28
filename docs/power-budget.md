# Power budget

The monitor runs from a 2000 mAh LiPo. Almost all of its life is spent in deep sleep; the budget is decided by how often it turns the radio on.

## Current model

These are the numbers the simulator charges for each phase (`POWER_DEFAULT` in [firmware/host/simdev.c](../firmware/host/simdev.c)). Every figure is either from a datasheet or a stated estimate; none has been measured on a real board yet.

| Phase | Current | Time | Source |
|---|---|---|---|
| Deep sleep, whole board | 14.5 µA | rest of the time | FireBeetle 2 ESP32-E: 13 µA listed in deep sleep. BH1750 power-down (max 1 µA) and SHT31 idle (0.2 µA typ) added. Soil probe is unpowered (GPIO held low). |
| Wake from deep sleep to `app_main` | 30 mA | 250 ms | ESP32 at 80 MHz with flash active; image validation on deep-sleep wake is skipped (`CONFIG_BOOTLOADER_SKIP_VALIDATE_IN_DEEP_SLEEP`). Estimate. |
| Soil probe powered and settling | +5 mA | 100 ms | SEN0193 operating current. |
| BH1750 one-time H-resolution measurement | 30 mA (CPU waiting) | 180 ms | BH1750 datasheet, max measurement time. |
| SHT31 single shot, high repeatability | 30 mA (CPU waiting) | 16 ms | SHT31 datasheet, 15.5 ms max. |
| Wi-Fi association, DHCP, MQTT over mutual TLS | 120 mA average | 2.5 s | ESP32 Wi-Fi TX peaks are ~240 mA; average over a connect is about half. TLS uses ECDSA P-256, about 1 s on an ESP32 at 80 MHz. Estimate. |
| One MQTT publish and its PUBACK | 120 mA | 80 ms | Estimate for a home LAN. |
| Failed connection attempt | 120 mA | 10 s | The firmware gives up after `net_timeout_ms`. |

## Arithmetic for one day

One reading every 15 minutes (96 a day), one upload per hour (24 a day):

| Item | Per event | Per day |
|---|---|---|
| Deep sleep | 14.5 µA × 86,400 s | 0.35 mAh |
| Reading cycles | 250 ms × 30 mA + 100 ms × 35 mA + 196 ms × 30 mA = 16.9 mA·s | 96 × 16.9 = 0.45 mAh |
| Uploads | 2.5 s × 120 mA + 80 ms × 120 mA = 309.6 mA·s | 24 × 309.6 = 2.06 mAh |
| **Total** | | **2.86 mAh/day** |

The simulator agrees: in the end-to-end run, a device with no outage used 2.86 to 2.88 mAh/day (it also counts the occasional extra upload when the pot goes dry).

**Battery life:** 1600 mAh usable (80% of 2000 mAh, stopping at the 3.6 V floor below which the firmware also refuses OTA updates) / 2.86 mAh/day = **about 560 days** on the radio budget alone.

**What that leaves out, honestly.** A LiPo loses 2 to 5% of its charge a month sitting on a shelf. At 2% a month of 2000 mAh that is about 1.3 mAh/day, which brings the estimate to **about 380 days**, so "a year on a charge" is the number to quote. The 13 µA sleep figure is the board maker's; a real board with sensors on long wires may do worse. Before trusting any of this, measure sleep and wake current with a µCurrent or a Nordic PPK2.

## The two decisions that matter

**Batch uploads.** Uploading every reading instead of every fourth would cost 96 × 309.6 mA·s = 8.26 mAh/day for the radio alone, about 9.1 mAh/day in total: **176 days instead of 560**. The cost is that the dashboard is up to an hour behind, which a plant does not notice. When the soil is already below the dry line the firmware uploads immediately, once per dry spell, so an urgent alert is not delayed by batching.

**Back off when Wi-Fi is down.** A failed attempt costs 10 s at 120 mA = 1200 mA·s, four times a successful upload. Retrying every 15 minutes through an outage would burn 32 mAh/day, 11 times the normal rate. The firmware backs off 1, 2, 4, 8, then 16 readings (4 hours) between attempts. In the end-to-end run, basil-02 lost Wi-Fi for 30 hours and made 11 failed attempts instead of about 120, and its 4-day energy use rose from 2.86 to 3.09 mAh/day. The price: after Wi-Fi returns, the backlog can wait up to 4 hours to be sent. The readings are not lost, because the outage buffer holds 72 hours.

## Where the remaining energy goes

72% of the daily budget is the hourly Wi-Fi connection, and most of that is association and DHCP. The next improvements, in order of payoff:

1. Static IP and saved BSSID/channel: association drops from ~1.5 s to ~0.3 s on most routers.
2. TLS session resumption, so the handshake is not repeated every hour.
3. Upload every 2 hours when the forecast says the pot is far from dry.
