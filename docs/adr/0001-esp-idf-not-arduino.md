# 0001: ESP-IDF, not Arduino or PlatformIO

**Status:** accepted

## Context

The firmware has to sleep at ~15 µA, keep a buffer in RTC memory across deep sleep, talk MQTT over mutual TLS, and update itself over the air without being bricked by a bad image or a flat battery. It also has to be testable on a laptop.

## Options

- **Arduino core (via Arduino IDE or PlatformIO).** Fastest to start, huge library ecosystem. But the popular MQTT library (PubSubClient) only publishes at QoS 0, so "the broker has this reading" cannot be known; OTA via `HTTPUpdate` has no app rollback by default; and libraries pull in `Arduino.h` everywhere, which makes host builds awkward.
- **PlatformIO with the ESP-IDF framework.** Same SDK as below with a nicer CLI, but one more layer between the build and Espressif's documented tooling, and CI would need PlatformIO's own toolchain download.
- **ESP-IDF directly.** Espressif's SDK: `esp-mqtt` with QoS 1 and per-message PUBACK events, mbedTLS, `esp_ota_ops` with bootloader rollback (`CONFIG_BOOTLOADER_APP_ROLLBACK_ENABLE`), `RTC_NOINIT_ATTR` memory, the new I2C master driver and calibrated ADC. Builds in CI with Espressif's official container.

## Decision

ESP-IDF v5.3, plain CMake project. The portable logic is a separate component (`components/core`) that includes no ESP-IDF headers, so the same files also build with `cc` on a laptop for unit tests and the fleet simulator.

## Consequences

- More boilerplate than Arduino for Wi-Fi and MQTT (about 300 lines in `hal_esp32.c`).
- A QoS 1 publish can be waited on until its PUBACK, which is what makes "only forget a reading once the broker has it" possible ([0003](0003-outage-buffer-in-rtc-memory.md)).
- The OTA path gets real rollback ([firmware/main/ota_esp32.c](../../firmware/main/ota_esp32.c)).
- CI compiles the real image on every push; nothing has been run on a physical board yet.
