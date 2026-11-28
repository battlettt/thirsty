# Building the hardware

Nothing in this repository needs the hardware to run: the firmware's logic runs on a laptop against simulated sensors. This page is for when you want a real one on a real plant.

## Wiring

![Wiring diagram](wiring.svg)

| From | To | Why |
|---|---|---|
| Board 3V3 | BH1750 VIN, SHT31 VIN | The I2C sensors draw under 1 µA asleep, so they stay powered. |
| Board GPIO21 | BH1750 SDA, SHT31 SDA | Shared I2C bus at 100 kHz. |
| Board GPIO22 | BH1750 SCL, SHT31 SCL | |
| Board GPIO26 | SEN0193 VCC | The probe draws ~5 mA. The firmware turns it on for 100 ms per reading and holds the pin low through deep sleep (`gpio_hold_en`). |
| Board GPIO36 (A0) | SEN0193 AOUT | Must be an ADC1 pin: ADC2 cannot be read while Wi-Fi is running. |
| Board GND | every GND | |
| LiPo | board BAT connector (JST PH2.0) | Check the polarity before plugging in: JST battery leads are not standardised between vendors. |

The board reads its own battery voltage through a 1:2 divider on GPIO34. Confirm that against the schematic of the board revision you have.

## Bill of materials

Single-unit prices from each maker's own store or a large distributor, checked 2026-11-27.

| Part | Exact item | Price | Where |
|---|---|---|---|
| Microcontroller | DFRobot FireBeetle 2 ESP32-E (DFR0654): ESP32, LiPo charger, 13 µA deep sleep | US$8.90 | [DFRobot](https://www.dfrobot.com/product-2195.html) |
| Soil moisture | DFRobot Gravity capacitive soil moisture sensor (SEN0193), corrosion resistant | £4.41 (about US$5.60) | [DigiKey](https://www.digikey.co.uk/en/products/detail/dfrobot/SEN0193/6588605) |
| Light | Adafruit BH1750 breakout, STEMMA QT (4681) | US$4.50 | [Adafruit](https://www.adafruit.com/product/4681) |
| Temperature and humidity | Adafruit SHT31-D breakout (2857) | US$13.95 | [Adafruit](https://www.adafruit.com/product/2857) |
| Battery | Adafruit 3.7 V 2000 mAh lithium ion polymer (2011) | US$12.50 | [Adafruit](https://www.adafruit.com/product/2011) |
| **Total** | | **about US$45** | plus jumper wires and a small enclosure |

Cheaper is possible: a generic BH1750 module and an AHT20 instead of the SHT31 bring the sensors under US$5 together, but the AHT20 speaks a different protocol and would need its own driver behind the same HAL.

The temperature probe is the SHT31 in the air near the plant, not in the soil. Air temperature and light are what drive drying; they also let the backend tell "drying fast because it is hot and sunny" from "drying fast because something is wrong".

## Calibrating the soil probe

Every capacitive probe reads a little differently. Before the first deployment:

1. Hold the probe in dry air and note the raw reading (around 3000 on a 12-bit ADC at 11 dB attenuation). That is `THIRSTY_SOIL_AIR_RAW`.
2. Stand it in a glass of water up to the line (around 1250). That is `THIRSTY_SOIL_WATER_RAW`.
3. Set both with `idf.py menuconfig` under "thirsty".

Moisture is then reported on that scale: 0% is dry air, 100% is water. Most potting mixes sit around 70 to 85% just after watering, and most houseplants want water around 30%. The backend's dry line is configurable per installation.

## Flashing and certificates

```bash
scripts/gen-certs.sh certs fern-01      # a CA, a broker certificate and a certificate for this device
make firmware                           # builds in Espressif's container, embeds the certificates
idf.py -p /dev/ttyUSB0 flash monitor    # from firmware/, with ESP-IDF installed
```

The device certificate's CN is the device id, and the broker turns it into the MQTT username, so the ACL lets `fern-01` write only `thirsty/fern-01/up`.

**Known limit.** For simplicity the certificate and key are compiled into the firmware image. A production fleet would provision each device's key into an encrypted NVS partition at the factory and enable flash encryption and secure boot, so that a stolen device does not give up its key and cannot be reflashed with someone else's firmware.
