#!/bin/sh
# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT
set -eu
cd "$(dirname "$0")/../.."
case "${1:-}" in
    hot)
        case "${2:-}" in latest|queued|serial|camel|camel4096|nodered) ;; *) exit 2;; esac
        [ "${3:-10000}" = 10000 ] || exit 2
        ;;
    soak)
        case "${2:-}" in steady|faults) ;; *) exit 2;; esac
        case "${3:-}" in ''|*[!0-9]*) echo "Give the seconds" >&2; exit 2;; esac
        ;;
    smoke|hour|mosquitto|repository)
        case "${2:-latest}" in latest|queued) ;; *) exit 2;; esac
        ;;
    *) echo "Use smoke, hour, soak, mosquitto, repository or hot" >&2; exit 2;;
esac
limit="${3:-10000}"
[ "$1" != soak ] || limit=10000
case "$limit" in 50|10000) ;; *) exit 2;; esac
out=$(mktemp -d "${TMPDIR:-/tmp}/dl-reliability-XXXXXXXX")
echo "Results in $out"
export CAMEL="$out/camel"
export COMPOSE_PROJECT_NAME="dlrel-$(basename "$out" | tr '[:upper:]' '[:lower:]')"
export WRITE_LIMIT="$limit"
# With faults, read the mappings again more often, so that a night covers
# more re-reads than a day with the default.
[ "${2:-}" != faults ] || export RESYNC=3m
export COMPOSE_FILE=compose.yaml:reliability.yaml
fixture=fc1cc5c1995cc4488932c9e7f5ba5df31c7bd2da
if [ "$1" = hot ]; then
    fixture=0c7509e9b6c396a5b7ff89d65ab33e7f60bfe1fd
fi
evaluation=67d26f89aecb49f4680a5a35fadd1af8502724a7

checkout() {
    git init -q "$1"
    git -C "$1" fetch -q --depth=1 "$2" "$3"
    git -C "$1" checkout -q --detach FETCH_HEAD
}
checkout "$out/fixture" https://github.com/eclipse-basyx/basyx-datalink.git "$fixture"
checkout "$CAMEL" https://github.com/AAU-AASPIRE/aas-camel-dmp.git "$evaluation"
if [ "$1" = hot ]; then
    git -C "$out/fixture" apply --unidiff-zero "$PWD/benchmarks/reliability/observer.patch"
fi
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
      DATALINK_EVENTS_RESYNC: ${RESYNC:-10m}
  driver:
    image: ${COMPOSE_PROJECT_NAME}:driver
YAML
if [ "${2:-}" = camel4096 ]; then
    cat >>reliability.yaml <<'YAML'
  camel:
    environment:
      JAVA_OPTS: "-Xmx1g -Ddmp.pendingEvaluations=4096"
YAML
fi
trap 'docker compose down -v --remove-orphans' EXIT
trap 'exit 1' INT TERM
docker compose build driver aas-env
case "${2:-}" in
    camel|camel4096) docker compose build camel ;;
    nodered) docker compose build nodered ;;
esac
docker compose run --rm -T --no-deps --entrypoint python driver /bench/driver_checks.py
docker compose config --images >>"$out/versions.txt"
docker image inspect "$COMPOSE_PROJECT_NAME:mapper" --format '{{.Id}}' >>"$out/versions.txt"
if [ "$1" = soak ]; then
    python3 soak_control.py "$out" "$2" "$3"
else
    python3 control.py "$out" "$1" "${2:-latest}"
fi
