#!/usr/bin/env bash
# Simulated end-to-end run: real broker, database, backend and push server in
# Docker, and the real firmware logic (host build) for four simulated plants
# over four days of virtual time. Runs in CI; heavy for a small laptop.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p out
[ -f certs/ca.crt ] || scripts/gen-certs.sh certs
docker compose -f deploy/docker-compose.yml up -d --build --wait
make -C firmware/host fleet
firmware/host/build/fleet run --host localhost --port 8883 --certs certs --days "${DAYS:-4}" \
  --report out/fleet.json > out/fleet.log
tail -n 5 out/fleet.log
(cd backend && go run ./cmd/e2echeck -report ../out/fleet.json -certs ../certs) | tee out/e2e.txt
