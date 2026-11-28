#!/usr/bin/env bash
# Makes a private certificate authority for one household's plant monitors:
# a broker certificate and one client certificate per device, plus one for
# the backend. ECDSA P-256 throughout: an ESP32 verifies it in a fraction of
# the time RSA-2048 takes, and that time is spent with the radio on.
#
#   scripts/gen-certs.sh [outdir] [device ...]
# Nothing here is committed. Re-run to rotate everything.
set -euo pipefail
out=${1:-certs}
shift || true
devices=("$@")
[ ${#devices[@]} -gt 0 ] || devices=(fern-01 basil-02 monstera-03 pothos-04)
# The CA key signs every certificate, so it stays out of the directory that
# gets mounted into the broker and backend containers.
cadir="$out.ca"
mkdir -p "$out" "$cadir"
chmod 700 "$cadir"
cadir=$(cd "$cadir" && pwd)
cd "$out"

key() { openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out "$1" 2>/dev/null; }

if [ ! -f "$cadir/ca.key" ]; then
  key "$cadir/ca.key"
  openssl req -x509 -new -key "$cadir/ca.key" -sha256 -days 3650 -subj "/CN=thirsty home CA" -out ca.crt
fi

sign() { # name days extfile
  openssl req -new -key "$1.key" -subj "/CN=$1" -out "$1.csr"
  openssl x509 -req -in "$1.csr" -CA ca.crt -CAkey "$cadir/ca.key" -CAserial "$cadir/ca.srl" -CAcreateserial -sha256 \
    -days "$2" -extfile "$3" -out "$1.crt" 2>/dev/null
  rm -f "$1.csr"
}

key mosquitto.key
printf 'subjectAltName=DNS:mosquitto,DNS:localhost,DNS:thirsty.local,IP:127.0.0.1\nextendedKeyUsage=serverAuth\n' > server.ext
sign mosquitto 825 server.ext

printf 'extendedKeyUsage=clientAuth\n' > client.ext
for name in ingest "${devices[@]}"; do
  key "$name.key"
  sign "$name" 825 client.ext
done
rm -f server.ext client.ext
chmod 644 ./*.key # the broker runs as its own user inside the container; dev setup
echo "certificates in $(pwd): ca, mosquitto, ingest, ${devices[*]}"
