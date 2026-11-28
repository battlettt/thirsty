// Sensor drivers. Each one is a few dozen lines of protocol logic over the HAL,
// so it can be unit-tested against a fake bus on a laptop.
#ifndef THIRSTY_SENSORS_H
#define THIRSTY_SENSORS_H

#include "thirsty/hal.h"

#ifdef __cplusplus
extern "C" {
#endif

// BH1750 ambient light sensor (I2C, ADDR pin low = 0x23).
#define BH1750_ADDR 0x23
// One-time high-resolution measurement: the chip measures once (max 180 ms),
// then powers itself down, so it draws nothing between readings.
int bh1750_read_lux(const hal_t *hal, float *lux);
// Raw 16-bit count to lux, from the datasheet: lux = count / 1.2.
float bh1750_count_to_lux(uint16_t count);

// SHT31 temperature and humidity (I2C, ADDR pin low = 0x44).
#define SHT31_ADDR 0x44
// Single shot, high repeatability, no clock stretching (command 0x2400).
// Fails with -2 if either CRC does not match, so a glitch on the bus never
// turns into a reading of -45 C.
int sht31_read(const hal_t *hal, float *temp_c, float *rh_pct);
// CRC-8, polynomial 0x31, init 0xFF (datasheet section 4.12).
uint8_t sht31_crc8(const uint8_t *data, size_t len);

// Capacitive soil probe on an ADC pin. Raw counts fall as the soil gets
// wetter. Two-point calibration: the reading in dry air and in a glass of
// water. Moisture is reported on that scale, 0% = air, 100% = water.
typedef struct {
    uint16_t air_raw;
    uint16_t water_raw;
} soil_cal_t;

#define SOIL_SAMPLES 9
// Power the probe, wait for it to settle, take SOIL_SAMPLES readings and use
// the median, so one noisy sample cannot fake a watering.
int soil_read_raw(const hal_t *hal, uint16_t *raw);
float soil_raw_to_pct(const soil_cal_t *cal, uint16_t raw);

#ifdef __cplusplus
}
#endif

#endif
