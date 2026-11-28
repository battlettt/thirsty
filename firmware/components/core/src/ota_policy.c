#include "thirsty/ota_policy.h"

#include <ctype.h>
#include <stdlib.h>
#include <string.h>

static int parse_semver(const char *s, long v[3]) {
    for (int i = 0; i < 3; i++) {
        if (!isdigit((unsigned char)*s)) return -1;
        char *end;
        v[i] = strtol(s, &end, 10);
        s = end;
        if (i < 2) {
            if (*s != '.') return -1;
            s++;
        }
    }
    return *s == '\0' ? 0 : -1;
}

int semver_cmp(const char *a, const char *b) {
    long x[3], y[3];
    if (parse_semver(a, x) != 0 || parse_semver(b, y) != 0) return -2;
    for (int i = 0; i < 3; i++) {
        if (x[i] != y[i]) return x[i] < y[i] ? -1 : 1;
    }
    return 0;
}

// Finds "key":"value" in a flat JSON object and copies value. Good enough for
// a message whose shape we define; anything unexpected fails closed.
static int json_str(const char *json, int len, const char *key, char *out, size_t cap) {
    char pat[32];
    size_t klen = strlen(key);
    if (klen + 4 > sizeof pat) return -1;
    pat[0] = '"';
    memcpy(pat + 1, key, klen);
    pat[klen + 1] = '"';
    pat[klen + 2] = '\0';
    const char *end = json + len;
    for (const char *p = json; p + klen + 2 <= end; p++) {
        if (memcmp(p, pat, klen + 2) != 0) continue;
        p += klen + 2;
        while (p < end && (*p == ' ' || *p == ':')) p++;
        if (p >= end || *p != '"') return -1;
        p++;
        size_t n = 0;
        while (p < end && *p != '"') {
            if (*p == '\\' || n + 1 >= cap) return -1;
            out[n++] = *p++;
        }
        if (p >= end) return -1;
        out[n] = '\0';
        return 0;
    }
    return -1;
}

int ota_parse_offer(const char *json, int len, ota_offer_t *out) {
    memset(out, 0, sizeof(*out));
    if (json_str(json, len, "version", out->version, sizeof out->version) != 0) return -1;
    if (json_str(json, len, "url", out->url, sizeof out->url) != 0) return -1;
    if (json_str(json, len, "sha256", out->sha256, sizeof out->sha256) != 0) return -1;
    if (strncmp(out->url, "https://", 8) != 0) return -1;
    if (strlen(out->sha256) != 64) return -1;
    for (int i = 0; i < 64; i++) {
        if (!isxdigit((unsigned char)out->sha256[i])) return -1;
    }
    return 0;
}

ota_decision_t ota_decide(const char *running_version, const ota_offer_t *offer, int battery_mv) {
    int c = semver_cmp(offer->version, running_version);
    if (c == -2) return OTA_SKIP_BAD_OFFER;
    if (c <= 0) return OTA_SKIP_NOT_NEWER; // never downgrade: rollback is the bootloader's job
    if (battery_mv < OTA_MIN_BATTERY_MV) return OTA_SKIP_LOW_BATTERY;
    return OTA_APPLY;
}
