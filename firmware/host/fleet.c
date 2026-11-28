// Runs the real firmware logic (app_cycle, drivers, outage buffer) for a fleet
// of simulated plants against a virtual clock.
//
//   fleet run   --host localhost --port 8883 --certs DIR --days 4 [--accel 0] [--report out.json]
//       Four devices publish over MQTT/TLS to a real broker. One dries out and
//       should earn a "water soon" alert; one loses Wi-Fi for 30 hours.
//       --accel 0 runs as fast as possible; --accel 60 is one hour per minute.
//
//   fleet trace --plants 60 --days 45 [--seed 1] > traces.csv
//       No network. Writes what each device would report every 15 minutes,
//       next to the true moisture, for the alert-prediction eval.
#define _POSIX_C_SOURCE 200809L
#include <math.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#include "simdev.h"

#define DRY_PCT 30.0f

typedef struct {
    const char *id;
    double k, m_start, peak_lux, temp, notice, delay_h, fault;
    double outage_from_h, outage_hours; // 0 hours = no outage
} profile_t;

static const profile_t ROSTER[] = {
    // A thirsty fern whose owner only notices once it is well past dry.
    {"fern-01", 0.045, 62, 9000, 22.5, 22, 14, 0.0, 0, 0},
    // Basil on a sunny sill, attentive owner, router dies for 30 hours.
    {"basil-02", 0.035, 80, 14000, 21.5, 38, 3, 0.0, 20, 30},
    // A monstera in a big pot: slow, nothing should happen.
    {"monstera-03", 0.014, 75, 5000, 21.0, 30, 6, 0.0, 0, 0},
    // Pothos with a flaky I2C cable and a short outage.
    {"pothos-04", 0.025, 70, 6000, 20.5, 32, 8, 0.005, 70, 4},
};
#define NDEV (int)(sizeof ROSTER / sizeof ROSTER[0])

static app_config_t make_cfg(const char *id) {
    app_config_t c = {
        .device_id = id,
        .fw_version = "1.0.0",
        .interval_s = 900,
        .upload_every = 4,
        .dry_pct = DRY_PCT,
        .net_timeout_ms = 10000,
        .soil_cal = {.air_raw = 3000, .water_raw = 1250},
    };
    return c;
}

static void setup_dev(simdev_t *d, const profile_t *p, uint64_t seed, double t0) {
    memset(d, 0, sizeof *d);
    d->id = p->id;
    d->plant.k = p->k;
    d->plant.m_full = 80;
    d->plant.m_residual = 5;
    d->plant.peak_lux = p->peak_lux;
    d->plant.temp_mean = p->temp;
    d->plant.owner_notice = p->notice;
    d->plant.owner_delay_h = p->delay_h;
    d->plant.tz_offset_s = -5 * 3600; // Waterloo, Ontario (EST)
    plant_init(&d->plant, seed);
    d->plant.m = p->m_start;
    // Every probe is a little different from the calibration it was given.
    d->air_raw = (uint16_t)(3000 + 15 * rng_normal(&d->plant.rng));
    d->water_raw = (uint16_t)(1250 + 15 * rng_normal(&d->plant.rng));
    d->vclock = t0;
    d->i2c_fault_rate = p->fault;
    d->power = POWER_DEFAULT;
    if (p->outage_hours > 0) {
        d->outages[0].start = t0 + p->outage_from_h * 3600;
        d->outages[0].end = d->outages[0].start + p->outage_hours * 3600;
        d->n_outages = 1;
    }
}

static const char *arg(int argc, char **argv, const char *name, const char *def) {
    for (int i = 2; i + 1 < argc; i++) {
        if (strcmp(argv[i], name) == 0) return argv[i + 1];
    }
    return def;
}

static void real_sleep(double s) {
    if (s <= 0) return;
    struct timespec ts = {(time_t)s, (long)((s - floor(s)) * 1e9)};
    nanosleep(&ts, NULL);
}

static int cmd_run(int argc, char **argv) {
    const char *host = arg(argc, argv, "--host", "localhost");
    int port = atoi(arg(argc, argv, "--port", "8883"));
    const char *certs = arg(argc, argv, "--certs", "certs");
    double days = atof(arg(argc, argv, "--days", "4"));
    double accel = atof(arg(argc, argv, "--accel", "0"));
    const char *report = arg(argc, argv, "--report", NULL);

    static char paths[NDEV][3][256];
    static char ca[256];
    snprintf(ca, sizeof ca, "%s/ca.crt", certs);

    // End the run at the current real time so the dashboard looks live.
    double end = floor((double)time(NULL) / 900.0) * 900.0;
    double t0 = end - days * 86400.0;

    simdev_net_global_init();
    static simdev_t dev[NDEV];
    static app_state_t st[NDEV];
    hal_t hal[NDEV];
    app_config_t cfg[NDEV];
    double next[NDEV], cross[NDEV];
    for (int i = 0; i < NDEV; i++) {
        setup_dev(&dev[i], &ROSTER[i], 1000 + (uint64_t)i, t0 + 37.0 * i);
        snprintf(paths[i][0], 256, "%s/%s.crt", certs, ROSTER[i].id);
        snprintf(paths[i][1], 256, "%s/%s.key", certs, ROSTER[i].id);
        dev[i].net = (sim_net_t){host, port, ca, paths[i][0], paths[i][1]};
        simdev_hal(&dev[i], &hal[i]);
        cfg[i] = make_cfg(ROSTER[i].id);
        memset(&st[i], 0xA5, sizeof st[i]); // power-on garbage: must be detected
        next[i] = dev[i].vclock;
        cross[i] = 0;
    }

    double real0 = (double)time(NULL);
    for (;;) {
        int i = 0;
        for (int j = 1; j < NDEV; j++)
            if (next[j] < next[i]) i = j;
        if (next[i] >= end) break;
        if (accel > 0) real_sleep(real0 + (next[i] - t0) / accel - (double)time(NULL));

        simdev_t *d = &dev[i];
        simdev_sleep(d, next[i] - d->vclock);
        simdev_boot(d);
        cycle_result_t r = app_cycle(&hal[i], &cfg[i], &st[i]);
        if (r.have_reading) d->readings++;
        d->readings_sent += r.sent;
        if (st[i].ring.count > d->max_buffered) d->max_buffered = st[i].ring.count;
        if (cross[i] == 0 && d->plant.m < DRY_PCT) cross[i] = d->vclock;
        if (r.net_attempted)
            printf("%-12s %s cycle=%u reading=%.1f%% sent=%u buffered=%u%s\n", d->id,
                   r.net_ok ? "upload " : "OFFLINE", st[i].cycle, r.reading.moisture_x10 / 10.0, r.sent,
                   st[i].ring.count, simdev_in_outage(d, d->vclock) ? " (wifi outage)" : "");
        next[i] = d->vclock + r.sleep_s;
    }

    FILE *out = report ? fopen(report, "w") : stdout;
    fprintf(out, "{\"days\":%.2f,\"start\":%.0f,\"end\":%.0f,\"devices\":[\n", days, t0, end);
    for (int i = 0; i < NDEV; i++) {
        simdev_t *d = &dev[i];
        double mah_day = d->charge_mAs / 3600.0 / days;
        fprintf(out,
                "%s{\"id\":\"%s\",\"readings\":%d,\"sent\":%d,\"left_on_device\":%u,\"messages\":%d,"
                "\"net_attempts\":%d,\"net_failures\":%d,\"max_buffered\":%d,\"dropped\":%u,"
                "\"waterings\":%d,\"dry_crossed_at\":%.0f,\"outage_start\":%.0f,\"outage_end\":%.0f,"
                "\"mAh_per_day\":%.3f,\"battery_days\":%.0f,\"awake_s_per_day\":%.1f}\n",
                i ? "," : "", d->id, d->readings, d->readings_sent, st[i].ring.count, d->messages,
                d->net_attempts, d->net_failures, d->max_buffered, st[i].dropped, d->plant.waterings,
                cross[i], d->n_outages ? d->outages[0].start : 0, d->n_outages ? d->outages[0].end : 0,
                mah_day, d->power.battery_mAh / mah_day, d->awake_s / days);
    }
    fprintf(out, "]}\n");
    if (out != stdout) fclose(out);
    for (int i = 0; i < NDEV; i++) {
        if (dev[i].readings_sent + st[i].ring.count != dev[i].readings) {
            fprintf(stderr, "%s: readings=%d sent=%d buffered=%u: lost readings\n", dev[i].id,
                    dev[i].readings, dev[i].readings_sent, st[i].ring.count);
            return 1;
        }
    }
    simdev_net_global_cleanup();
    return 0;
}

static int cmd_trace(int argc, char **argv) {
    int plants = atoi(arg(argc, argv, "--plants", "60"));
    double days = atof(arg(argc, argv, "--days", "45"));
    uint64_t seed = (uint64_t)atoll(arg(argc, argv, "--seed", "1"));
    double t0 = 1767225600; // 2026-01-01 UTC, fixed so traces are reproducible

    printf("plant,ts,true_pct,reported_pct,lux,temp_c,waterings\n");
    for (int p = 0; p < plants; p++) {
        uint64_t s = seed * 7919 + (uint64_t)p;
        uint64_t r = s * 0x9E3779B97F4A7C15ULL + 7;
        char id[16];
        snprintf(id, sizeof id, "p%02d", p);
        profile_t prof = {
            .id = id,
            .k = 0.012 + 0.04 * rng_uniform(&r),        // 3..12 days from wet to dry
            .m_start = 60 + 25 * rng_uniform(&r),
            .peak_lux = 3000 + 15000 * rng_uniform(&r),
            .temp = 19 + 5 * rng_uniform(&r),
            .notice = 15 + 30 * rng_uniform(&r),          // a third water before it reaches 30%
            .delay_h = 2 + 30 * rng_uniform(&r),
        };
        simdev_t d;
        setup_dev(&d, &prof, s, t0);
        d.net.host = NULL; // publish always succeeds, nothing leaves the process
        hal_t hal;
        simdev_hal(&d, &hal);
        app_config_t cfg = make_cfg(id);
        app_state_t st;
        app_state_init(&st);
        double end = t0 + days * 86400.0;
        while (d.vclock < end) {
            simdev_boot(&d);
            cycle_result_t res = app_cycle(&hal, &cfg, &st);
            if (res.have_reading && !(res.reading.flags & READING_SOIL_ERR))
                printf("%s,%u,%.2f,%.1f,%u,%.1f,%d\n", id, res.reading.ts, d.plant.m,
                       res.reading.moisture_x10 / 10.0, res.reading.lux, res.reading.temp_x10 / 10.0,
                       d.plant.waterings);
            simdev_sleep(&d, res.sleep_s);
        }
    }
    return 0;
}

int main(int argc, char **argv) {
    signal(SIGPIPE, SIG_IGN); // a broker hang-up must be an error, not a crash
    if (argc >= 2 && strcmp(argv[1], "run") == 0) return cmd_run(argc, argv);
    if (argc >= 2 && strcmp(argv[1], "trace") == 0) return cmd_trace(argc, argv);
    fprintf(stderr, "usage: fleet run|trace [options]\n");
    return 2;
}
