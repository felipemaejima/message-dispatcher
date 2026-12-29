#!/usr/bin/env bash
# Confere a extracao do plano da contagem do S9 (bench/plan.awk) sobre um log do Postgres escrito a mao: bash bench/plan_test.sh
set -euo pipefail
export LC_ALL=C
cd "$(dirname "$0")"
T=$'\t'

# Quem le o S9 ve o ultimo plano que o auto_explain registrou para a contagem de GET /v1/publications/{id},
# sem os planos das outras queries nem as linhas de log que nao sao plano.
log="2026-12-29 12:00:00.000 UTC [70] LOG:  duration: 0.050 ms  plan:
${T}Query Text: SELECT occurred_at, type FROM publications WHERE project = \$1 AND id = \$2
${T}Append  (actual time=0.01..0.02 rows=1 loops=1)
2026-12-29 12:00:00.100 UTC [70] LOG:  duration: 900.000 ms  plan:
${T}Query Text: SELECT status, coalesce(reason, ''), count(*) FROM deliveries
${T}${T}WHERE project = \$1 AND publication_id = \$2 AND occurred_at = \$3 GROUP BY 1, 2 ORDER BY 1, 2
${T}GroupAggregate  (actual time=1.0..900.0 rows=7 loops=1)
${T}  ->  Seq Scan on deliveries_p20261229  (actual time=0.1..800.0 rows=2000000 loops=1)
2026-12-29 12:00:01.000 UTC [70] LOG:  duration: 450.000 ms  plan:
${T}Query Text: SELECT status, coalesce(reason, ''), count(*) FROM deliveries
${T}${T}WHERE project = \$1 AND publication_id = \$2 AND occurred_at = \$3 GROUP BY 1, 2 ORDER BY 1, 2
${T}GroupAggregate  (actual time=1.0..450.0 rows=7 loops=1)
${T}  ->  Index Scan using deliveries_p20261229_project_publication_id_idx on deliveries_p20261229  (actual rows=2000000 loops=1)
2026-12-29 12:00:01.500 UTC [80] LOG:  checkpoint starting: time
2026-12-29 12:00:02.000 UTC [70] LOG:  duration: 0.040 ms  plan:
${T}Query Text: SELECT 1"
want="2026-12-29 12:00:01.000 UTC [70] LOG:  duration: 450.000 ms  plan:
${T}Query Text: SELECT status, coalesce(reason, ''), count(*) FROM deliveries
${T}${T}WHERE project = \$1 AND publication_id = \$2 AND occurred_at = \$3 GROUP BY 1, 2 ORDER BY 1, 2
${T}GroupAggregate  (actual time=1.0..450.0 rows=7 loops=1)
${T}  ->  Index Scan using deliveries_p20261229_project_publication_id_idx on deliveries_p20261229  (actual rows=2000000 loops=1)"
got=$(printf '%s\n' "$log" | awk -f plan.awk)
[ "$got" = "$want" ] || { echo "FALHOU o ultimo plano da contagem"; diff <(echo "$want") <(echo "$got") || true; exit 1; }

# Sem auto_explain da contagem no log, nada sai (o summary diz que nao ha plano).
got=$(printf '%s\n' "2026-12-29 12:00:00.000 UTC [80] LOG:  checkpoint starting: time" | awk -f plan.awk)
[ -z "$got" ] || { echo "FALHOU sem plano: $got"; exit 1; }
echo ok
