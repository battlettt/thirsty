# Host build of the firmware: unit tests, and the fleet simulator.
#   make test     unit tests (no dependencies beyond a C compiler)
#   make fleet    simulator; links libmosquitto if pkg-config finds it
CC ?= cc
CFLAGS ?= -std=c11 -O2 -g -Wall -Wextra -Werror -Wno-unused-parameter -D_DEFAULT_SOURCE
CFLAGS += -I../components/core/include
CORE := $(wildcard ../components/core/src/*.c)
SIM := plant.c simdev.c

MOSQ_CFLAGS := $(shell pkg-config --cflags libmosquitto 2>/dev/null)
MOSQ_LIBS := $(shell pkg-config --libs libmosquitto 2>/dev/null)
ifneq ($(MOSQ_LIBS),)
NET_FLAGS := -DWITH_MOSQUITTO $(MOSQ_CFLAGS)
endif

SAN := -fsanitize=address,undefined -fno-omit-frame-pointer

all: test fleet

build:
	mkdir -p build

build/test_core: test/test_core.c $(CORE) $(SIM) | build
	$(CC) $(CFLAGS) $(SAN) -o $@ $^ -lm

test: build/test_core
	./build/test_core

build/fleet: fleet.c $(CORE) $(SIM) | build
	$(CC) $(CFLAGS) $(NET_FLAGS) -o $@ $^ $(MOSQ_LIBS) -lm

fleet: build/fleet

clean:
	rm -rf build

.PHONY: all test fleet clean
