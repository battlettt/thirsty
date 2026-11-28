// Over-the-air updates, done so a bad update cannot brick a plant monitor
// stuck in a pot across the house:
//  1. The offer is a retained MQTT message on thirsty/<id>/ota, which only the
//     backend's certificate may write (see deploy/mosquitto/acl).
//  2. The image is streamed over HTTPS into the spare app slot while its
//     SHA-256 is computed; a mismatch with the offer aborts before the slot is
//     ever marked bootable.
//  3. No update below OTA_MIN_BATTERY_MV, and never a downgrade.
//  4. The new image boots in PENDING_VERIFY. It must connect and get a PUBACK
//     on its first wake (app_main forces an upload); if it cannot, it marks
//     itself invalid and the bootloader returns to the old image. If it
//     crashes or browns out before deciding, the bootloader does the same on
//     the next boot.
#include <stdio.h>
#include <string.h>
#include <strings.h>

#include "esp_app_desc.h"
#include "esp_crt_bundle.h"
#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_ota_ops.h"
#include "esp_system.h"
#include "hal_esp32.h"
#include "mbedtls/sha256.h"
#include "thirsty/ota_policy.h"

static const char *TAG = "ota";

static int download_and_flash(const ota_offer_t *offer) {
    esp_http_client_config_t hc = {
        .url = offer->url,
        .crt_bundle_attach = esp_crt_bundle_attach,
        .timeout_ms = 10000,
    };
    esp_http_client_handle_t http = esp_http_client_init(&hc);
    if (!http) return -1;
    int rc = -1;
    esp_ota_handle_t ota = 0;
    bool ota_open = false;
    mbedtls_sha256_context sha;
    mbedtls_sha256_init(&sha);
    mbedtls_sha256_starts(&sha, 0);

    const esp_partition_t *slot = esp_ota_get_next_update_partition(NULL);
    if (!slot || esp_http_client_open(http, 0) != ESP_OK) goto out;
    if (esp_http_client_fetch_headers(http) < 0 || esp_http_client_get_status_code(http) != 200) goto out;
    if (esp_ota_begin(slot, OTA_WITH_SEQUENTIAL_WRITES, &ota) != ESP_OK) goto out;
    ota_open = true;

    static char buf[2048];
    for (;;) {
        int n = esp_http_client_read(http, buf, sizeof buf);
        if (n < 0) goto out;
        if (n == 0) {
            if (!esp_http_client_is_complete_data_received(http)) goto out;
            break;
        }
        mbedtls_sha256_update(&sha, (const unsigned char *)buf, n);
        if (esp_ota_write(ota, buf, n) != ESP_OK) goto out;
    }

    unsigned char digest[32];
    char hex[65];
    mbedtls_sha256_finish(&sha, digest);
    for (int i = 0; i < 32; i++) snprintf(hex + 2 * i, 3, "%02x", digest[i]);
    if (strcasecmp(hex, offer->sha256) != 0) {
        ESP_LOGE(TAG, "sha256 mismatch, discarding image");
        goto out;
    }
    ota_open = false;
    if (esp_ota_end(ota) != ESP_OK) goto out; // also checks the image header and its own hash
    if (esp_ota_set_boot_partition(slot) != ESP_OK) goto out;
    rc = 0;

out:
    if (ota_open) esp_ota_abort(ota);
    mbedtls_sha256_free(&sha);
    esp_http_client_cleanup(http);
    return rc;
}

void ota_consider(const char *msg, int len, int battery_mv) {
    ota_offer_t offer;
    if (ota_parse_offer(msg, len, &offer) != 0) {
        ESP_LOGW(TAG, "ignoring malformed offer");
        return;
    }
    const char *running = esp_app_get_description()->version;
    ota_decision_t d = ota_decide(running, &offer, battery_mv);
    if (d != OTA_APPLY) {
        ESP_LOGI(TAG, "offer %s skipped (%d)", offer.version, d);
        return;
    }
    ESP_LOGW(TAG, "updating %s -> %s", running, offer.version);
    if (download_and_flash(&offer) == 0) {
        esp_restart(); // RTC_NOINIT memory, and so the outage buffer, survives this
    }
    ESP_LOGE(TAG, "update failed, staying on %s", running);
}

bool ota_pending_verify(void) {
    esp_ota_img_states_t state;
    const esp_partition_t *running = esp_ota_get_running_partition();
    return esp_ota_get_state_partition(running, &state) == ESP_OK &&
           state == ESP_OTA_IMG_PENDING_VERIFY;
}

void ota_confirm(bool healthy) {
    if (healthy) {
        esp_ota_mark_app_valid_cancel_rollback();
    } else {
        ESP_LOGE(TAG, "new image could not publish, rolling back");
        esp_ota_mark_app_invalid_rollback_and_reboot();
    }
}
