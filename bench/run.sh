#!/usr/bin/env bash
# Benchmark (docs/specs/benchmark.md): RUNS rodadas do zero no projeto Compose dispatcher-bench,
# com os brutos em bench/results/. Chamado pelo make bench, que exporta as senhas e a CREDENTIALS_KEY.
set -euo pipefail
export LC_ALL=C # awk, sort e docker stats sem o locale de quem roda
cd "$(dirname "$0")/.."

scenarios="  s1  Direct message, drenagem (PRELOAD 300000 x WORKERS)
  s2  Direct message, chegada pela API: o gate (RATE 1000, WARMUP 120 s, PLATEAU 600 s)
  s5  Direct message, 1 Recipient x 3 Channels, drenagem (PRELOAD 100000 x WORKERS)
  s6  o S2 com error_rate 0.1: o custo do retry (RATE 1000, WARMUP 480 s, PLATEAU 600 s)
  s7  chegada acima do rate limit: 100 Recipients por Publication, rate_limit 100, depois a drenagem (RATE 200, PLATEAU 600 s)
  s8  Postgres sob carga longa: o S2 com Idempotency-Key (RATE obrigatorio, 90% da taxa do gate; PLATEAU 3900 s)
  s9  GET /v1/publications/{id} de uma Publication com 2M Deliveries
  INDEXES=pk em qualquer cenario: sem os tres indices secundarios de deliveries (o custo dos indices, no S1)"
case "${S:-}" in
  s1|s2|s5|s6|s7|s8|s9) ;;
  *) echo "uso: make bench S=<cenario> [WORKERS= WORKER_CPUS= WORKER_MEMORY= RUNS= RATE= PRELOAD= PAYLOAD= WARMUP= PLATEAU= INDEXES=]" >&2
     echo "cenarios:" >&2; echo "$scenarios" >&2; exit 2 ;;
esac

if [ "$S" = s8 ]; then
  [ -n "${RATE:-}" ] || { echo "o S8 pede RATE: 90% da taxa que o gate sustenta" >&2; exit 2; }
  PLATEAU=${PLATEAU:-3900}
fi
INDEXES=${INDEXES:-all}
case "$INDEXES" in all|pk) ;; *) echo "INDEXES $INDEXES: use all ou pk" >&2; exit 2 ;; esac
export WORKERS=${WORKERS:-1} WORKER_CPUS=${WORKER_CPUS:-2} WORKER_MEMORY=${WORKER_MEMORY:-1g}
case $S in
  s2) RATE=${RATE:-1000} ;;
  s6) RATE=${RATE:-1000} WARMUP=${WARMUP:-480} ;;
  s7) RATE=${RATE:-200} ;;
esac
case $S in s2|s6|s7|s8) # inteiro sem zero a esquerda: o $((RATE * 86400)) do S8 leria 08 como octal
  [[ $RATE =~ ^[1-9][0-9]*$ ]] || { echo "RATE $RATE: use um inteiro positivo" >&2; exit 2; } ;;
esac
export RUNS=${RUNS:-3} RATE=${RATE:-} PAYLOAD=${PAYLOAD:-1k} WARMUP=${WARMUP:-120} PLATEAU=${PLATEAU:-600}
case $S in s1|s5) drain=yes ;; *) drain= ;; esac # drenagem: pre-carga com o worker em 0
case $S in s5) deliveries_per_pub=3 base=100000 ;; *) deliveries_per_pub=1 base=300000 ;; esac # e o PRELOAD padrao
if [ "$S $PAYLOAD" = "s5 1m" ]; then echo "S5 com PAYLOAD=1m: 3 x 1 MiB passa do teto da Publication" >&2; exit 2; fi
if [ "$PAYLOAD" = 1m ]; then preload=2000; else preload=$base; fi # o 1m cabe no disco
export PRELOAD=${PRELOAD:-$((preload * WORKERS))}
# MESSAGES_QUEUE como o compose.yml a resolve: ambiente, senao .env, senao o padrao.
queue=${MESSAGES_QUEUE:-$(sed -n 's/^MESSAGES_QUEUE=//p' .env 2>/dev/null | tail -n1 | tr -d '\r' || true)} # sem .env, vazia
export QUEUE=${queue:-messages}

# Os arquivos do broker como os do make up, que exporta o BROKER; o overlay de bench por ultimo.
# A pre-carga, as amostras e o overlay falam com o RabbitMQ: o S1 no Redis e o ticket 8 da spec benchmark.
broker=${BROKER:-rabbitmq}
[ "$broker" = rabbitmq ] || { echo "BROKER=$broker: o bench roda so no RabbitMQ; o S1 no Redis chega com o ticket 8 da spec benchmark" >&2; exit 2; }
broker_dev=(); [ -f "compose.$broker.dev.yml" ] && broker_dev=(-f "compose.$broker.dev.yml")
compose=(docker compose -p dispatcher-bench -f compose.yml -f "compose.$broker.yml" -f compose.dev.yml ${broker_dev[@]+"${broker_dev[@]}"} -f bench/compose.bench.yml)
spid=
trap '[ -z "$spid" ] || kill "$spid" 2>/dev/null; "${compose[@]}" --profile bench down -v --remove-orphans >/dev/null 2>&1' EXIT

dir=bench/results/$(date -u +%Y%m%dT%H%M%SZ)-$S
mkdir -p "$dir" # antes do primeiro run: senao o Docker cria bench/results como root

psql1() { "${compose[@]}" exec -T postgres psql -X -q -tA -U app -d app -c "$1"; } # um valor

boot_log_time() { # a hora da primeira linha partitions maintained no log dos workers (o boot do primeiro)
  "${compose[@]}" logs --no-color --no-log-prefix worker | sed -n 's/^{"time":"\([^"]*\)".*"msg":"partitions maintained".*/\1/p' | sort | head -n1
}

# wait_until <segundos> <mensagem> <comando...>: repete o comando a cada 10 s ate dar certo; no teto, aborta
# (o trap derruba o projeto).
wait_until() {
  local limit=$((SECONDS + $1)) msg=$2; shift 2
  until "$@"; do
    ((SECONDS < limit)) || { echo "$msg" >&2; exit 1; }
    sleep 10
  done
}
# ponytail: teto fixo de 2 h, o da pre-carga; o maior cenario conhecido drena em ~45 min (S2 a 0,1 CPU).
wait_limit=7200

queue_empty() { [ "$(depth)" = 0 ]; }

tick_delete_done() { # a linha partitions maintained com chaves apagadas, ou a falha do job
  grep -qE '"idempotency_keys_deleted":[1-9]|"msg":"partition job (failed|gave up)"' \
    < <("${compose[@]}" logs --no-color --no-log-prefix worker)
}

depth() { # mensagens da fila e da sua .bulk somadas, prontas e nao confirmadas; vazio sem a fila
  "${compose[@]}" exec -T rabbitmq rabbitmqctl -q list_queues --no-table-headers name messages |
    awk -v q="$QUEUE" '$1 == q || $1 == q ".bulk" {n += $2; f = 1} END {if (f) print n}'
}

# shellcheck disable=SC2046 # os ids se separam por palavra
sample() { # uma linha por container em stats.csv e por fila em queue.csv
  local t; t=$(date -u +%FT%TZ)
  docker stats --no-stream --format '{{.Name}},{{.CPUPerc}},{{.MemUsage}},{{.NetIO}},{{.BlockIO}}' \
    $(docker ps -q --filter label=com.docker.compose.project=dispatcher-bench) | sed "s|^|$t,|" >>"$out/stats.csv"
  "${compose[@]}" exec -T rabbitmq rabbitmqctl -q list_queues --no-table-headers name messages messages_ready messages_unacknowledged |
    tr '\t' ',' | sed "s|^|$t,|" >>"$out/queue.csv"
}

# shellcheck disable=SC2046
workers() { # nome, limites e saude de cada worker
  docker inspect -f '{{.Name}} {{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.State.OOMKilled}} {{.RestartCount}}' $("${compose[@]}" ps -q worker)
}

check_limits() { # logo depois de subir os workers: aborta se os limites nao sao os pedidos
  workers >"$out/limits.txt"
  awk -v w="$WORKERS" -v c="$want_cpu" -v m="$want_mem" '$2 != c || $3 != m {bad = 1} END {exit bad || NR != w}' "$out/limits.txt" || {
    echo "limites do worker divergem de $WORKERS x (NanoCpus $want_cpu, Memory $want_mem):" >&2; cat "$out/limits.txt" >&2; exit 1; }
}

# Os limites pedidos, nas unidades do docker inspect: NanoCpus e bytes (sufixo b, k, m ou g do Compose).
want_cpu=$(awk -v c="$WORKER_CPUS" 'BEGIN {printf "%.0f", c * 1e9}')
want_mem=$(awk -v m="$WORKER_MEMORY" 'BEGIN {m = tolower(m); sub(/b$/, "", m); u = substr(m, length(m))
  f = u == "k" ? 1024 : u == "m" ? 1048576 : u == "g" ? 1073741824 : 1; printf "%.0f", (m + 0) * f}')

for n in $(seq 1 "$RUNS"); do
  out=$dir/run-$n; mkdir -p "$out"
  echo time,container,cpu,mem,net,block >"$out/stats.csv"
  echo time,queue,messages,messages_ready,messages_unacknowledged >"$out/queue.csv"
  export OUT=/results/${out#bench/results/}
  echo "== $S rodada $n/$RUNS: PRELOAD=$PRELOAD RATE=$RATE PAYLOAD=$PAYLOAD WORKERS=$WORKERS WORKER_CPUS=$WORKER_CPUS WORKER_MEMORY=$WORKER_MEMORY"
  {
    echo "commit=$(git rev-parse HEAD) dirty=$([ -n "$(git status --porcelain)" ] && echo yes || echo no)"
    echo "S=$S WORKERS=$WORKERS WORKER_CPUS=$WORKER_CPUS WORKER_MEMORY=$WORKER_MEMORY RUNS=$RUNS RATE=$RATE PRELOAD=$PRELOAD PAYLOAD=$PAYLOAD QUEUE=$QUEUE WARMUP=$WARMUP PLATEAU=$PLATEAU"
    echo "INDEXES=$INDEXES"
    echo "prefetch=$(sed -n 's/^const prefetch = //p' internal/providers/brokers/rabbitmq/broker.go)" \
      "channelSlots=$(sed -n 's/^const channelSlots = //p' internal/application/channel_cache.go)"
    docker info --format 'docker: NCPU={{.NCPU}} MemTotal={{.MemTotal}} OS={{.OperatingSystem}} Kernel={{.KernelVersion}}'
    echo "cpu: $(lscpu 2>/dev/null | sed -n 's/^Model name: *//p')"
  } >"$out/params.txt"

  "${compose[@]}" --profile bench down -v --remove-orphans
  # Drenagem: o worker sobe depois da pre-carga. Chegada: ja com as replicas.
  "${compose[@]}" up -d --build --wait --scale worker="$([ -n "$drain" ] && echo 0 || echo "$WORKERS")"
  if [ -z "$drain" ]; then check_limits; fi
  "${compose[@]}" exec -T postgres psql -X -q -U app -d app -c 'CREATE EXTENSION IF NOT EXISTS pg_stat_statements'
  if [ "$INDEXES" = pk ]; then # o custo dos indices: no pai, as particoes nascem sem eles
    "${compose[@]}" exec -T postgres psql -X -q -U app -d app -c 'DROP INDEX deliveries_publication, deliveries_recipient, deliveries_period'
  fi
  export INSTANCE_KEY; INSTANCE_KEY=$("${compose[@]}" run --rm -T migrate instance-key create 2>/dev/null)

  (while :; do next=$((SECONDS + 10)); sample || true; sleep $((next > SECONDS ? next - SECONDS : 0)); done) &
  spid=$!

  # Os valores vao pelo ambiente do container, fora da linha de comando.
  k6=("${compose[@]}" --profile bench run --rm -T -u "$(id -u):$(id -g)" -e INSTANCE_KEY -e PAYLOAD -e OUT -e S)
  if [ -n "$drain" ]; then
    "${k6[@]}" -e RABBITMQ_PASSWORD -e PRELOAD -e QUEUE k6 run -q --include-system-env-vars /bench/k6/preload.js

    # A contagem do rabbitmqctl atrasa uns segundos.
    for _ in $(seq 150); do [ "$(depth)" = "$PRELOAD" ] && break; sleep 2; done
    got=$(depth); [ "$got" = "$PRELOAD" ] || { echo "a fila tem $got mensagens, esperava $PRELOAD" >&2; exit 1; }

    "${compose[@]}" up -d --no-build --no-deps --no-recreate --wait --scale worker="$WORKERS" worker
    check_limits
  elif [ "$S" = s8 ]; then
    # O job horario conta do boot do worker: o tick e a linha partitions maintained do boot + 1 h.
    for _ in $(seq 30); do boot=$(boot_log_time); [ -n "$boot" ] && break; sleep 1; done
    [ -n "$boot" ] || { echo "sem a linha partitions maintained do boot no log do worker" >&2; exit 1; }
    export TICK_AT=$(($(date -d "$boot" +%s%3N) + 3600000))
    t=$SECONDS
    "${compose[@]}" exec -T postgres psql -X -q -U app -d app -v rate="$RATE" <bench/sql/s8-seed.sql
    echo "seed_s=$((SECONDS - t)) seed_rows=$((RATE * 86400)) seed_bytes=$(psql1 "SELECT pg_total_relation_size('idempotency_keys')")" | tee "$out/seed.txt"
    psql1 'SELECT pg_stat_statements_reset()' >/dev/null
    lsn0=$(psql1 'SELECT pg_current_wal_lsn()')
    (($(date +%s%3N) + (WARMUP + 10) * 1000 < TICK_AT)) || {
      echo "a semente levou demais: o tick ($(date -d @$((TICK_AT / 1000)) -u +%TZ)) cairia antes do patamar" >&2; exit 1; }
    "${k6[@]}" -e RATE -e WARMUP -e PLATEAU -e TICK_AT k6 run -q --include-system-env-vars /bench/k6/s8.js || [ $? = 99 ]
  elif [ "$S" = s9 ]; then
    export PUBLICATION; PUBLICATION=$(cat /proc/sys/kernel/random/uuid)
    t=$SECONDS
    "${compose[@]}" exec -T postgres psql -X -q -U app -d app -v publication="$PUBLICATION" <bench/sql/s9-seed.sql
    echo "seed_s=$((SECONDS - t))" | tee "$out/seed.txt"
    "${compose[@]}" exec -T postgres psql -X -q -U app -d app -c 'ALTER SYSTEM SET auto_explain.log_min_duration = 0' \
      -c 'ALTER SYSTEM SET auto_explain.log_analyze = on' -c 'SELECT pg_reload_conf()' >/dev/null
    "${k6[@]}" -e PUBLICATION k6 run -q --include-system-env-vars /bench/k6/s9.js
  elif [ "$S" = s7 ]; then
    "${k6[@]}" -e RATE -e PLATEAU k6 run -q --include-system-env-vars /bench/k6/s7.js
  else
    # Threshold violado sai com 99 e nao interrompe a rodada; outro codigo aborta.
    "${k6[@]}" -e RATE -e WARMUP -e PLATEAU k6 run -q --include-system-env-vars /bench/k6/s2.js || [ $? = 99 ]
  fi

  if [ "$S" = s6 ]; then
    sleep 30 # medidas so do patamar: a cauda do retry (+20, +30 min) nao entra; 30 s para o historico alcancar
  else
    # Fila vazia: a latencia das Attempts do patamar so fecha quando todas concluem.
    wait_until "$wait_limit" "a fila nao esvaziou em $((wait_limit / 60)) min: rodada $n abortada" queue_empty
  fi
  kill "$spid"; wait "$spid" 2>/dev/null || true; spid=
  sample
  if [ "$S" = s8 ]; then
    # O tick ja passou: o relatorio espera o fim do DELETE, a linha partitions maintained com chaves apagadas.
    if (($(date +%s%3N) >= TICK_AT)); then
      wait_until "$wait_limit" "o DELETE do tick nao terminou em $((wait_limit / 60)) min: rodada $n abortada" tick_delete_done
    fi
    "${compose[@]}" logs --no-color --no-log-prefix worker >"$out/worker.log"
  fi
  if [ "$S" = s9 ]; then "${compose[@]}" logs --no-color --no-log-prefix postgres >"$out/postgres.log"; fi

  echo "-- fim" >>"$out/limits.txt"; workers >>"$out/limits.txt"
  valid=yes; awk '/^-- fim/ {f = 1; next} f && ($4 != "false" || $5 != 0) {bad = 1} END {exit bad}' "$out/limits.txt" || valid=no
  plateau=()
  case $S in
    s2|s6|s8) plateau=(-v warmup="$WARMUP" -v duration="$PLATEAU") ;;
    s7) plateau=(-v per_minute=1) ;;
  esac
  "${compose[@]}" exec -T postgres psql -X -U app -d app -v project=bench ${plateau[@]+"${plateau[@]}"} <bench/sql/report.sql >"$out/report.txt"
  if [ "$S" = s8 ]; then
    "${compose[@]}" exec -T postgres psql -X -U app -d app -v project=bench -v lsn0="$lsn0" <bench/sql/s8-report.sql >>"$out/report.txt"
  fi
  report() { sed -n "s/^$1=//p" "$out/report.txt"; }
  report_or_dash() { local x; x=$(report "$1"); echo "${x:--}"; } # ausente: -
  k6_or_dash() { local x; x=$(sed -n "s/^$1=//p" "$out/k6.txt" 2>/dev/null); echo "${x:--}"; }
  cpu() { awk -F, "$@" -f bench/cpu.awk "$out/stats.csv"; } # worker_ms postgres_ms
  if [ -n "$drain" ]; then
    echo "$n $valid $(report_or_dash sent) $(report_or_dash drain_s) $(report_or_dash sent_per_s)" >>"$dir/rows"
  elif [ "$S" = s6 ]; then
    echo "$n $valid $(report_or_dash arrival_per_s) $(report_or_dash attempts_per_s)" \
      "$(cpu -v from="$(report plateau_from)" -v to="$(report plateau_to)" -v secs=1 -v sent="$(report arrival_per_s)")" >>"$dir/rows"
  elif [ "$S" = s7 ]; then
    # Por minuto UTC: Deliveries sent/s (report.sql) e a maior messages da fila (queue.csv).
    awk -v q="$QUEUE" 'FNR == NR {if (sub(/^minute=/, "")) s[$1] = $2; next}
      $2 == q {m = substr($1, 1, 16); if (!(m in d) || $3 + 0 > d[m]) d[m] = $3 + 0; if (!(m in s)) s[m] = 0}
      END {for (m in s) printf "%s %.1f %s\n", m, s[m] / 60, m in d ? d[m] : "-"}' "$out/report.txt" FS=, "$out/queue.csv" |
      sort >"$out/minutes.txt"
    messages_max=$(awk -F, -v q="$QUEUE" '$2 == q && (m == "" || $3 + 0 > m) {m = $3 + 0} END {print m == "" ? "-" : m}' "$out/queue.csv")
    echo "$n $valid $(report_or_dash sent) $(report_or_dash drain_s) $(report_or_dash sent_per_s) $messages_max $(cpu -v sent="$(report sent)") $(k6_or_dash accepted)" >>"$dir/rows"
  elif [ "$S" = s8 ]; then
    echo "$n $valid $(report_or_dash sent) $(report_or_dash arrival_per_s) $(k6_or_dash api_p99_ms) $(k6_or_dash tick_p99_ms) $(k6_or_dash rest_p99_ms) $(report_or_dash delete_ms) $(report_or_dash deleted)" \
      "$(report_or_dash wal_per_dlv) $(report_or_dash d_idx_mb) $(report_or_dash a_idx_mb) $(report_or_dash d_dead) $(report_or_dash a_dead) $(report_or_dash d_hot_pct) $(report_or_dash a_hot_pct)" >>"$dir/rows"
  elif [ "$S" = s9 ]; then
    echo "$n $valid $(k6_or_dash ok) $(k6_or_dash p50_ms) $(k6_or_dash p99_ms)" >>"$dir/rows"
  else
    # O maior messages_ready da fila nas amostras do patamar do report.sql; sem amostra, -.
    ready=$(awk -F, -v q="$QUEUE" -v f="$(report plateau_from)" -v t="$(report plateau_to)" \
      'f != "" && $2 == q && $1 >= f && $1 < t && (m == "" || $4 + 0 > m) {m = $4 + 0} END {print m == "" ? "-" : m}' "$out/queue.csv")
    echo "$n $valid $(report_or_dash sent) $(report_or_dash arrival_per_s) $ready $(k6_or_dash dropped) $(report_or_dash latency_p99_ms) $(k6_or_dash api_p99_ms) $(k6_or_dash accepted)" >>"$dir/rows"
  fi
done

median() { sort -n | awk '{a[NR] = $1} END {if (!NR) print "-"; else print NR % 2 ? a[(NR + 1) / 2] : (a[NR / 2] + a[NR / 2 + 1]) / 2}'; }
table() { # o cabecalho nos args, as linhas de rows e a mediana das validas por coluna (sem os -)
  { echo "$*"; cat "$dir/rows"; printf 'median -'
    for c in $(seq 3 $#); do printf ' %s' "$(awk -v c="$c" '$2 == "yes" && $c != "-" {print $c}' "$dir/rows" | median)"; done; echo
  } | awk '{for (i = 1; i <= NF; i++) printf(i < NF ? "%-12s " : "%s\n", $i)}'
}
if [ "$S" = s8 ]; then
  {
    cat "$dir/run-1/params.txt"; echo
    table run valid sent sent_per_s api_p99_ms tick_p99_ms rest_p99_ms delete_ms deleted wal_per_dlv d_idx_mb a_idx_mb \
      d_dead a_dead d_hot_pct a_hot_pct
    [ "$WARMUP $PLATEAU" = "120 3900" ] ||
      echo "aviso: WARMUP=$WARMUP PLATEAU=$PLATEAU encurtam o S8; o tick so cai sob carga com 120 e 3900"
    awk '$6 == "-" {printf "aviso: o tick nao caiu no patamar da rodada %s\n", $1}
      $8 != "-" && $8 > 60000 {printf "aviso: o DELETE da rodada %s levou %s ms, mais que o minuto do tick\n", $1, $8}' "$dir/rows"
    for f in "$dir"/run-*/k6.txt; do # o DELETE pode passar do minuto do tick
      echo "p99 da API (ms) em cada minuto desde o tick, ${f#"$dir"/}: $(sed -n 's/^tick_min_p99_ms=//p' "$f")"
    done
  } | tee "$dir/summary.txt"
  rm "$dir/rows"; exit
fi
if [ "$S" = s9 ]; then
  {
    cat "$dir/run-1/params.txt"; echo
    table run valid ok p50_ms p99_ms
    awk '$3 != 20 {printf "aviso: a rodada %s conferiu %s de 20 GET\n", $1, $3}' "$dir/rows"
    echo; echo "plano da contagem (rodada 1, o ultimo do auto_explain):"
    plan=$(awk -f bench/plan.awk "$dir/run-1/postgres.log"); echo "${plan:-sem plano no log}"
  } | tee "$dir/summary.txt"
  rm "$dir/rows"; exit
fi
if [ "$S" = s6 ]; then
  {
    cat "$dir/run-1/params.txt"; echo
    table run valid sent_per_s attempts_per_s worker_ms postgres_ms
    [ "$WARMUP $PLATEAU" = "480 600" ] || echo "aviso: WARMUP=$WARMUP PLATEAU=$PLATEAU encurtam o S6 (480 e 600)"
  } | tee "$dir/summary.txt"
  rm "$dir/rows"; exit
fi
if [ "$S" = s7 ]; then
  {
    cat "$dir/run-1/params.txt"; echo
    table run valid sent drain_s sent_per_s messages_max worker_ms postgres_ms accepted
    for f in "$dir"/run-*/minutes.txt; do
      echo; echo "${f#"$dir"/}: minute sent_per_s messages_max"; cat "$f"; done
    [ "$PLATEAU" = 600 ] || echo "aviso: PLATEAU=$PLATEAU encurta o S7 (600)"
    awk '$3 != $9 * 100 {printf "aviso: a rodada %s tem %s Deliveries sent de %s Publications aceitas (202) x 100\n", $1, $3, $9}' "$dir/rows"
  } | tee "$dir/summary.txt"
  rm "$dir/rows"; exit
fi
if [ "$S" = s2 ]; then
  {
    cat "$dir/run-1/params.txt"; echo
    awk -v rate="$RATE" -f bench/gate.awk "$dir/rows"
    [ "$WARMUP $PLATEAU" = "120 600" ] ||
      echo "aviso: WARMUP=$WARMUP PLATEAU=$PLATEAU encurtam o S2; o gate so vale com 120 e 600"
    awk '$3 != $9 {printf "aviso: a rodada %s tem %s Deliveries sent de %s Publications aceitas (202)\n", $1, $3, $9}' "$dir/rows"
  } | tee "$dir/summary.txt"
  rm "$dir/rows"; exit
fi
{
  cat "$dir/run-1/params.txt"; echo
  table run valid sent drain_s sent_per_s
  awk '$4 != "-" && $4 < 120 {printf "aviso: a rodada %s drenou em %s s, menos de 2 min: aumente o PRELOAD\n", $1, $4}' "$dir/rows"
  # S1 e S5: deliveries_per_pub por Publication; o que falta caiu na dead-letter (queue.csv) ou em rejected_publications.
  awk -v p=$((PRELOAD * deliveries_per_pub)) '$3 != p {printf "aviso: a rodada %s tem %s Deliveries sent de %s esperadas\n", $1, $3, p}' "$dir/rows"
} | tee "$dir/summary.txt"
rm "$dir/rows"
