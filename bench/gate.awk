# Veredito do gate (docs/specs/benchmark.md, Criterio do gate), por rodada e na mediana das validas.
# Com menos de 3 validas, a linha gate: sai inconclusiva: o gate vale na mediana de 3.
#   awk -v rate=<RATE> -f bench/gate.awk rows
# rows: n valid sent sent_per_s ready_max dropped p99_ms api_p99_ms accepted, com - no valor ausente.
# O teste: bash bench/gate_test.sh

function verdict(c, x) { # criterio c (coluna do rows) sobre o valor x; ausente reprova
  if (x == "-") return "fail"
  x += 0
  if (c == 4) return x >= 0.99 * rate ? "pass" : "fail" # vazao: >= 99% de RATE
  if (c == 5) return x <= rate ? "pass" : "fail"        # fila: messages_ready <= 1 s de chegada
  if (c == 6) return x == 0 ? "pass" : "fail"           # modelo aberto: nenhuma iteracao perdida
  if (c == 7) return x < 1000 ? "pass" : "fail"         # ponta a ponta: p99 < 1 s
  return x < 100 ? "pass" : "fail"                      # API: p99 do 202 < 100 ms
}

function median(c,   n, i, j, t, a) { # das rodadas validas; uma valida sem o valor da -
  for (i = 1; i <= rows; i++) if (valid[i]) { if (v[i, c] == "-") return "-"; a[++n] = v[i, c] + 0 }
  if (!n) return "-"
  for (i = 2; i <= n; i++) for (j = i; j > 1 && a[j - 1] > a[j]; j--) { t = a[j]; a[j] = a[j - 1]; a[j - 1] = t }
  return n % 2 ? a[(n + 1) / 2] : (a[n / 2] + a[n / 2 + 1]) / 2
}

function line(f,   c, s) { # f[1..8] -> a linha da tabela, com os cinco vereditos
  s = sprintf("%-7s %-6s %-9s %-11s %-10s %-8s %-7s %-11s", f[1], f[2], f[3], f[4], f[5], f[6], f[7], f[8])
  for (c = 4; c <= 8; c++) s = s sprintf(" %-11s", verdict(c, f[c]))
  sub(/ +$/, "", s)
  return s
}

BEGIN {
  CONVFMT = "%.12g" # a mediana de dois sent grandes sem notacao exponencial
  split("throughput queue open_model e2e api", name)
  printf "%-7s %-6s %-9s %-11s %-10s %-8s %-7s %-11s %-11s %-11s %-11s %-11s %s\n", "run", "valid", "sent", "sent_per_s",
    "ready_max", "dropped", "p99_ms", "api_p99_ms", "throughput", "queue", "open_model", "e2e", "api"
}

{
  rows++; valid[rows] = $2 == "yes"; nvalid += valid[rows]
  for (c = 1; c <= 8; c++) { v[rows, c] = $c; f[c] = $c }
  print line(f)
}

END {
  f[1] = "median"; f[2] = ""
  for (c = 3; c <= 8; c++) f[c] = median(c)
  print line(f)
  for (c = 4; c <= 8; c++) if (verdict(c, f[c]) == "fail") bad = bad (bad ? " " : "") name[c - 3]
  if (nvalid < 3) printf "gate: inconclusivo (%d rodada(s) valida(s); o gate vale na mediana de 3)\n", nvalid
  else print bad ? "gate: reprovado (" bad ")" : "gate: aprovado"
}
