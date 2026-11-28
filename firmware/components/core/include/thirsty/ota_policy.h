// When to accept a firmware update. The ESP32 build does the download and
// flashing (esp_https_ota into the spare app slot, with rollback); this file
// only decides, so the decision can be tested on a laptop.
#ifndef THIRSTY_OTA_POLICY_H
#define THIRSTY_OTA_POLICY_H

#include <stdbool.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

// An offer is the retained MQTT message on thirsty/<id>/ota:
//   {"version":"1.4.0","url":"https://.../thirsty-1.4.0.bin","sha256":"<64 hex>"}
typedef struct {
    char version[16];
    char url[192];
    char sha256[65];
} ota_offer_t;

// Parses the offer. Returns 0 on success. Only https URLs are accepted.
int ota_parse_offer(const char *json, int len, ota_offer_t *out);

// Compares "major.minor.patch". Returns <0, 0, >0. Returns -2 on bad input.
int semver_cmp(const char *a, const char *b);

typedef enum {
    OTA_SKIP_NOT_NEWER = 0,
    OTA_SKIP_LOW_BATTERY,  // a brownout halfway through flashing is the classic brick
    OTA_SKIP_BAD_OFFER,
    OTA_APPLY,
} ota_decision_t;

// Flashing takes ~30 s at ~120 mA. Below 3.6 V a LiPo has roughly 10% left
// and sags under that load, so wait for a charge.
#define OTA_MIN_BATTERY_MV 3600

ota_decision_t ota_decide(const char *running_version, const ota_offer_t *offer, int battery_mv);

#ifdef __cplusplus
}
#endif

#endif
