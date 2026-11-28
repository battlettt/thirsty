// A potted plant, its room and its owner, for simulation.
//
// Soil moisture is on the probe's calibrated scale (0% = dry air, 100% = a
// glass of water). Water leaves the pot by evapotranspiration, which is
// driven by light and warmth, and slows down as the soil dries because the
// remaining water is held more tightly:
//
//     dm/dt = -k * ET(light, temp) * (m - m_residual)
//
// So a pot dries fast in the afternoon, barely at night, and each day a
// little slower than the last. The owner waters some time after noticing the
// pot is dry (or on a schedule), which jumps moisture back up.
#ifndef THIRSTY_PLANT_H
#define THIRSTY_PLANT_H

#include <stdint.h>

typedef struct {
    // parameters
    double k;              // drying rate, 1/hour at ET = 1
    double m_full;         // moisture right after watering
    double m_residual;     // what an air-dry pot settles at
    double peak_lux;       // noon light on a clear day
    double temp_mean;      // room temperature, C
    double owner_notice;   // owner notices the pot is dry below this %
    double owner_delay_h;  // mean hours from noticing to watering
    int tz_offset_s;       // local time for the day/night cycle

    // state
    double m;
    double cloud;          // today's light factor, 0.3..1
    int64_t day;
    double water_at;       // unix time of the next watering, 0 = none planned
    uint64_t rng;
    int waterings;
} plant_t;

void plant_init(plant_t *p, uint64_t seed);
// Advances the model from t to t + dt seconds.
void plant_step(plant_t *p, double t, double dt);
// Current conditions (with a little sensor-independent noise).
double plant_lux(plant_t *p, double t);
double plant_temp(plant_t *p, double t);
double plant_rh(plant_t *p, double t);

double rng_uniform(uint64_t *s);
double rng_normal(uint64_t *s);

#endif
