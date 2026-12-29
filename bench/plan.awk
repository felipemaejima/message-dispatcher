# O ultimo plano da contagem de GET /v1/publications/{id} que o auto_explain deixou no log do Postgres
# (docs/specs/benchmark.md, S9). Um plano e a linha "duration: ... plan:" e as continuacoes, que comecam com tab.
function flush() { if (plan ~ /count\(\*\) FROM deliveries/) last = plan; plan = "" }
/ duration: .* plan:$/ { flush(); plan = $0; next }
plan != "" && /^\t/ { plan = plan "\n" $0; next }
{ flush() }
END { flush(); if (last != "") print last }
