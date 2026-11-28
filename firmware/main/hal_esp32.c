// The real hardware behind hal_t: FireBeetle 2 ESP32-E, a capacitive soil
// probe, a BH1750 and an SHT31. Pins are in docs/hardware.md.
#include "hal_esp32.h"

#include <stdio.h>
#include <string.h>
#include <sys/time.h>
#include <time.h>

#include "driver/gpio.h"
#include "driver/i2c_master.h"
#include "esp_adc/adc_cali.h"
#include "esp_adc/adc_cali_scheme.h"
#include "esp_adc/adc_oneshot.h"
#include "esp_event.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_netif_sntp.h"
#include "esp_timer.h"
#include "esp_wifi.h"
#include "freertos/FreeRTOS.h"
#include "freertos/event_groups.h"
#include "freertos/task.h"
#include "mqtt_client.h"
#include "sdkconfig.h"

static const char *TAG = "hal";

#define PIN_SDA 21
#define PIN_SCL 22
#define PIN_SENSOR_PWR 26             // powers the soil probe
#define SOIL_ADC_CH ADC_CHANNEL_0     // GPIO36 (ADC1: ADC2 is unusable while Wi-Fi is on)
#define BATT_ADC_CH ADC_CHANNEL_6     // GPIO34, behind the board's 1:2 divider

extern const char ca_crt_start[] asm("_binary_ca_crt_start");
extern const char device_crt_start[] asm("_binary_device_crt_start");
extern const char device_key_start[] asm("_binary_device_key_start");

#define BIT_GOT_IP BIT0
#define BIT_WIFI_FAIL BIT1
#define BIT_MQTT_UP BIT2
#define BIT_PUBACK BIT3
#define BIT_OTA_MSG BIT4

static struct {
    i2c_master_bus_handle_t bus;
    i2c_master_dev_handle_t bh1750, sht31;
    adc_oneshot_unit_handle_t adc;
    adc_cali_handle_t cali;
    bool cali_ok;
    EventGroupHandle_t events;
    esp_netif_t *netif;
    esp_mqtt_client_handle_t mqtt;
    volatile int acked_msg_id;
    char ota_msg[512];
    volatile int ota_len;
    const char *device_id;
} H;

// ------------------------------------------------------------------ basics

static uint32_t esp_now_s(void *ctx) {
    (void)ctx;
    time_t t = time(NULL);
    return t > 1700000000 ? (uint32_t)t : 0; // before 2023 means never synced
}

static void esp_delay_ms(void *ctx, uint32_t ms) {
    (void)ctx;
    vTaskDelay(pdMS_TO_TICKS(ms) ? pdMS_TO_TICKS(ms) : 1);
}

// --------------------------------------------------------------------- I2C

static i2c_master_dev_handle_t dev_for(uint8_t addr) {
    return addr == 0x23 ? H.bh1750 : addr == 0x44 ? H.sht31 : NULL;
}

static int esp_i2c_write(void *ctx, uint8_t addr, const uint8_t *buf, size_t len) {
    (void)ctx;
    i2c_master_dev_handle_t d = dev_for(addr);
    if (!d) return -1;
    return i2c_master_transmit(d, buf, len, 50) == ESP_OK ? 0 : -1;
}

static int esp_i2c_read(void *ctx, uint8_t addr, uint8_t *buf, size_t len) {
    (void)ctx;
    i2c_master_dev_handle_t d = dev_for(addr);
    if (!d) return -1;
    return i2c_master_receive(d, buf, len, 50) == ESP_OK ? 0 : -1;
}

// --------------------------------------------------------------------- ADC

static int esp_soil_raw(void *ctx) {
    (void)ctx;
    int raw;
    return adc_oneshot_read(H.adc, SOIL_ADC_CH, &raw) == ESP_OK ? raw : -1;
}

static int esp_battery_mv(void *ctx) {
    (void)ctx;
    int raw, mv;
    if (adc_oneshot_read(H.adc, BATT_ADC_CH, &raw) != ESP_OK) return -1;
    if (H.cali_ok && adc_cali_raw_to_voltage(H.cali, raw, &mv) == ESP_OK) return mv * 2;
    return raw * 3300 * 2 / 4095; // uncalibrated fallback
}

static void esp_sensor_power(void *ctx, bool on) {
    (void)ctx;
    gpio_set_level(PIN_SENSOR_PWR, on ? 1 : 0);
}

// ----------------------------------------------------------------- network

static void on_wifi(void *arg, esp_event_base_t base, int32_t id, void *data) {
    if (base == WIFI_EVENT && id == WIFI_EVENT_STA_START) {
        esp_wifi_connect();
    } else if (base == WIFI_EVENT && id == WIFI_EVENT_STA_DISCONNECTED) {
        xEventGroupSetBits(H.events, BIT_WIFI_FAIL);
    } else if (base == IP_EVENT && id == IP_EVENT_STA_GOT_IP) {
        xEventGroupSetBits(H.events, BIT_GOT_IP);
    }
}

static void on_mqtt(void *arg, esp_event_base_t base, int32_t id, void *data) {
    esp_mqtt_event_handle_t ev = data;
    switch ((esp_mqtt_event_id_t)id) {
    case MQTT_EVENT_CONNECTED:
        xEventGroupSetBits(H.events, BIT_MQTT_UP);
        break;
    case MQTT_EVENT_PUBLISHED:
        H.acked_msg_id = ev->msg_id;
        xEventGroupSetBits(H.events, BIT_PUBACK);
        break;
    case MQTT_EVENT_DATA:
        if (ev->data_len > 0 && ev->data_len < (int)sizeof H.ota_msg && ev->current_data_offset == 0 &&
            ev->total_data_len == ev->data_len) {
            memcpy(H.ota_msg, ev->data, ev->data_len);
            H.ota_len = ev->data_len;
            xEventGroupSetBits(H.events, BIT_OTA_MSG);
        }
        break;
    default:
        break;
    }
}

static int remaining_ms(int64_t deadline_us) {
    int64_t left = deadline_us - esp_timer_get_time();
    return left > 0 ? (int)(left / 1000) : 0;
}

static int esp_net_up(void *ctx, uint32_t timeout_ms) {
    (void)ctx;
    int64_t deadline = esp_timer_get_time() + (int64_t)timeout_ms * 1000;
    xEventGroupClearBits(H.events, 0xFF);

    wifi_init_config_t wcfg = WIFI_INIT_CONFIG_DEFAULT();
    if (esp_wifi_init(&wcfg) != ESP_OK) return -1;
    esp_event_handler_register(WIFI_EVENT, ESP_EVENT_ANY_ID, on_wifi, NULL);
    esp_event_handler_register(IP_EVENT, IP_EVENT_STA_GOT_IP, on_wifi, NULL);
    wifi_config_t sta = {0};
    strncpy((char *)sta.sta.ssid, CONFIG_THIRSTY_WIFI_SSID, sizeof sta.sta.ssid);
    strncpy((char *)sta.sta.password, CONFIG_THIRSTY_WIFI_PASSWORD, sizeof sta.sta.password);
    sta.sta.threshold.authmode = WIFI_AUTH_WPA2_PSK;
    esp_wifi_set_mode(WIFI_MODE_STA);
    esp_wifi_set_config(WIFI_IF_STA, &sta);
    esp_wifi_start();

    EventBits_t bits = xEventGroupWaitBits(H.events, BIT_GOT_IP | BIT_WIFI_FAIL, pdFALSE, pdFALSE,
                                           pdMS_TO_TICKS(remaining_ms(deadline)));
    if (!(bits & BIT_GOT_IP)) {
        ESP_LOGW(TAG, "wifi: no IP");
        return -1;
    }

    if (esp_now_s(NULL) == 0) {
        esp_sntp_config_t sc = ESP_NETIF_SNTP_DEFAULT_CONFIG("pool.ntp.org");
        esp_netif_sntp_init(&sc);
        if (esp_netif_sntp_sync_wait(pdMS_TO_TICKS(remaining_ms(deadline))) != ESP_OK) {
            ESP_LOGW(TAG, "sntp: timeout");
            return -1;
        }
    }

    esp_mqtt_client_config_t mc = {
        .broker.address.uri = CONFIG_THIRSTY_BROKER_URI,
        .broker.verification.certificate = ca_crt_start,
        .credentials.client_id = H.device_id,
        .credentials.authentication.certificate = device_crt_start,
        .credentials.authentication.key = device_key_start,
        .session.keepalive = 30,
        .network.disable_auto_reconnect = true,
    };
    H.mqtt = esp_mqtt_client_init(&mc);
    if (!H.mqtt) return -1;
    esp_mqtt_client_register_event(H.mqtt, ESP_EVENT_ANY_ID, on_mqtt, NULL);
    if (esp_mqtt_client_start(H.mqtt) != ESP_OK) return -1;
    bits = xEventGroupWaitBits(H.events, BIT_MQTT_UP, pdFALSE, pdFALSE,
                               pdMS_TO_TICKS(remaining_ms(deadline)));
    return (bits & BIT_MQTT_UP) ? 0 : -1;
}

static int esp_publish(void *ctx, const char *topic, const char *payload, size_t len) {
    (void)ctx;
    xEventGroupClearBits(H.events, BIT_PUBACK);
    int id = esp_mqtt_client_publish(H.mqtt, topic, payload, (int)len, 1, 0);
    if (id < 0) return -1;
    for (;;) {
        EventBits_t b = xEventGroupWaitBits(H.events, BIT_PUBACK, pdTRUE, pdFALSE, pdMS_TO_TICKS(5000));
        if (!(b & BIT_PUBACK)) return -1;
        if (H.acked_msg_id == id) return 0;
    }
}

static void esp_session_hook(void *ctx) {
    (void)ctx;
    char topic[64];
    snprintf(topic, sizeof topic, "thirsty/%s/ota", H.device_id);
    H.ota_len = 0;
    esp_mqtt_client_subscribe(H.mqtt, topic, 1);
    // The offer is a retained message, so the broker sends it right after the
    // subscribe if there is one. Waiting longer only burns battery.
    EventBits_t b = xEventGroupWaitBits(H.events, BIT_OTA_MSG, pdTRUE, pdFALSE, pdMS_TO_TICKS(800));
    if (b & BIT_OTA_MSG) ota_consider(H.ota_msg, H.ota_len, esp_battery_mv(NULL));
}

static void esp_net_down(void *ctx) {
    (void)ctx;
    if (H.mqtt) {
        esp_mqtt_client_stop(H.mqtt);
        esp_mqtt_client_destroy(H.mqtt);
        H.mqtt = NULL;
    }
    esp_wifi_stop();
    esp_wifi_deinit();
}

// -------------------------------------------------------------------- init

void hal_esp32_init(hal_t *hal, const char *device_id) {
    H.device_id = device_id;
    H.events = xEventGroupCreate();

    gpio_hold_dis(PIN_SENSOR_PWR);
    gpio_config_t io = {.pin_bit_mask = 1ULL << PIN_SENSOR_PWR, .mode = GPIO_MODE_OUTPUT};
    gpio_config(&io);
    gpio_set_level(PIN_SENSOR_PWR, 0);

    i2c_master_bus_config_t bc = {
        .i2c_port = I2C_NUM_0,
        .sda_io_num = PIN_SDA,
        .scl_io_num = PIN_SCL,
        .clk_source = I2C_CLK_SRC_DEFAULT,
        .glitch_ignore_cnt = 7,
        .flags.enable_internal_pullup = true, // the breakout boards also carry 10k pull-ups
    };
    ESP_ERROR_CHECK(i2c_new_master_bus(&bc, &H.bus));
    i2c_device_config_t dc = {.dev_addr_length = I2C_ADDR_BIT_LEN_7, .scl_speed_hz = 100000};
    dc.device_address = 0x23;
    ESP_ERROR_CHECK(i2c_master_bus_add_device(H.bus, &dc, &H.bh1750));
    dc.device_address = 0x44;
    ESP_ERROR_CHECK(i2c_master_bus_add_device(H.bus, &dc, &H.sht31));

    adc_oneshot_unit_init_cfg_t uc = {.unit_id = ADC_UNIT_1};
    ESP_ERROR_CHECK(adc_oneshot_new_unit(&uc, &H.adc));
    adc_oneshot_chan_cfg_t cc = {.atten = ADC_ATTEN_DB_12, .bitwidth = ADC_BITWIDTH_12};
    ESP_ERROR_CHECK(adc_oneshot_config_channel(H.adc, SOIL_ADC_CH, &cc));
    ESP_ERROR_CHECK(adc_oneshot_config_channel(H.adc, BATT_ADC_CH, &cc));
    adc_cali_line_fitting_config_t lc = {
        .unit_id = ADC_UNIT_1, .atten = ADC_ATTEN_DB_12, .bitwidth = ADC_BITWIDTH_12};
    H.cali_ok = adc_cali_create_scheme_line_fitting(&lc, &H.cali) == ESP_OK;

    ESP_ERROR_CHECK(esp_netif_init());
    ESP_ERROR_CHECK(esp_event_loop_create_default());
    H.netif = esp_netif_create_default_wifi_sta();

    memset(hal, 0, sizeof *hal);
    hal->now = esp_now_s;
    hal->delay_ms = esp_delay_ms;
    hal->i2c_write = esp_i2c_write;
    hal->i2c_read = esp_i2c_read;
    hal->soil_adc_raw = esp_soil_raw;
    hal->battery_mv = esp_battery_mv;
    hal->sensor_power = esp_sensor_power;
    hal->net_up = esp_net_up;
    hal->publish = esp_publish;
    hal->session_hook = esp_session_hook;
    hal->net_down = esp_net_down;
}

void hal_esp32_prepare_sleep(void) {
    // Hold the probe's power pin low through deep sleep, otherwise it floats
    // and the probe can leak current from it.
    gpio_set_level(PIN_SENSOR_PWR, 0);
    gpio_hold_en(PIN_SENSOR_PWR);
    gpio_deep_sleep_hold_en();
}
