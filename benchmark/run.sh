#!/bin/sh
# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

set -eu
cd "$(dirname "$0")"
mode=${1:-full}
case "$mode" in
    quick|full) ;;
    *) echo "Usage: $0 [quick|full]" >&2; exit 2 ;;
esac
out=$(mktemp -d "${TMPDIR:-/tmp}/datalink-XXXXXXXX")
echo "Results in $out"
export CAMEL="$out/camel"
export COMPOSE_PROJECT_NAME="dlbench-$(basename "$out" | tr '[:upper:]' '[:lower:]')"
git init -q "$CAMEL"
git -C "$CAMEL" fetch --quiet --depth=1 https://github.com/AAU-AASPIRE/aas-camel-dmp.git 67d26f89aecb49f4680a5a35fadd1af8502724a7
git -C "$CAMEL" checkout --quiet --detach FETCH_HEAD
docker compose build camel generator driver
trap 'docker compose down -v' EXIT
trap 'exit 1' INT TERM
docker compose up -d aas-env registry
docker compose run --rm -T driver setup
docker compose run --rm -T generator > "$out/flow.json"
docker info --format '{{.Architecture}} {{.NCPU}} {{.MemTotal}} {{.ServerVersion}}' > "$out/host.txt"
docker compose config --images >> "$out/host.txt"
camel_image=$(docker image inspect dlbench-camel:67d26f8 --format '{{.Id}}')
echo "Camel $camel_image" >> "$out/host.txt"
docker run --rm --entrypoint java "$camel_image" -version >> "$out/host.txt" 2>&1
echo 'system,trial,bytes,phase,seq,elapsed_ns,late_ns,events,latency_ns' > "$out/samples.csv"
for trial in 1 2 3; do
    case "$trial" in
        1) systems="patch datalink camel nodered" ;;
        2) systems="camel nodered datalink patch" ;;
        3) systems="nodered patch datalink camel" ;;
    esac
    for system in $systems; do
        echo "Trial $trial, $system"
        if [ "$system" != patch ]; then
            docker compose up -d "$system"
        fi
        docker compose run --rm -T driver "$system" "$trial" "$mode" < "$out/flow.json" >> "$out/samples.csv"
        if [ "$system" != patch ]; then
            docker compose rm -sfv "$system"
        fi
    done
    if [ "$mode" = quick ]; then break; fi
done
if [ "$mode" = quick ]; then
    python3 report.py "$out/samples.csv" --quick
else
    python3 report.py "$out/samples.csv"
fi
