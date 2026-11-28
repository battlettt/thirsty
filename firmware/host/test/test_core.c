// Host unit tests for the portable firmware: drivers, outage buffer, wake
// cycle, OTA policy. `make -C firmware/host test`
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "../simdev.h"
#include "thirsty/app.h"
#include "thirsty/ota_policy.h"
#include "thirsty/sensors.h"

static int failures, checks;
#define CHECK(c)                                                              \
    do {                                                                      \
        checks++;                                                             \
        if (!(c)) {                                                           \
            failures++;                                                       \
            fprintf(stderr, "%s:%d: CHECK failed: %s\n", __FILE__, __LINE__, #c); \
        }                                                                     \
    } while (0)
#define NEAR(a, b, eps) CHECK(fabs((double)(a) - (double)(b)) <= (eps))

// ------------------------------------------------------------ a scriptable HAL

typedef struct {
    uint32_t clock;
    uint8_t i2c_rx[8];
    int i2c_rx_len;
    int i2c_fail;
    int soil[SOIL_SAMPLES];
    int soil_i;
    int net_ok;          // net_up result
    int publish_fail_at; // fail the Nth publish (1-based), 0 = never
    int publishes;
    char last_payload[2048];
    int net_ups, hooks;
    uint32_t published_ts[2048];
    int n_published_ts;
} fake_t;

static uint32_t f_now(void *c) { return ((fake_t *)c)->clock; }
static void f_delay(void *c, uint32_t ms) { (void)c, (void)ms; }
static int f_i2c_w(void *c, uint8_t a, const uint8_t *b, size_t n) {
    (void)a, (void)b, (void)n;
    return ((fake_t *)c)->i2c_fail ? -1 : 0;
}
static int f_i2c_r(void *c, uint8_t a, uint8_t *b, size_t n) {
    fake_t *f = c;
    (void)a;
    if (f->i2c_fail || (int)n > f->i2c_rx_len) return -1;
    memcpy(b, f->i2c_rx, n);
    return 0;
}
static int f_soil(void *c) {
    fake_t *f = c;
    return f->soil[f->soil_i++ % SOIL_SAMPLES];
}
static int f_batt(void *c) { (void)c; return 3900; }
static void f_pwr(void *c, bool on) { (void)c, (void)on; }
static int f_up(void *c, uint32_t t) {
    fake_t *f = c;
    (void)t;
    f->net_ups++;
    return f->net_ok ? 0 : -1;
}
static int f_pub(void *c, const char *topic, const char *p, size_t n) {
    fake_t *f = c;
    (void)topic;
    f->publishes++;
    if (f->publish_fail_at && f->publishes == f->publish_fail_at) return -1;
    memcpy(f->last_payload, p, n);
    f->last_payload[n] = 0;
    // collect timestamps: each row starts with "[<ts>,"
    for (const char *q = strstr(p, "\"r\":[") + 5; (q = strchr(q, '[')) != NULL; q++)
        f->published_ts[f->n_published_ts++] = (uint32_t)strtoul(q + 1, NULL, 10);
    return 0;
}
static void f_hook(void *c) { ((fake_t *)c)->hooks++; }
static void f_down(void *c) { (void)c; }

static hal_t fake_hal(fake_t *f) {
    hal_t h = {f, f_now, f_delay, f_i2c_w, f_i2c_r, f_soil, f_batt, f_pwr, f_up, f_pub, f_hook, f_down};
    return h;
}

static app_config_t cfg(void) {
    app_config_t c = {.device_id = "t-01", .fw_version = "1.0.0", .interval_s = 900, .upload_every = 4,
                      .dry_pct = 30, .net_timeout_ms = 10000, .soil_cal = {3000, 1250}};
    return c;
}

static void set_soil(fake_t *f, int raw) {
    for (int i = 0; i < SOIL_SAMPLES; i++) f->soil[i] = raw;
}

// --------------------------------------------------------------------- drivers

static void test_sht31(void) {
    const uint8_t beef[2] = {0xBE, 0xEF};
    CHECK(sht31_crc8(beef, 2) == 0x92); // the datasheet's own example

    fake_t f = {0};
    hal_t h = fake_hal(&f);
    // 25.0 C, 50% RH
    uint16_t t = (uint16_t)lround((25.0 + 45.0) * 65535.0 / 175.0), rh = 32768;
    uint8_t rx[6] = {t >> 8, t & 0xFF, 0, rh >> 8, rh & 0xFF, 0};
    rx[2] = sht31_crc8(rx, 2);
    rx[5] = sht31_crc8(rx + 3, 2);
    memcpy(f.i2c_rx, rx, 6);
    f.i2c_rx_len = 6;
    float tc, hp;
    CHECK(sht31_read(&h, &tc, &hp) == 0);
    NEAR(tc, 25.0, 0.01);
    NEAR(hp, 50.0, 0.01);

    f.i2c_rx[1] ^= 0x01; // one flipped bit on the bus
    CHECK(sht31_read(&h, &tc, &hp) == -2);
    f.i2c_fail = 1;
    CHECK(sht31_read(&h, &tc, &hp) == -1);
}

static void test_bh1750(void) {
    NEAR(bh1750_count_to_lux(12000), 10000.0, 0.01);
    NEAR(bh1750_count_to_lux(65535), 54612.5, 0.01);
    fake_t f = {.i2c_rx = {0x2E, 0xE0}, .i2c_rx_len = 2}; // 12000
    hal_t h = fake_hal(&f);
    float lux;
    CHECK(bh1750_read_lux(&h, &lux) == 0);
    NEAR(lux, 10000.0, 0.01);
}

static void test_soil(void) {
    soil_cal_t c = {3000, 1250};
    NEAR(soil_raw_to_pct(&c, 3000), 0.0, 1e-4);
    NEAR(soil_raw_to_pct(&c, 1250), 100.0, 1e-4);
    NEAR(soil_raw_to_pct(&c, 2125), 50.0, 1e-4);
    NEAR(soil_raw_to_pct(&c, 3500), 0.0, 1e-4); // drier than air: clamped
    NEAR(soil_raw_to_pct(&c, 900), 100.0, 1e-4);
    soil_cal_t bad = {1000, 2000};
    CHECK(soil_raw_to_pct(&bad, 1500) < 0); // inverted calibration is an error

    // One wild sample (a spark of noise) does not move the median.
    fake_t f = {0};
    hal_t h = fake_hal(&f);
    set_soil(&f, 2000);
    f.soil[3] = 100;
    uint16_t raw;
    CHECK(soil_read_raw(&h, &raw) == 0 && raw == 2000);
    f.soil[5] = 5000; // impossible for a 12-bit ADC
    f.soil_i = 0;
    CHECK(soil_read_raw(&h, &raw) == -1);
}

// ---------------------------------------------------------------------- ring

static void test_ring(void) {
    static ring_t g;
    ring_init(&g);
    reading_t r = {0};
    int lost = 0;
    for (uint32_t i = 0; i < RING_CAP + 10; i++) {
        r.ts = i;
        lost += ring_push(&g, &r);
    }
    CHECK(lost == 10);
    CHECK(g.count == RING_CAP);
    CHECK(ring_at(&g, 0)->ts == 10); // oldest kept is the 11th pushed
    CHECK(ring_at(&g, RING_CAP - 1)->ts == RING_CAP + 9);
    ring_drop(&g, 5);
    CHECK(g.count == RING_CAP - 5 && ring_at(&g, 0)->ts == 15);
    ring_drop(&g, 1000);
    CHECK(g.count == 0);
    CHECK(sizeof(reading_t) == 16);
}

static void test_state_crc(void) {
    static app_state_t st;
    memset(&st, 0xA5, sizeof st); // what RTC memory holds after a power-on
    CHECK(!app_state_valid(&st));
    app_state_init(&st);
    CHECK(app_state_valid(&st));
    st.ring.r[7].lux ^= 1; // one bit flipped by a brownout
    CHECK(!app_state_valid(&st));
}

// ---------------------------------------------------------------- the cycle

static void test_encode(void) {
    static app_state_t st;
    app_state_init(&st);
    app_config_t c = cfg();
    reading_t r = {.ts = 1767225600, .moisture_x10 = 423, .temp_x10 = -15, .rh_x10 = 501,
                   .lux = 54612, .battery_mv = 3987, .flags = 2};
    for (int i = 0; i < BATCH_MAX; i++) ring_push(&st.ring, &r);
    static char out[1536];
    int n = app_encode_batch(out, sizeof out, &c, &st, BATCH_MAX);
    CHECK(n > 0 && n < 1536);
    CHECK(strncmp(out, "{\"v\":1,\"id\":\"t-01\",\"fw\":\"1.0.0\",\"dropped\":0,\"r\":[[1767225600,423,-15,501,54612,3987,2],", 87) == 0);
    CHECK(out[n - 1] == '}' && out[n - 2] == ']');
    char small[100];
    CHECK(app_encode_batch(small, sizeof small, &c, &st, BATCH_MAX) == -1); // never truncates
}

static void test_cycle_outage_then_catch_up(void) {
    static app_state_t st;
    memset(&st, 0, sizeof st);
    fake_t f = {.clock = 1767225600, .net_ok = 1, .i2c_rx_len = 6};
    hal_t h = fake_hal(&f);
    app_config_t c = cfg();
    set_soil(&f, 2000); // ~57%

    cycle_result_t r = app_cycle(&h, &c, &st);
    CHECK(r.cold_start && r.have_reading);
    CHECK(!r.net_attempted); // 1 reading buffered, uploads at 4

    for (int i = 0; i < 3; i++) {
        f.clock += 900;
        r = app_cycle(&h, &c, &st);
    }
    CHECK(r.net_ok && r.sent == 4 && st.ring.count == 0);

    // Wi-Fi goes away for 40 cycles (10 hours).
    f.net_ok = 0;
    int attempts_before = f.net_ups;
    for (int i = 0; i < 40; i++) {
        f.clock += 900;
        r = app_cycle(&h, &c, &st);
    }
    CHECK(st.ring.count == 40);
    int attempts = f.net_ups - attempts_before;
    // Backoff 1,2,4,8,16 cycles: far fewer than 37 attempts at full cadence.
    CHECK(attempts > 3 && attempts <= 8);

    f.net_ok = 1;
    int sent = 0;
    for (int i = 0; i < 20 && st.ring.count; i++) {
        f.clock += 900;
        r = app_cycle(&h, &c, &st);
        sent += r.sent;
    }
    CHECK(st.ring.count == 0);
    CHECK(sent >= 40);
    CHECK(st.dropped == 0);
    // Every reading published exactly once, in order, no gaps.
    CHECK(f.n_published_ts > 44);
    int ordered = 1;
    for (int i = 1; i < f.n_published_ts; i++)
        if (f.published_ts[i] != f.published_ts[i - 1] + 900) ordered = 0;
    CHECK(ordered);
}

static void test_cycle_partial_publish_keeps_unacked(void) {
    static app_state_t st;
    app_state_init(&st);
    fake_t f = {.clock = 1767225600, .net_ok = 0, .i2c_rx_len = 6};
    hal_t h = fake_hal(&f);
    app_config_t c = cfg();
    set_soil(&f, 2000);
    for (int i = 0; i < 60; i++) { // 60 readings buffered: 3 messages (24+24+12)
        f.clock += 900;
        st.next_net_cycle = 0;
        app_state_seal(&st); // test pokes the state, so re-seal it
        app_cycle(&h, &c, &st);
    }
    CHECK(st.ring.count == 60);
    f.net_ok = 1;
    f.publish_fail_at = f.publishes + 2; // second message never gets its PUBACK
    st.next_net_cycle = 0;
    app_state_seal(&st);
    f.clock += 900;
    cycle_result_t r = app_cycle(&h, &c, &st);
    CHECK(!r.net_ok && r.sent == 24 && r.messages == 1);
    CHECK(st.ring.count == 61 - 24); // the unacknowledged 24 are still here
    CHECK(f.hooks == 0);             // no OTA check on a failed session
    CHECK(st.fail_streak == 8 && st.next_net_cycle == st.cycle + BACKOFF_MAX_CYCLES); // a half-failed session still counts as a failure
}

static void test_cycle_dry_uploads_now(void) {
    static app_state_t st;
    app_state_init(&st);
    fake_t f = {.clock = 1767225600, .net_ok = 1, .i2c_rx_len = 6};
    hal_t h = fake_hal(&f);
    app_config_t c = cfg();
    set_soil(&f, 2700); // ~17%: dry
    cycle_result_t r = app_cycle(&h, &c, &st);
    CHECK(r.net_ok && r.sent == 1); // did not wait for 4 readings
    f.clock += 900;
    r = app_cycle(&h, &c, &st);
    CHECK(!r.net_attempted); // only once per dry spell
    set_soil(&f, 1500);     // watered
    for (int i = 0; i < 3; i++) {
        f.clock += 900;
        app_cycle(&h, &c, &st);
    }
    set_soil(&f, 2700); // dry again: a new spell, upload right away again
    f.clock += 900;
    r = app_cycle(&h, &c, &st);
    CHECK(r.net_attempted);
}

static void test_cycle_no_clock(void) {
    static app_state_t st;
    app_state_init(&st);
    fake_t f = {.clock = 0, .net_ok = 0, .i2c_rx_len = 6};
    hal_t h = fake_hal(&f);
    app_config_t c = cfg();
    cycle_result_t r = app_cycle(&h, &c, &st);
    CHECK(!r.have_reading && r.net_attempted && st.ring.count == 0);
    CHECK(r.sleep_s == 900);
}

static void test_sensor_faults_are_flagged(void) {
    static app_state_t st;
    app_state_init(&st);
    fake_t f = {.clock = 1767225600, .net_ok = 1, .i2c_fail = 1};
    hal_t h = fake_hal(&f);
    app_config_t c = cfg();
    set_soil(&f, 2000);
    cycle_result_t r = app_cycle(&h, &c, &st);
    CHECK(r.reading.flags == (READING_LIGHT_ERR | READING_AIR_ERR));
    CHECK(r.reading.moisture_x10 > 0);
}

// ----------------------------------------------------------------- OTA policy

static void test_ota(void) {
    CHECK(semver_cmp("1.2.10", "1.2.9") > 0);
    CHECK(semver_cmp("1.10.0", "1.9.9") > 0);
    CHECK(semver_cmp("2.0.0", "2.0.0") == 0);
    CHECK(semver_cmp("1.2", "1.2.0") == -2);
    CHECK(semver_cmp("1.2.0-rc1", "1.2.0") == -2);

    const char *good = "{\"version\":\"1.1.0\",\"url\":\"https://fw.example/t-1.1.0.bin\","
                       "\"sha256\":\"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08\"}";
    ota_offer_t o;
    CHECK(ota_parse_offer(good, (int)strlen(good), &o) == 0);
    CHECK(strcmp(o.version, "1.1.0") == 0);
    CHECK(ota_decide("1.0.0", &o, 3900) == OTA_APPLY);
    CHECK(ota_decide("1.0.0", &o, 3500) == OTA_SKIP_LOW_BATTERY);
    CHECK(ota_decide("1.1.0", &o, 3900) == OTA_SKIP_NOT_NEWER);
    CHECK(ota_decide("1.2.0", &o, 3900) == OTA_SKIP_NOT_NEWER); // no downgrades

    const char *http = "{\"version\":\"1.1.0\",\"url\":\"http://fw.example/x.bin\","
                       "\"sha256\":\"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08\"}";
    CHECK(ota_parse_offer(http, (int)strlen(http), &o) != 0);
    const char *short_sha = "{\"version\":\"1.1.0\",\"url\":\"https://x/y.bin\",\"sha256\":\"abc\"}";
    CHECK(ota_parse_offer(short_sha, (int)strlen(short_sha), &o) != 0);
    CHECK(ota_parse_offer("{}", 2, &o) != 0);
}

// --------------------------------------------------- the simulated device

static void test_simdev_drivers_roundtrip(void) {
    // The real drivers read the simulated chips correctly.
    simdev_t d;
    memset(&d, 0, sizeof d);
    d.plant = (plant_t){.k = 0.03, .m_full = 80, .m_residual = 5, .peak_lux = 10000, .temp_mean = 21,
                        .owner_notice = 20, .owner_delay_h = 5};
    plant_init(&d.plant, 3);
    d.air_raw = 3000;
    d.water_raw = 1250;
    d.vclock = 1767225600 + 17 * 3600; // noon EST
    d.plant.tz_offset_s = -5 * 3600;
    d.power = POWER_DEFAULT;
    hal_t h;
    simdev_hal(&d, &h);
    float t, rh, lux;
    CHECK(sht31_read(&h, &t, &rh) == 0);
    NEAR(t, plant_temp(&d.plant, d.vclock), 0.6);
    CHECK(bh1750_read_lux(&h, &lux) == 0);
    CHECK(lux > 1000);
    uint16_t raw;
    soil_cal_t cal = {3000, 1250};
    CHECK(soil_read_raw(&h, &raw) == 0);
    NEAR(soil_raw_to_pct(&cal, raw), d.plant.m, 2.0);
    CHECK(d.charge_mAs > 0); // sensor reads cost energy
}

int main(void) {
    test_sht31();
    test_bh1750();
    test_soil();
    test_ring();
    test_state_crc();
    test_encode();
    test_cycle_outage_then_catch_up();
    test_cycle_partial_publish_keeps_unacked();
    test_cycle_dry_uploads_now();
    test_cycle_no_clock();
    test_sensor_faults_are_flagged();
    test_ota();
    test_simdev_drivers_roundtrip();
    printf("%d checks, %d failures\n", checks, failures);
    return failures ? 1 : 0;
}
