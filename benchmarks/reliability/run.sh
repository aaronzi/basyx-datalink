#!/bin/sh
# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT
set -eu
cd "$(dirname "$0")/../.."
case "${1:-}" in smoke|hour|mosquitto|repository) ;; *) echo "Use smoke, hour, mosquitto or repository" >&2; exit 2;; esac
case "${2:-latest}" in latest|queued) ;; *) exit 2;; esac
case "${3:-10000}" in 50|10000) ;; *) exit 2;; esac
out=$(mktemp -d "${TMPDIR:-/tmp}/dl-reliability-XXXXXXXX")
echo "Results in $out"
export CAMEL="$out/camel"
export COMPOSE_PROJECT_NAME="dlrel-$(basename "$out" | tr '[:upper:]' '[:lower:]')"
export WRITE_LIMIT="${3:-10000}"
export COMPOSE_FILE=compose.yaml:reliability.yaml
fixture=fc1cc5c1995cc4488932c9e7f5ba5df31c7bd2da
evaluation=67d26f89aecb49f4680a5a35fadd1af8502724a7

checkout() {
    git init -q "$1"
    git -C "$1" fetch -q --depth=1 "$2" "$3"
    git -C "$1" checkout -q --detach FETCH_HEAD
}
checkout "$out/fixture" https://github.com/eclipse-basyx/basyx-datalink.git "$fixture"
checkout "$CAMEL" https://github.com/AAU-AASPIRE/aas-camel-dmp.git "$evaluation"
cp benchmarks/reliability/*.py "$out/fixture/benchmarks/"
{
    git rev-parse HEAD
    git status --short
    echo "$fixture $evaluation $1 ${2:-latest} $WRITE_LIMIT"
    docker info --format '{{.Architecture}} {{.NCPU}} {{.MemTotal}} {{.ServerVersion}}'
    docker compose version
} >"$out/versions.txt"
docker build -t "$COMPOSE_PROJECT_NAME:mapper" .
cd "$out/fixture/benchmarks"
cat >reliability.yaml <<'YAML'
services:
  datalink:
    image: ${COMPOSE_PROJECT_NAME}:mapper
    environment:
      DATALINK_METRICS_LISTEN: ":9090"
  driver:
    image: ${COMPOSE_PROJECT_NAME}:driver
YAML
trap 'docker compose down -v' EXIT
trap 'exit 1' INT TERM
docker compose build driver aas-env
docker compose run --rm -T --no-deps --entrypoint python driver /bench/driver_checks.py
docker compose config --images >>"$out/versions.txt"
docker image inspect "$COMPOSE_PROJECT_NAME:mapper" --format '{{.Id}}' >>"$out/versions.txt"
python3 control.py "$out" "$1" "${2:-latest}"
