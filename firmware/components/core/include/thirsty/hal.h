// Hardware abstraction layer.
//
// Everything above this line is portable C99 that builds for the ESP32 and for
// a laptop. Everything below it is one of two implementations:
//   firmware/main/hal_esp32.c   real I2C, ADC, Wi-Fi, MQTT over TLS, deep sleep
//   firmware/host/hal_sim.c     a simulated plant, fake I2C chips, libmosquitto
//
// The drivers (BH1750, SHT31) talk to the bus through i2c_write/i2c_read, so on
// the host they run against fake chips that answer with real register bytes,
// CRCs included. A struct of function pointers (rather than link-time
// functions) lets the fleet simulator run many devices in one process.
#ifndef THIRSTY_HAL_H
#define THIRSTY_HAL_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct hal {
    void *ctx;

    // Unix time in seconds, or 0 if the clock has never been set (no SNTP yet).
    uint32_t (*now)(void *ctx);
    void (*delay_ms)(void *ctx, uint32_t ms);

    // Sensors. Return 0 on success, negative on a bus error (NACK, timeout).
    int (*i2c_write)(void *ctx, uint8_t addr, const uint8_t *buf, size_t len);
    int (*i2c_read)(void *ctx, uint8_t addr, uint8_t *buf, size_t len);
    // One raw 12-bit reading from the capacitive soil probe.
    int (*soil_adc_raw)(void *ctx);
    // Battery voltage in millivolts (after the board's divider is undone).
    int (*battery_mv)(void *ctx);
    // The soil probe draws ~5 mA, so it is powered from a GPIO and switched
    // off between readings.
    void (*sensor_power)(void *ctx, bool on);

    // Network. net_up brings up Wi-Fi, syncs the clock if needed and connects
    // to the broker over TLS, giving up after timeout_ms. publish blocks until
    // the broker acknowledges (MQTT QoS 1 PUBACK). Both return 0 on success.
    int (*net_up)(void *ctx, uint32_t timeout_ms);
    int (*publish)(void *ctx, const char *topic, const char *payload, size_t len);
    // Optional: called while still connected, after uploads. The ESP32 build
    // uses it to look for a firmware update offer. May be NULL.
    void (*session_hook)(void *ctx);
    void (*net_down)(void *ctx);
} hal_t;

#ifdef __cplusplus
}
#endif

#endif
