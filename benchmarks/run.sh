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
docker compose build camel generator driver nodered aas-env
trap 'docker compose down -v' EXIT
trap 'exit 1' INT TERM
{
    docker info --format '{{.Architecture}} {{.NCPU}} {{.MemTotal}} {{.ServerVersion}}'
    docker compose version
    docker compose config --images
    camel_image=$(docker image inspect dlbench-camel:67d26f8 --format '{{.Id}}')
    echo "Camel $camel_image"
    docker run --rm --entrypoint java "$camel_image" -version 2>&1
} > "$out/host.txt"
python3 run.py "$out" "$mode"
python3 report.py "$out" > "$out/summary.md"
cat "$out/summary.md"
