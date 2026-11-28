# Portable code: no ESP-IDF headers allowed here, so it also builds on a
# laptop (firmware/host/Makefile) for unit tests and the fleet simulator.
idf_component_register(
    SRCS "src/app.c" "src/ring.c" "src/sensors.c" "src/ota_policy.c"
    INCLUDE_DIRS "include")
