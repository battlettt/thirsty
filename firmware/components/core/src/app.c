#include "thirsty/app.h"

#include <stdio.h>
#include <string.h>

#define STATE_MAGIC 0x54485231u // "THR1": bump when app_state_t changes shape

// ------------------------------------------------------------------ CRC-32

uint32_t crc32_update(uint32_t crc, const void *data, size_t len) {
    const uint8_t *p = (const uint8_t *)data;
    crc = ~crc;
    for (size_t i = 0; i < len; i++) {
        crc ^= p[i];
        for (int b = 0; b < 8; b++) crc = (crc >> 1) ^ (0xEDB88320u & (0u - (crc & 1u)));
    }
    return ~crc;
}

static uint32_t state_crc(const app_state_t *st) {
    return crc32_update(0, st, offsetof(app_state_t, crc));
}

void app_state_init(app_state_t *st) {
    memset(st, 0, sizeof(*st));
    st->magic = STATE_MAGIC;
    ring_init(&st->ring);
    app_state_seal(st);
}

bool app_state_valid(const app_state_t *st) {
    return st->magic == STATE_MAGIC && ring_ok(&st->ring) && st->crc == state_crc(st);
}

void app_state_seal(app_state_t *st) { st->crc = state_crc(st); }

// ---------------------------------------------------------------- readings

static uint16_t clamp_u16(float v) {
    if (v < 0) return 0;
    if (v > 65535.0f) return 65535;
    return (uint16_t)(v + 0.5f);
}

static int16_t round_i16(float v) { return (int16_t)(v < 0 ? v - 0.5f : v + 0.5f); }

static void take_reading(const hal_t *hal, const app_config_t *cfg, uint32_t now, reading_t *r) {
    memset(r, 0, sizeof(*r));
    r->ts = now;

    uint16_t raw;
    float pct;
    if (soil_read_raw(hal, &raw) == 0 && (pct = soil_raw_to_pct(&cfg->soil_cal, raw)) >= 0) {
        r->moisture_x10 = clamp_u16(pct * 10.0f);
    } else {
        r->flags |= READING_SOIL_ERR;
    }

    float lux;
    if (bh1750_read_lux(hal, &lux) == 0) {
        r->lux = clamp_u16(lux);
    } else {
        r->flags |= READING_LIGHT_ERR;
    }

    float t, h;
    if (sht31_read(hal, &t, &h) == 0) {
        r->temp_x10 = round_i16(t * 10.0f);
        r->rh_x10 = clamp_u16(h * 10.0f);
    } else {
        r->flags |= READING_AIR_ERR;
    }

    int mv = hal->battery_mv(hal->ctx);
    r->battery_mv = mv > 0 ? (uint16_t)mv : 0;
}

// ------------------------------------------------------------------ encode

int app_encode_batch(char *out, size_t cap, const app_config_t *cfg, const app_state_t *st,
                     uint16_t n) {
    int len = snprintf(out, cap, "{\"v\":1,\"id\":\"%s\",\"fw\":\"%s\",\"dropped\":%lu,\"r\":[",
                       cfg->device_id, cfg->fw_version, (unsigned long)st->dropped);
    if (len < 0 || (size_t)len >= cap) return -1;
    for (uint16_t i = 0; i < n; i++) {
        const reading_t *r = ring_at(&st->ring, i);
        int w = snprintf(out + len, cap - (size_t)len, "%s[%lu,%u,%d,%u,%u,%u,%u]", i ? "," : "",
                         (unsigned long)r->ts, r->moisture_x10, r->temp_x10, r->rh_x10, r->lux,
                         r->battery_mv, r->flags);
        if (w < 0 || (size_t)(len + w) >= cap) return -1;
        len += w;
    }
    if ((size_t)len + 2 >= cap) return -1;
    out[len++] = ']';
    out[len++] = '}';
    out[len] = '\0';
    return len;
}

// ------------------------------------------------------------------- cycle

static void note_failure(app_state_t *st) {
    if (st->fail_streak < 8) st->fail_streak++;
    uint32_t backoff = 1u << (st->fail_streak - 1);
    if (backoff > BACKOFF_MAX_CYCLES) backoff = BACKOFF_MAX_CYCLES;
    st->next_net_cycle = st->cycle + backoff;
}

static void upload(const hal_t *hal, const app_config_t *cfg, app_state_t *st, bool dry,
                   cycle_result_t *res) {
    char topic[64];
    static char payload[1536];
    snprintf(topic, sizeof topic, "thirsty/%s/up", cfg->device_id);

    res->net_attempted = true;
    if (hal->net_up(hal->ctx, cfg->net_timeout_ms) != 0) {
        note_failure(st);
        return;
    }
    bool failed = false;
    while (st->ring.count > 0) {
        uint16_t n = st->ring.count < BATCH_MAX ? st->ring.count : BATCH_MAX;
        int len = app_encode_batch(payload, sizeof payload, cfg, st, n);
        if (len < 0 || hal->publish(hal->ctx, topic, payload, (size_t)len) != 0) {
            failed = true;
            break;
        }
        // Acknowledged by the broker: only now is it safe to forget them.
        ring_drop(&st->ring, n);
        res->sent = (uint16_t)(res->sent + n);
        res->messages++;
    }
    if (failed) {
        note_failure(st);
    } else {
        res->net_ok = true;
        st->fail_streak = 0;
        st->next_net_cycle = 0;
        st->last_upload_ts = hal->now(hal->ctx);
        if (dry) st->urgent_sent = 1;
        if (hal->session_hook) hal->session_hook(hal->ctx);
    }
    hal->net_down(hal->ctx);
}

cycle_result_t app_cycle(const hal_t *hal, const app_config_t *cfg, app_state_t *st) {
    cycle_result_t res;
    memset(&res, 0, sizeof res);
    if (!app_state_valid(st)) {
        app_state_init(st);
        res.cold_start = true;
    }
    st->cycle++;

    uint32_t start = hal->now(hal->ctx);
    bool dry = false;
    if (start != 0) {
        take_reading(hal, cfg, start, &res.reading);
        res.have_reading = true;
        st->dropped += (uint32_t)ring_push(&st->ring, &res.reading);
        dry = !(res.reading.flags & READING_SOIL_ERR) &&
              res.reading.moisture_x10 < (uint16_t)(cfg->dry_pct * 10.0f);
        if (!dry) st->urgent_sent = 0;
    }

    bool due = start == 0                                  // need the network to set the clock
               || cfg->force_upload                        // new firmware must prove itself
               || st->ring.count >= cfg->upload_every      // normal cadence, or catching up
               || (dry && !st->urgent_sent);               // the plant is thirsty: tell someone now
    bool backing_off = st->cycle < st->next_net_cycle && !cfg->force_upload;
    if (due && !backing_off) upload(hal, cfg, st, dry, &res);

    // Wake on the interval grid (:00, :15, :30, :45 for 15 minutes), so the
    // time spent awake does not make the readings drift.
    uint32_t end = hal->now(hal->ctx);
    if (start == 0) {
        res.sleep_s = end != 0 ? 60 : cfg->interval_s; // clock just set: take a reading soon
    } else {
        uint32_t next = start - start % cfg->interval_s + cfg->interval_s;
        res.sleep_s = next > end ? next - end : cfg->interval_s;
    }
    app_state_seal(st);
    return res;
}
