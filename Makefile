# thirsty: see README.md
.PHONY: test test-firmware test-backend eval certs up down sim e2e firmware

test: test-firmware test-backend

test-firmware:
	$(MAKE) -C firmware/host test

test-backend:
	cd backend && go vet ./... && go test -race ./...

# Alert-prediction eval: simulate 60 plants for 45 days, replay the alert
# engine, write docs/eval.md.
eval:
	$(MAKE) -C firmware/host fleet
	mkdir -p out
	firmware/host/build/fleet trace --plants 60 --days 45 > out/traces.csv
	cd backend && go run ./cmd/eval -trace ../out/traces.csv -out ../docs/eval.md -check

certs:
	scripts/gen-certs.sh certs

up: certs
	docker compose -f deploy/docker-compose.yml up -d --build --wait

down:
	docker compose -f deploy/docker-compose.yml down

# Live demo: one simulated hour per minute against the running stack.
sim:
	$(MAKE) -C firmware/host fleet
	firmware/host/build/fleet run --certs certs --days 2 --accel 60

e2e:
	scripts/e2e.sh

# ESP32 build in Espressif's container (no local toolchain needed).
firmware:
	scripts/gen-certs.sh certs fern-01
	mkdir -p firmware/main/certs
	cp certs/ca.crt firmware/main/certs/ca.crt
	cp certs/fern-01.crt firmware/main/certs/device.crt
	cp certs/fern-01.key firmware/main/certs/device.key
	docker run --rm -v $(PWD)/firmware:/project -w /project espressif/idf:v5.3.1 idf.py build
