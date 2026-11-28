// One boot = one wake cycle. The ESP32 spends almost all of its life in deep
// sleep, where only the RTC (and the 4.6 KB outage buffer in RTC memory) is
// powered. Each wake runs app_main from the top.
#include "esp_app_desc.h"
#include "esp_attr.h"
#include "esp_sleep.h"
#include "hal_esp32.h"
#include "nvs_flash.h"
#include "sdkconfig.h"
#include "thirsty/app.h"

// Not initialised at boot, so it keeps its contents through deep sleep and
// esp_restart(). After a power loss it holds garbage, which app_cycle detects
// by its CRC and resets.
RTC_NOINIT_ATTR static app_state_t state;

void app_main(void) {
    nvs_flash_init(); // Wi-Fi keeps calibration data in NVS

    hal_t hal;
    hal_esp32_init(&hal, CONFIG_THIRSTY_DEVICE_ID);

    bool verifying = ota_pending_verify();
    app_config_t cfg = {
        .device_id = CONFIG_THIRSTY_DEVICE_ID,
        .fw_version = esp_app_get_description()->version,
        .interval_s = CONFIG_THIRSTY_INTERVAL_S,
        .upload_every = CONFIG_THIRSTY_UPLOAD_EVERY,
        .dry_pct = CONFIG_THIRSTY_DRY_PCT,
        .net_timeout_ms = 10000,
        .soil_cal = {.air_raw = CONFIG_THIRSTY_SOIL_AIR_RAW, .water_raw = CONFIG_THIRSTY_SOIL_WATER_RAW},
        .force_upload = verifying,
    };

    cycle_result_t res = app_cycle(&hal, &cfg, &state);
    if (verifying) ota_confirm(res.net_ok && res.sent > 0);

    hal_esp32_prepare_sleep();
    esp_sleep_enable_timer_wakeup((uint64_t)res.sleep_s * 1000000ULL);
    esp_deep_sleep_start();
}
