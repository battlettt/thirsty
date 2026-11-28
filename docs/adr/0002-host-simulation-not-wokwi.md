# 0002: Simulate on the host, not in Wokwi

**Status:** accepted

## Context

There is no hardware yet, and the system has to be demonstrable and testable without it: drivers, the wake cycle, the outage buffer, the energy budget, and an end-to-end run through the real broker and backend, for several devices over days of plant time.

## Options

- **Wokwi** simulates an ESP32 instruction by instruction, with virtual BH1750-like parts and Wi-Fi. It runs the real binary, which is its big strength. But `wokwi-cli` in CI needs an account token, a simulated day takes real minutes, there is no soil-moisture part (it would be a potentiometer), and a fleet of four devices for four days would take hours.
- **QEMU for ESP32** runs the binary too, but Wi-Fi is not emulated; networking would need a different code path anyway.
- **Host build behind a hardware abstraction layer.** The portable core (drivers, ring buffer, wake cycle, OTA policy) compiles natively. A simulated HAL supplies fake I2C chips that answer with real register bytes, a soil probe with noise and temperature drift, a plant model, a virtual clock, scripted Wi-Fi outages, an energy meter, and a real MQTT-over-TLS connection through libmosquitto.

## Decision

Host build. The HAL is a struct of function pointers ([hal.h](../../firmware/components/core/include/thirsty/hal.h)) so one process can run a whole fleet, each device with its own clock and plant.

## Consequences

- Four devices for four simulated days run in about a second; 60 plants for 45 days (the eval) in a few seconds.
- The drivers are exercised for real (the SHT31 CRC check caught a bit flip in a unit test), but against my model of the chips, not the chips. Timing-level bugs (I2C clock stretching, ADC nonlinearity, brownouts during Wi-Fi TX) will only show up on hardware.
- The ESP-IDF-specific code (`hal_esp32.c`, `ota_esp32.c`) is compiled in CI but not executed anywhere until there is a board. That is stated in the README.
- Wokwi can still be added later for a smoke test of the real binary once there is a reason to pay the setup cost.
