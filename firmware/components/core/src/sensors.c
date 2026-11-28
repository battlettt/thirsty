#include "thirsty/sensors.h"

#include <string.h>

// ---------------------------------------------------------------- BH1750

#define BH1750_POWER_ON 0x01
#define BH1750_ONE_TIME_H_RES 0x20
#define BH1750_MEAS_MS 180 // datasheet max for H-resolution mode

float bh1750_count_to_lux(uint16_t count) { return (float)count / 1.2f; }

int bh1750_read_lux(const hal_t *hal, float *lux) {
    uint8_t cmd = BH1750_POWER_ON;
    if (hal->i2c_write(hal->ctx, BH1750_ADDR, &cmd, 1) != 0) return -1;
    cmd = BH1750_ONE_TIME_H_RES;
    if (hal->i2c_write(hal->ctx, BH1750_ADDR, &cmd, 1) != 0) return -1;
    hal->delay_ms(hal->ctx, BH1750_MEAS_MS);
    uint8_t buf[2];
    if (hal->i2c_read(hal->ctx, BH1750_ADDR, buf, 2) != 0) return -1;
    *lux = bh1750_count_to_lux((uint16_t)((buf[0] << 8) | buf[1]));
    return 0;
}

// ---------------------------------------------------------------- SHT31

#define SHT31_MEAS_MS 16 // high repeatability: 15.5 ms max

uint8_t sht31_crc8(const uint8_t *data, size_t len) {
    uint8_t crc = 0xFF;
    for (size_t i = 0; i < len; i++) {
        crc ^= data[i];
        for (int b = 0; b < 8; b++) {
            crc = (crc & 0x80) ? (uint8_t)((crc << 1) ^ 0x31) : (uint8_t)(crc << 1);
        }
    }
    return crc;
}

int sht31_read(const hal_t *hal, float *temp_c, float *rh_pct) {
    const uint8_t cmd[2] = {0x24, 0x00};
    if (hal->i2c_write(hal->ctx, SHT31_ADDR, cmd, 2) != 0) return -1;
    hal->delay_ms(hal->ctx, SHT31_MEAS_MS);
    uint8_t buf[6];
    if (hal->i2c_read(hal->ctx, SHT31_ADDR, buf, 6) != 0) return -1;
    if (sht31_crc8(buf, 2) != buf[2] || sht31_crc8(buf + 3, 2) != buf[5]) return -2;
    uint16_t t = (uint16_t)((buf[0] << 8) | buf[1]);
    uint16_t h = (uint16_t)((buf[3] << 8) | buf[4]);
    *temp_c = -45.0f + 175.0f * (float)t / 65535.0f;
    *rh_pct = 100.0f * (float)h / 65535.0f;
    return 0;
}

// ---------------------------------------------------------------- soil

#define SOIL_SETTLE_MS 100 // the probe's 555 oscillator needs time after power-up

static void sort_u16(uint16_t *v, int n) {
    for (int i = 1; i < n; i++) {
        uint16_t x = v[i];
        int j = i - 1;
        while (j >= 0 && v[j] > x) {
            v[j + 1] = v[j];
            j--;
        }
        v[j + 1] = x;
    }
}

int soil_read_raw(const hal_t *hal, uint16_t *raw) {
    uint16_t s[SOIL_SAMPLES];
    hal->sensor_power(hal->ctx, true);
    hal->delay_ms(hal->ctx, SOIL_SETTLE_MS);
    int rc = 0;
    for (int i = 0; i < SOIL_SAMPLES; i++) {
        int v = hal->soil_adc_raw(hal->ctx);
        if (v < 0 || v > 4095) {
            rc = -1;
            break;
        }
        s[i] = (uint16_t)v;
    }
    hal->sensor_power(hal->ctx, false);
    if (rc != 0) return rc;
    sort_u16(s, SOIL_SAMPLES);
    *raw = s[SOIL_SAMPLES / 2];
    return 0;
}

float soil_raw_to_pct(const soil_cal_t *cal, uint16_t raw) {
    float span = (float)cal->air_raw - (float)cal->water_raw;
    if (span <= 0) return -1.0f; // uncalibrated or inverted calibration
    float pct = 100.0f * ((float)cal->air_raw - (float)raw) / span;
    if (pct < 0) pct = 0;
    if (pct > 100) pct = 100;
    return pct;
}
