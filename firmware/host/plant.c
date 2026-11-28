#include "plant.h"

#include <math.h>

double rng_uniform(uint64_t *s) {
    // xorshift64*
    uint64_t x = *s;
    x ^= x >> 12;
    x ^= x << 25;
    x ^= x >> 27;
    *s = x;
    return (double)((x * 0x2545F4914F6CDD1DULL) >> 11) / 9007199254740992.0;
}

double rng_normal(uint64_t *s) {
    double u1 = rng_uniform(s), u2 = rng_uniform(s);
    if (u1 < 1e-12) u1 = 1e-12;
    return sqrt(-2.0 * log(u1)) * cos(2.0 * M_PI * u2);
}

void plant_init(plant_t *p, uint64_t seed) {
    p->rng = seed * 0x9E3779B97F4A7C15ULL + 1;
    p->m = p->m_full;
    p->cloud = 1.0;
    p->day = -1;
    p->water_at = 0;
    p->waterings = 0;
}

static double local_hour(const plant_t *p, double t) {
    double s = fmod(t + p->tz_offset_s, 86400.0);
    if (s < 0) s += 86400.0;
    return s / 3600.0;
}

static void new_day_weather(plant_t *p, double t) {
    int64_t d = (int64_t)floor((t + p->tz_offset_s) / 86400.0);
    if (d != p->day) {
        p->day = d;
        p->cloud = 0.3 + 0.7 * rng_uniform(&p->rng); // overcast .. clear
    }
}

static double sun(const plant_t *p, double t) {
    double h = local_hour(p, t);
    if (h < 6.5 || h > 19.5) return 0.0;
    return sin(M_PI * (h - 6.5) / 13.0);
}

double plant_lux(plant_t *p, double t) {
    new_day_weather(p, t);
    double lux = p->peak_lux * p->cloud * sun(p, t);
    double h = local_hour(p, t);
    if (h >= 18.0 && h < 23.0) lux += 150.0; // room lights in the evening
    return lux < 0 ? 0 : lux;
}

double plant_temp(plant_t *p, double t) {
    double h = local_hour(p, t);
    return p->temp_mean + 2.5 * sin(2.0 * M_PI * (h - 9.0) / 24.0) + 0.6 * p->cloud * sun(p, t);
}

double plant_rh(plant_t *p, double t) {
    double rh = 50.0 - 2.0 * (plant_temp(p, t) - p->temp_mean);
    return rh < 15 ? 15 : rh > 90 ? 90 : rh;
}

void plant_step(plant_t *p, double t, double dt) {
    // Integrate in steps of at most 5 minutes so the day/night shape is kept.
    while (dt > 0) {
        double h = dt > 300.0 ? 300.0 : dt;
        double lux = plant_lux(p, t);
        double temp = plant_temp(p, t);
        double et = 0.25 + 0.75 * (lux / 10000.0) + 0.05 * (temp - 21.0);
        if (et < 0.1) et = 0.1;
        double avail = p->m - p->m_residual;
        if (avail < 0) avail = 0;
        p->m -= p->k * et * avail * (h / 3600.0);

        if (p->water_at == 0 && p->m < p->owner_notice) {
            // Some owners water within the hour, some forget for a day.
            double delay = p->owner_delay_h * (0.4 + 1.2 * rng_uniform(&p->rng));
            p->water_at = t + delay * 3600.0;
        }
        if (p->water_at != 0 && t >= p->water_at) {
            p->m = p->m_full + 3.0 * rng_normal(&p->rng);
            if (p->m > 95) p->m = 95;
            p->water_at = 0;
            p->waterings++;
        }
        t += h;
        dt -= h;
    }
}
