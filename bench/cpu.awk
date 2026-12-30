# CPU por Delivery sent (docs/specs/benchmark.md, S5, S6 e S7), em ms, do worker (replicas somadas) e do Postgres:
#   awk -F, [-v from=<ts> -v to=<ts>] [-v secs=<s>] -v sent=<n> -f bench/cpu.awk run-<n>/stats.csv
# A CPU media das amostras de [from, to) x secs / as Deliveries sent na janela. Sem from e to, todas as amostras;
# sem secs, uma amostra vale 10 s. Sem amostra ou sem sent: "- -". O teste: bash bench/cpu_test.sh

NR > 1 && (from == "" || ($1 >= from && $1 < to)) {
  if (!($1 in seen)) { seen[$1]; n++ }
  if ($2 ~ /-worker-/) w += $3 + 0
  else if ($2 ~ /-postgres-/) p += $3 + 0
}

END {
  if (!n || !(sent + 0 > 0)) { print "- -"; exit }
  # ponytail: sem secs, uma amostra vale 10 s, o intervalo do run.sh; uma amostra que atrasa (docker stats lento
  # sob carga) fica contada como 10 s. Usar o intervalo real entre os timestamps se o desvio pesar.
  if (secs == "") secs = n * 10
  ms_per_pct = secs * 1000 / sent / n / 100 # % somado das amostras -> ms de CPU por Delivery
  printf "%.2f %.2f\n", w * ms_per_pct, p * ms_per_pct
}
