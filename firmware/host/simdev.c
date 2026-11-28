#include "simdev.h"

#include <math.h>
#include <string.h>
#include <time.h>

#ifdef WITH_MOSQUITTO
#include <mosquitto.h>
#endif

// Current model. Sources and the arithmetic are in docs/power-budget.md.
const power_model_t POWER_DEFAULT = {
    .sleep_uA = 14.5,   // FireBeetle 2 ESP32-E 13 uA + BH1750 power-down + SHT31 idle
    .wake_mA = 30.0,    // ESP32 at 80 MHz, radio off, flash active
    .boot_ms = 250.0,   // deep-sleep wake to app_main, image validation skipped
    .probe_mA = 5.0,    // SEN0193 operating current
    .wifi_mA = 120.0,   // average over association, DHCP and TLS (peaks ~240 mA)
    .wifi_ok_ms = 2500, // association + DHCP ~1.5 s, mutual-TLS handshake (ECDSA) ~1 s
    .publish_ms = 80,   // one QoS 1 message and its PUBACK on a home LAN
    .battery_mAh = 1600 // 2000 mAh LiPo, 80% usable before the 3.6 V OTA floor
};

static void charge(simdev_t *d, double mA, double ms) {
    d->charge_mAs += mA * ms / 1000.0;
    d->vclock += ms / 1000.0;
    d->awake_s += ms / 1000.0;
    plant_step(&d->plant, d->vclock - ms / 1000.0, ms / 1000.0);
}

void simdev_sleep(simdev_t *d, double s) {
    d->charge_mAs += d->power.sleep_uA / 1000.0 * s;
    plant_step(&d->plant, d->vclock, s);
    d->vclock += s;
}

void simdev_boot(simdev_t *d) { charge(d, d->power.wake_mA, d->power.boot_ms); }

bool simdev_in_outage(const simdev_t *d, double t) {
    for (int i = 0; i < d->n_outages; i++) {
        if (t >= d->outages[i].start && t < d->outages[i].end) return true;
    }
    return false;
}

// ------------------------------------------------------------------ basics

static uint32_t sim_now(void *ctx) { return (uint32_t)((simdev_t *)ctx)->vclock; }

static void sim_delay(void *ctx, uint32_t ms) {
    simdev_t *d = ctx;
    charge(d, d->power.wake_mA + (d->probe_on ? d->power.probe_mA : 0), ms);
}

// ------------------------------------------------------ fake I2C chips

static bool i2c_fault(simdev_t *d) {
    return d->i2c_fault_rate > 0 && rng_uniform(&d->plant.rng) < d->i2c_fault_rate;
}

static int sim_i2c_write(void *ctx, uint8_t addr, const uint8_t *buf, size_t len) {
    simdev_t *d = ctx;
    if (i2c_fault(d)) return -1;
    if (addr == BH1750_ADDR && len == 1) {
        d->bh_cmd = buf[0];
        return 0;
    }
    if (addr == SHT31_ADDR && len == 2 && buf[0] == 0x24 && buf[1] == 0x00) {
        d->sht_pending = 1;
        return 0;
    }
    return -1; // unknown address: NACK
}

static int sim_i2c_read(void *ctx, uint8_t addr, uint8_t *buf, size_t len) {
    simdev_t *d = ctx;
    if (i2c_fault(d)) return -1;
    if (addr == BH1750_ADDR && len == 2 && d->bh_cmd == 0x20) {
        double lux = plant_lux(&d->plant, d->vclock) * (1.0 + 0.02 * rng_normal(&d->plant.rng));
        double count = lux * 1.2;
        if (count < 0) count = 0;
        if (count > 65535) count = 65535;
        uint16_t c = (uint16_t)count;
        buf[0] = (uint8_t)(c >> 8);
        buf[1] = (uint8_t)c;
        d->bh_cmd = 0; // one-time mode: the chip powers down after measuring
        return 0;
    }
    if (addr == SHT31_ADDR && len == 6 && d->sht_pending) {
        double t = plant_temp(&d->plant, d->vclock) + 0.1 * rng_normal(&d->plant.rng);
        double h = plant_rh(&d->plant, d->vclock) + 1.0 * rng_normal(&d->plant.rng);
        uint16_t tr = (uint16_t)lround((t + 45.0) * 65535.0 / 175.0);
        uint16_t hr = (uint16_t)lround(h * 65535.0 / 100.0);
        buf[0] = (uint8_t)(tr >> 8);
        buf[1] = (uint8_t)tr;
        buf[2] = sht31_crc8(buf, 2);
        buf[3] = (uint8_t)(hr >> 8);
        buf[4] = (uint8_t)hr;
        buf[5] = sht31_crc8(buf + 3, 2);
        d->sht_pending = 0;
        return 0;
    }
    return -1;
}

// ------------------------------------------------------------ soil probe

int simdev_soil_counts(simdev_t *d, double moisture, double temp) {
    // Linear between the air and water points, ~0.7% of span noise, and a
    // capacitive probe's temperature drift (+1.5 counts per degree C).
    double span = (double)d->air_raw - (double)d->water_raw;
    double c = d->air_raw - span * moisture / 100.0 + 12.0 * rng_normal(&d->plant.rng) +
               1.5 * (temp - 21.0);
    if (c < 0) c = 0;
    if (c > 4095) c = 4095;
    return (int)lround(c);
}

static int sim_soil(void *ctx) {
    simdev_t *d = ctx;
    if (!d->probe_on) return 0; // unpowered probe reads ~0, as on the real board
    return simdev_soil_counts(d, d->plant.m, plant_temp(&d->plant, d->vclock));
}

static int sim_batt(void *ctx) {
    simdev_t *d = ctx;
    // Rough LiPo curve: 4.15 V full to 3.6 V at the usable-capacity floor.
    double used = d->charge_mAs / 3600.0 / d->power.battery_mAh;
    if (used > 1) used = 1;
    return (int)(4150 - 550 * used);
}

static void sim_power(void *ctx, bool on) {
    simdev_t *d = ctx;
    d->probe_on = on;
}

// --------------------------------------------------------------- network

#ifdef WITH_MOSQUITTO
static void on_connect(struct mosquitto *m, void *ud, int rc) {
    (void)m;
    ((simdev_t *)ud)->connected = rc == 0 ? 1 : -1;
}
static void on_publish(struct mosquitto *m, void *ud, int mid) {
    (void)m;
    ((simdev_t *)ud)->acked_mid = mid;
}

// Pumps the libmosquitto loop until cond() or ~5 s of real time.
static int pump(simdev_t *d, int (*cond)(simdev_t *, int), int arg) {
    for (int i = 0; i < 500; i++) {
        if (cond(d, arg)) return 0;
        if (mosquitto_loop(d->mosq, 10, 1) != MOSQ_ERR_SUCCESS) return -1;
    }
    return cond(d, arg) ? 0 : -1;
}
static int is_connected(simdev_t *d, int a) {
    (void)a;
    return d->connected != 0;
}
static int is_acked(simdev_t *d, int mid) { return d->acked_mid == mid; }
#endif

int simdev_net_global_init(void) {
#ifdef WITH_MOSQUITTO
    return mosquitto_lib_init();
#else
    return 0;
#endif
}

void simdev_net_global_cleanup(void) {
#ifdef WITH_MOSQUITTO
    mosquitto_lib_cleanup();
#endif
}

static int sim_net_up(void *ctx, uint32_t timeout_ms) {
    simdev_t *d = ctx;
    d->net_attempts++;
    if (simdev_in_outage(d, d->vclock)) {
        charge(d, d->power.wifi_mA, timeout_ms); // scans until it gives up
        d->net_failures++;
        return -1;
    }
    charge(d, d->power.wifi_mA, d->power.wifi_ok_ms);
    if (!d->net.host) return 0;
#ifdef WITH_MOSQUITTO
    if (!d->mosq) {
        d->mosq = mosquitto_new(d->id, true, d);
        mosquitto_connect_callback_set(d->mosq, on_connect);
        mosquitto_publish_callback_set(d->mosq, on_publish);
        if (mosquitto_tls_set(d->mosq, d->net.cafile, NULL, d->net.certfile, d->net.keyfile, NULL) !=
            MOSQ_ERR_SUCCESS) {
            fprintf(stderr, "%s: tls setup failed\n", d->id);
            return -1;
        }
    }
    d->connected = 0;
    if (mosquitto_connect(d->mosq, d->net.host, d->net.port, 30) != MOSQ_ERR_SUCCESS ||
        pump(d, is_connected, 0) != 0 || d->connected != 1) {
        d->net_failures++;
        fprintf(stderr, "%s: broker connect failed\n", d->id);
        return -1;
    }
    return 0;
#else
    fprintf(stderr, "built without libmosquitto\n");
    return -1;
#endif
}

static int sim_publish(void *ctx, const char *topic, const char *payload, size_t len) {
    simdev_t *d = ctx;
    charge(d, d->power.wifi_mA, d->power.publish_ms);
    if (d->net.host) {
#ifdef WITH_MOSQUITTO
        int mid;
        if (mosquitto_publish(d->mosq, &mid, topic, (int)len, payload, 1, false) != MOSQ_ERR_SUCCESS ||
            pump(d, is_acked, mid) != 0)
            return -1;
#else
        return -1;
#endif
    }
    if (d->published_log) fprintf(d->published_log, "%s %.*s\n", topic, (int)len, payload);
    d->messages++;
    return 0;
}

static void sim_net_down(void *ctx) {
    simdev_t *d = ctx;
#ifdef WITH_MOSQUITTO
    if (d->mosq && d->connected == 1) {
        mosquitto_disconnect(d->mosq);
        mosquitto_loop(d->mosq, 10, 1);
    }
    d->connected = 0;
#else
    (void)d;
#endif
}

void simdev_hal(simdev_t *d, hal_t *hal) {
    memset(hal, 0, sizeof *hal);
    hal->ctx = d;
    hal->now = sim_now;
    hal->delay_ms = sim_delay;
    hal->i2c_write = sim_i2c_write;
    hal->i2c_read = sim_i2c_read;
    hal->soil_adc_raw = sim_soil;
    hal->battery_mv = sim_batt;
    hal->sensor_power = sim_power;
    hal->net_up = sim_net_up;
    hal->publish = sim_publish;
    hal->net_down = sim_net_down;
}
