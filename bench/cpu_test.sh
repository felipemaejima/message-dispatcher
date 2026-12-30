#!/usr/bin/env bash
# Confere a CPU por Delivery sent (bench/cpu.awk) sobre um stats.csv escrito a mao: bash bench/cpu_test.sh
set -euo pipefail
export LC_ALL=C
cd "$(dirname "$0")"
fail=0

stats='time,container,cpu,mem,net,block
2026-12-29T10:00:00Z,dispatcher-bench-worker-1,50.00%,15MiB / 1GiB,1kB / 2kB,0B / 0B
2026-12-29T10:00:00Z,dispatcher-bench-worker-2,30.00%,15MiB / 1GiB,1kB / 2kB,0B / 0B
2026-12-29T10:00:00Z,dispatcher-bench-postgres-1,20.00%,100MiB / 6.9GiB,1kB / 2kB,0B / 0B
2026-12-29T10:00:00Z,dispatcher-bench-rabbitmq-1,99.00%,257MiB / 6.9GiB,1kB / 2kB,0B / 0B
2026-12-29T10:00:10Z,dispatcher-bench-worker-1,70.00%,15MiB / 1GiB,1kB / 2kB,0B / 0B
2026-12-29T10:00:10Z,dispatcher-bench-worker-2,50.00%,15MiB / 1GiB,1kB / 2kB,0B / 0B
2026-12-29T10:00:10Z,dispatcher-bench-postgres-1,40.00%,100MiB / 6.9GiB,1kB / 2kB,0B / 0B
2026-12-29T10:00:20Z,dispatcher-bench-worker-1,900.00%,15MiB / 1GiB,1kB / 2kB,0B / 0B
2026-12-29T10:00:20Z,dispatcher-bench-postgres-1,60.00%,100MiB / 6.9GiB,1kB / 2kB,0B / 0B'

# expect <nome> <saida esperada> <-v ...>: roda o cpu.awk sobre o stats.csv acima.
expect() {
  local name=$1 want=$2; shift 2
  got=$(printf '%s\n' "$stats" | awk -F, "$@" -f cpu.awk)
  if [ "$got" != "$want" ]; then echo "FALHOU $name: esperava '$want', veio '$got'"; fail=1; fi
}

# Quem compara o custo do retry com o S2 le, no patamar, a CPU das duas replicas somadas e a do Postgres:
# 1 CPU de worker e 0,3 de Postgres em media, a 100 Deliveries sent/s, dao 10 ms e 3 ms por Delivery.
expect "no patamar, as replicas somam e o resto fica fora" "10.00 3.00" \
  -v from=2026-12-29T10:00:00Z -v to=2026-12-29T10:00:20Z -v secs=1 -v sent=100

# No S7, a rodada inteira: 3 amostras valem 30 s; o worker teve em media 3,67 CPU e o Postgres 0,4,
# por 1.000 Deliveries sent.
expect "sem janela, todas as amostras, cada uma valendo 10 s" "110.00 12.00" -v sent=1000

# Sem amostra na janela, ou sem Delivery sent, nao ha numero: - como nos outros valores ausentes.
expect "janela sem amostra" "- -" -v from=2026-12-29T11:00:00Z -v to=2026-12-29T11:10:00Z -v secs=1 -v sent=100
expect "sem Delivery sent" "- -" -v sent=0
expect "sent ausente" "- -" -v sent=-

[ "$fail" = 0 ] && echo "cpu_test: ok"
exit "$fail"
