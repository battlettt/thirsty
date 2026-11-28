// A simulated device: hal_t implemented on a laptop.
//
//  - Time is virtual. delay_ms and modelled radio time move the device's own
//    clock forward, so a 4-day run takes seconds and timestamps stay realistic.
//  - The BH1750 and SHT31 are fake I2C chips that answer the real driver with
//    real register bytes (and CRCs), from the plant model.
//  - The soil probe returns ADC counts with noise and a temperature drift,
//    like a real capacitive probe.
//  - The network is a real MQTT-over-TLS connection to Mosquitto (libmosquitto),
//    unless the device is inside a scripted Wi-Fi outage.
//  - Every phase is charged against a battery using the current model in
//    power.h, so the fleet run reports measured energy per day.
#ifndef THIRSTY_SIMDEV_H
#define THIRSTY_SIMDEV_H

#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>

#include "plant.h"
#include "thirsty/app.h"

#define SIM_MAX_OUTAGES 4

typedef struct {
    double start, end; // virtual unix seconds
} outage_t;

typedef struct {
    // network target (NULL host = no network: publish always succeeds)
    const char *host;
    int port;
    const char *cafile, *certfile, *keyfile;
} sim_net_t;

typedef struct {
    double sleep_uA;     // board in deep sleep
    double wake_mA;      // CPU awake (boot, sensors, encoding)
    double boot_ms;      // wake from deep sleep until app_main
    double probe_mA;     // extra while the soil probe is powered
    double wifi_mA;      // average while associating, DHCP, TLS
    double wifi_ok_ms;   // Wi-Fi + DHCP + TLS when the network is there
    double publish_ms;   // per MQTT message including the PUBACK round trip
    double battery_mAh;  // usable capacity
} power_model_t;

extern const power_model_t POWER_DEFAULT;

typedef struct simdev {
    const char *id;
    plant_t plant;
    uint16_t air_raw, water_raw; // what this probe really reads (≈ its calibration)
    double vclock;               // virtual unix seconds
    outage_t outages[SIM_MAX_OUTAGES];
    int n_outages;
    double i2c_fault_rate;       // chance a transaction NACKs

    sim_net_t net;
    power_model_t power;
    struct mosquitto *mosq;
    volatile int connected;
    volatile int acked_mid;

    // fake chip state
    uint8_t bh_cmd, sht_pending;
    bool probe_on;
    double probe_on_since;

    // accounting
    double charge_mAs;
    double awake_s;
    int readings, net_attempts, net_failures, messages, readings_sent;
    int max_buffered;
    FILE *published_log; // optional: every acknowledged payload, one per line
} simdev_t;

void simdev_hal(simdev_t *d, hal_t *hal);
// Charges deep sleep for s seconds and advances the clock.
void simdev_sleep(simdev_t *d, double s);
// Charges the wake-from-deep-sleep boot.
void simdev_boot(simdev_t *d);
bool simdev_in_outage(const simdev_t *d, double t);
// What the probe would read for a given moisture/temperature (for tests).
int simdev_soil_counts(simdev_t *d, double moisture, double temp);

int simdev_net_global_init(void);
void simdev_net_global_cleanup(void);

#endif
