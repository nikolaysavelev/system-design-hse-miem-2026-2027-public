#!/usr/bin/env bash
# Один прогон на свежем стенде. Сохранённые в отчёте файлы не перезаписываются.
set -euo pipefail
cd "$(dirname "$0")/../../soldout"
export COMPOSE_PROJECT_NAME=${COMPOSE_PROJECT_NAME:-hw1_v3}
export COMPOSE_OVERLAYS="-f compose/lesson-02.yml -f compose/lesson-04.yml -f compose/lite.yml"
export SEED_SEATS_PER_EVENT=4000 OTEL_NOISY_SAMPLER_ARG=1 MAILGW_FAIL_RATE=0
export STEP="v3-$(date +%Y%m%d-%H%M%S)"
out="k6/results/$STEP"
mkdir -p "$out"

db() {
    docker compose -f docker-compose.yml $COMPOSE_OVERLAYS exec -T postgres \
        psql -X -U soldout -d soldout -v ON_ERROR_STOP=1 "$@"
}

check_state() {
    local prefix=$1
    for _ in {1..100}; do
        curl -fsS localhost:8080/metrics | grep -E '^eventbus_(queue_depth|dropped_total)' > "$out/${prefix}bus.txt"
        if awk '/^eventbus_queue_depth/{s+=$NF; n++} END{exit !(n && s==0)}' "$out/${prefix}bus.txt" &&
            [ "$(db -Atc 'SELECT count(*) FROM outbox')" = 0 ]; then
            make invariants | tee "$out/${prefix}invariants.txt"
            return
        fi
        sleep 2
    done
    echo "За 200 с проекция или доставка уведомлений не догнала продажи" >&2
    return 1
}

make up-lite
if [ "$(db -Atc 'SELECT count(*) FROM holds')" != 0 ]; then
    echo "В БД уже есть брони. Нужен свежий проект Compose." >&2
    exit 2
fi
sleep 5
make pg-reset
( sleep 4; make pprof-top ) &
prof=$!
k6 run --quiet --summary-export="$out/k6.json" k6/v3.js
wait "$prof"
cp "k6/results/pprof-top-$STEP.txt" "$out/pprof.txt"
make pg-top | tee "$out/pg-top.txt"
db > "$out/queries.txt" <<'SQL'
SELECT calls, rows, round(total_exec_time::numeric,2) AS ms,
       left(regexp_replace(query, '\s+', ' ', 'g'),105) AS query
FROM pg_stat_statements
WHERE query ~ '^/\* (booking\.(group_|lock_seat|insert_group|find_group)|catalog.seats_by_sector)'
ORDER BY total_exec_time DESC;
SQL
db > "$out/explain.txt" <<'SQL'
EXPLAIN (ANALYZE, BUFFERS) SELECT s.id,s.sector_id,sec.venue_id,s.row_no,s.seat_no
FROM seats s JOIN sectors sec ON sec.id=s.sector_id
WHERE s.sector_id='30000000-0000-4000-8000-0000000007d1' ORDER BY s.id;
EXPLAIN (ANALYZE, BUFFERS) SELECT seat_id FROM holds
WHERE event_id='10000000-0000-4000-8000-000000000002' AND status IN ('active','confirmed');
SQL
sleep 6
LIMIT=1000 make traces-slow Q='{ name = "POST /v1/holds/group" }' > "$out/traces.txt"
id=$(awk 'length($1)==32 && $3=="мс" { print $1; exit }' "$out/traces.txt")
if [ -z "$id" ]; then echo "Tempo не вернул трассировки V3" >&2; exit 1; fi
make trace-json TRACE="$id"
cp "k6/results/trace-$id.json" "$out/trace.json"
check_state ""

# В lite нет Prometheus. Встроенный storm запускаем без remote-write.
export STORM_DURATION=30s
run="docker compose -f docker-compose.yml $COMPOSE_OVERLAYS --profile load run --rm --no-deps -e STORM_RATE=200 -e STORM_VUS=100 k6 run --quiet"
make storm K6_RUN="$run"
cp "k6/results/storm-$STEP.json" "$out/storm.json"
sleep 3
check_state "storm-"
echo "Результаты в soldout/$out. Стенд $COMPOSE_PROJECT_NAME оставлен для проверки."
