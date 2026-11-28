#ifndef THIRSTY_HAL_ESP32_H
#define THIRSTY_HAL_ESP32_H

#include <stdbool.h>

#include "thirsty/hal.h"

void hal_esp32_init(hal_t *hal, const char *device_id);
void hal_esp32_prepare_sleep(void);

// ota_esp32.c
void ota_consider(const char *msg, int len, int battery_mv);
// Returns true if this boot is the first one of a freshly flashed image that
// has not yet proven itself.
bool ota_pending_verify(void);
void ota_confirm(bool healthy);

#endif
