-- S8 (docs/specs/benchmark.md, S8 e S9): 24 h de chaves vencidas em idempotency_keys, RATE x 86.400 linhas
-- de 48 h a 24 h atras, para o primeiro tick do job apagar sob carga. Depois do boot do worker, antes do k6:
--   psql -X -U app -d app -v rate=<RATE> < bench/sql/s8-seed.sql
-- Project proprio (a FK para projects; o bench so nasce no setup() do k6), chaves de 36 caracteres em ordem
-- e lotes de 1M linhas, um commit cada: a FK enfileira um evento por linha ate o fim da instrucao.
\set ON_ERROR_STOP on
INSERT INTO projects (slug) VALUES ('bench-seed');
SELECT :rate::bigint * 86400 AS total, now() - interval '48 hours 1 minute' AS t0 \gset
SELECT format($$INSERT INTO idempotency_keys (project, key, fingerprint, publication_id, occurred_at, created_at)
  SELECT 'bench-seed', lpad(i::text, 36, '0'), sha256('bench-seed'), '00000000-0000-4000-8000-000000000000',
         t, t
  FROM generate_series(%s, %s) i, LATERAL (SELECT %L::timestamptz + i * interval '1 second' / %s AS t) c$$,
  b, least(b + 999999, :total), :'t0', :rate)
FROM generate_series(1, :total, 1000000) b
\gexec
-- Chaves de 24 h reais ja passaram pelo autovacuum; a escrita da semente nao vaza para a medida.
VACUUM ANALYZE idempotency_keys;
CHECKPOINT;
