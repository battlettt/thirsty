// One wake cycle of the device: read the sensors, buffer the reading, upload
// if it is time, decide how long to sleep. The same function runs on the ESP32
// (called once per boot from app_main) and in the host simulator (called in a
// loop against a virtual clock).
#ifndef THIRSTY_APP_H
#define THIRSTY_APP_H

#include <stdbool.h>
#include <stdint.h>

#include "thirsty/hal.h"
#include "thirsty/ring.h"
#include "thirsty/sensors.h"

#ifdef __cplusplus
extern "C" {
#endif

typedef struct {
    const char *device_id;   // also the MQTT username (certificate CN)
    const char *fw_version;  // semver, e.g. "1.3.0"
    uint32_t interval_s;     // time between readings (900 = 15 min)
    uint16_t upload_every;   // upload once this many readings are waiting (4 = hourly)
    float dry_pct;           // below this, upload right away instead of waiting
    uint32_t net_timeout_ms; // give up on Wi-Fi + broker after this long
    soil_cal_t soil_cal;
    bool force_upload;       // set on the first boot of a new firmware image
} app_config_t;

// Survives deep sleep in RTC memory. Sealed with a CRC so garbage left after a
// power loss or brownout is detected and the state starts fresh.
typedef struct {
    uint32_t magic;
    uint32_t cycle;
    uint32_t dropped;        // readings lost to a full buffer, lifetime
    uint32_t next_net_cycle; // backoff: no Wi-Fi attempt before this cycle
    uint32_t last_upload_ts;
    uint8_t fail_streak;     // consecutive failed upload sessions
    uint8_t urgent_sent;     // already sent an early upload this dry spell
    uint16_t reserved;
    ring_t ring;
    uint32_t crc;
} app_state_t;

#define BATCH_MAX 24        // readings per MQTT message (about 1.1 KB of JSON)
#define BACKOFF_MAX_CYCLES 16

typedef struct {
    bool cold_start;   // state was invalid and was reset
    bool have_reading; // false until the clock has been set once
    reading_t reading;
    bool net_attempted;
    bool net_ok;       // connected and every pending reading was acknowledged
    uint16_t sent;     // readings acknowledged this cycle
    uint16_t messages; // MQTT messages acknowledged this cycle
    uint32_t sleep_s;
} cycle_result_t;

void app_state_init(app_state_t *st);
bool app_state_valid(const app_state_t *st);
void app_state_seal(app_state_t *st);

cycle_result_t app_cycle(const hal_t *hal, const app_config_t *cfg, app_state_t *st);

// Builds the JSON for the n oldest buffered readings. Returns the length, or
// -1 if it would not fit in cap bytes.
int app_encode_batch(char *out, size_t cap, const app_config_t *cfg, const app_state_t *st,
                     uint16_t n);

uint32_t crc32_update(uint32_t crc, const void *data, size_t len);

#ifdef __cplusplus
}
#endif

#endif
