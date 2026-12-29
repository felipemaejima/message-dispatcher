-- S9 (docs/specs/benchmark.md, S8 e S9): uma Publication do Project bench com 2M Deliveries, status e reason
-- distribuidos. Depois do boot do worker (as particoes), antes do k6; o run.sh sorteia o id:
--   psql -X -U app -d app -v publication=<uuid> < bench/sql/s9-seed.sql
-- O historico nao tem FK para projects: a Publication pode nascer antes do Project.
\set ON_ERROR_STOP on
SELECT now() AS t \gset
BEGIN;
INSERT INTO publications (project, id, occurred_at, type, recipient_count, received_at)
VALUES ('bench', :'publication', :'t', 'direct_message', 2000000, :'t');
-- Por i % 200: 90% sent, 3% attempts_exhausted, 2% provider_rejected, 2% missing_address,
-- 1% channel_not_configured, 1,5% retrying, 0,5% sending.
INSERT INTO deliveries (id, occurred_at, project, publication_id, channel, address, status, reason, attempt_count,
                        created_at, updated_at)
SELECT gen_random_uuid(), :'t', 'bench', :'publication', 'fake', 'bench@example.com', s.status, s.reason, 1, :'t', :'t'
FROM generate_series(0, 1999999) i, LATERAL (SELECT CASE
    WHEN i % 200 < 180 THEN 'sent'    WHEN i % 200 < 190 THEN 'failed'
    WHEN i % 200 < 196 THEN 'skipped' WHEN i % 200 < 199 THEN 'retrying' ELSE 'sending' END AS status,
  CASE WHEN i % 200 < 180 THEN NULL   WHEN i % 200 < 186 THEN 'attempts_exhausted'
    WHEN i % 200 < 190 THEN 'provider_rejected' WHEN i % 200 < 194 THEN 'missing_address'
    WHEN i % 200 < 196 THEN 'channel_not_configured' END AS reason) s;
COMMIT;
-- O que o autovacuum faria na particao do dia: o plano nao depende da hora dele, e o primeiro GET nao paga hint bits.
SELECT format('VACUUM ANALYZE %I', 'deliveries_p' || to_char(:'t'::timestamptz AT TIME ZONE 'UTC', 'YYYYMMDD')) \gexec
