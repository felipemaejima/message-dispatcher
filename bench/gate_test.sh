#!/usr/bin/env bash
# Confere o veredito do gate (bench/gate.awk) sobre linhas de rodada escritas a mao: bash bench/gate_test.sh
set -euo pipefail
export LC_ALL=C
cd "$(dirname "$0")"
fail=0

# expect <nome> <rows> <saida esperada>: compara so as colunas de veredito e a linha gate:, sem os espacos.
expect() {
  got=$(printf '%s\n' "$2" | awk -v rate=1000 -f gate.awk | awk '$1 == "gate:" {print; next}
    $1 ~ /^([0-9]+|median)$/ {print $1, $(NF - 4), $(NF - 3), $(NF - 2), $(NF - 1), $NF}')
  if [ "$got" != "$3" ]; then echo "FALHOU $1"; diff <(echo "$3") <(echo "$got") || true; fail=1; fi
}

# Quem decide se o pipeline aguenta le, por rodada e na mediana das validas, o veredito de cada criterio.
expect "tres rodadas validas no limite aprovam; a invalida fica fora da mediana" \
'1 yes 600000 995.0 120 0 400 8.5 600000
2 yes 590000 950.2 5000 0 300 12 590000
3 no 1 - - - - - 1
4 yes 600000 990 1000 0 999 99.9 600000' \
'1 pass pass pass pass pass
2 fail fail pass pass pass
3 fail fail fail fail fail
4 pass pass pass pass pass
median pass pass pass pass pass
gate: aprovado'

# Uma replica sem CPU (WORKER_CPUS=0.5) nao acompanha a chegada: a fila cresce e a vazao cai.
expect "a replica que nao acompanha reprova pela vazao e pela fila" \
'1 yes 300000 420.3 250000 0 900 9 600000
2 yes 310000 430.1 240000 0 950 10 600000
3 yes 305000 425.7 245000 0 920 9 600000' \
'1 fail fail pass pass pass
2 fail fail pass pass pass
3 fail fail pass pass pass
median fail fail pass pass pass
gate: reprovado (throughput queue)'

# Cada criterio reprova logo depois do limite, e um valor ausente nunca aprova.
expect "um passo alem do limite e o dado ausente reprovam" \
'1 yes 600000 989.9 1001 1 1000 100 600000
2 yes 600000 995 10 0 - - 600000
3 yes 600000 995 10 1 400 9 600000' \
'1 fail fail fail fail fail
2 pass pass pass fail fail
3 pass pass fail pass pass
median pass pass fail fail fail
gate: reprovado (open_model e2e api)'

expect "uma rodada valida sem o dado tira o criterio da mediana" \
'1 yes 600000 995 10 0 400 9 600000
2 yes 600000 995 10 0 - 9 600000
3 yes 600000 995 10 0 450 9 600000' \
'1 pass pass pass pass pass
2 pass pass pass fail pass
3 pass pass pass pass pass
median pass pass pass fail pass
gate: reprovado (e2e)'

expect "sem rodada valida, a mediana reprova tudo e o gate fica inconclusivo" \
'1 no 0 - - - - - 0' \
'1 fail fail fail fail fail
median fail fail fail fail fail
gate: inconclusivo (0 rodada(s) valida(s); o gate vale na mediana de 3)'

# Quem roda menos de 3 rodadas validas (um smoke, ou rodadas perdidas) nao le aprovado: o gate vale na mediana de 3.
expect "duas rodadas validas que passam em tudo nao aprovam" \
'1 yes 600000 995 10 0 400 9 600000
2 no 1 - - - - - 1
3 yes 600000 996 12 0 420 9.5 600000' \
'1 pass pass pass pass pass
2 fail fail fail fail fail
3 pass pass pass pass pass
median pass pass pass pass pass
gate: inconclusivo (2 rodada(s) valida(s); o gate vale na mediana de 3)'

[ "$fail" = 0 ] && echo ok
exit "$fail"
