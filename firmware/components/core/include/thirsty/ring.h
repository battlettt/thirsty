// Outage buffer: a fixed-size ring of readings that lives in RTC memory, which
// keeps its contents through deep sleep. When Wi-Fi is down, readings pile up
// here and are uploaded oldest-first once it comes back. A reading leaves the
// ring only after the broker has acknowledged the message that carried it.
#ifndef THIRSTY_RING_H
#define THIRSTY_RING_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

// 16 bytes, fixed-point so there is no float formatting on the device.
typedef struct {
    uint32_t ts;          // unix seconds
    uint16_t moisture_x10; // 0..1000 = 0..100.0 %
    int16_t temp_x10;     // degrees C * 10
    uint16_t rh_x10;      // relative humidity % * 10
    uint16_t lux;         // BH1750 tops out at 54,612 lux in this mode
    uint16_t battery_mv;
    uint16_t flags;       // READING_* error bits
} reading_t;

#define READING_SOIL_ERR 0x01
#define READING_LIGHT_ERR 0x02
#define READING_AIR_ERR 0x04

// 288 readings = 72 hours at one reading per 15 minutes, in 4.6 KB of the
// ESP32's 8 KB of RTC slow memory.
#define RING_CAP 288

typedef struct {
    uint16_t head;  // index of the oldest reading
    uint16_t count;
    reading_t r[RING_CAP];
} ring_t;

void ring_init(ring_t *g);
// Adds a reading. When full, the oldest reading is overwritten and the
// function returns 1 so the caller can count the loss; otherwise 0.
int ring_push(ring_t *g, const reading_t *r);
// The i-th oldest reading (0 = oldest). Caller keeps i < count.
const reading_t *ring_at(const ring_t *g, uint16_t i);
// Removes the n oldest readings (after they were acknowledged).
void ring_drop(ring_t *g, uint16_t n);
int ring_ok(const ring_t *g); // bounds check after waking up

#ifdef __cplusplus
}
#endif

#endif
