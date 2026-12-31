-- Medidas do S8 no fim da rodada (docs/specs/benchmark.md, S8 e S9), somadas ao report.txt. Pelo stdin:
--   psql -X -U app -d app -v project=bench -v lsn0=<pg_current_wal_lsn depois da semente> < bench/sql/s8-report.sql
-- O pg_stat_statements foi zerado depois da semente: o DELETE das chaves vencidas que ele mostra e o do tick,
-- uma chamada por lote; delete_ms e deleted somam os lotes.
\set ON_ERROR_STOP on
\set QUIET on
\pset footer off

-- pg_stat_user_tables por tabela, somadas as particoes.
CREATE TEMP VIEW tables AS
SELECT coalesce(i.inhparent, s.relid)::regclass AS tbl, sum(s.n_tup_ins) AS n_tup_ins, sum(s.n_tup_upd) AS n_tup_upd,
       sum(s.n_tup_hot_upd) AS n_tup_hot_upd, sum(s.n_dead_tup) AS n_dead_tup, sum(s.autovacuum_count) AS autovacuum_count,
       round(100.0 * sum(s.n_tup_hot_upd) / nullif(sum(s.n_tup_upd), 0), 1) AS hot_pct
FROM pg_stat_user_tables s LEFT JOIN pg_inherits i ON i.inhrelid = s.relid
WHERE coalesce(i.inhparent, s.relid) IN ('deliveries'::regclass, 'attempts'::regclass, 'idempotency_keys'::regclass)
GROUP BY 1;

-- Cada indice de deliveries e attempts, somadas as particoes (o indice do pai particionado nao ocupa nada).
CREATE TEMP VIEW indexes AS
SELECT x.indrelid::regclass AS tbl, x.indexrelid::regclass AS index,
       coalesce((SELECT sum(pg_relation_size(i.inhrelid)) FROM pg_inherits i WHERE i.inhparent = x.indexrelid), 0) AS bytes
FROM pg_index x WHERE x.indrelid IN ('deliveries'::regclass, 'attempts'::regclass);

CREATE TEMP VIEW expired AS
SELECT calls, total_exec_time, rows, wal_bytes FROM pg_stat_statements WHERE query LIKE 'DELETE FROM idempotency_keys%';

SELECT coalesce((SELECT n_dead_tup FROM tables WHERE tbl = 'deliveries'::regclass)::text, '') AS d_dead,
       coalesce((SELECT n_dead_tup FROM tables WHERE tbl = 'attempts'::regclass)::text, '') AS a_dead,
       coalesce((SELECT hot_pct FROM tables WHERE tbl = 'deliveries'::regclass)::text, '') AS d_hot_pct,
       coalesce((SELECT hot_pct FROM tables WHERE tbl = 'attempts'::regclass)::text, '') AS a_hot_pct,
       coalesce((SELECT round(sum(bytes) / 1048576.0, 1) FROM indexes WHERE tbl = 'deliveries'::regclass)::text, '') AS d_idx_mb,
       coalesce((SELECT round(sum(bytes) / 1048576.0, 1) FROM indexes WHERE tbl = 'attempts'::regclass)::text, '') AS a_idx_mb,
       coalesce((SELECT round(sum(total_exec_time))::text FROM expired), '') AS delete_ms,
       coalesce((SELECT sum(rows)::text FROM expired), '') AS deleted,
       -- WAL das instrucoes, sem o DELETE, por Delivery sent; o total desde a semente inclui o DELETE e o autovacuum.
       coalesce(round((SELECT sum(wal_bytes) FROM pg_stat_statements WHERE query NOT LIKE 'DELETE FROM idempotency_keys%')
         / nullif((SELECT count(*) FROM deliveries WHERE project = :'project' AND status = 'sent'), 0))::text, '') AS wal_per_dlv,
       round(pg_wal_lsn_diff(pg_current_wal_lsn(), :'lsn0') / 1048576.0, 1) AS wal_total_mb
\gset
\echo d_dead=:d_dead
\echo a_dead=:a_dead
\echo d_hot_pct=:d_hot_pct
\echo a_hot_pct=:a_hot_pct
\echo d_idx_mb=:d_idx_mb
\echo a_idx_mb=:a_idx_mb
\echo delete_ms=:delete_ms
\echo deleted=:deleted
\echo wal_per_dlv=:wal_per_dlv
\echo wal_total_mb=:wal_total_mb

\echo
\echo 'S8: tabelas, somadas as particoes'
SELECT * FROM tables ORDER BY tbl::text;
\echo 'S8: indices, somadas as particoes'
SELECT tbl, index, pg_size_pretty(bytes) AS size FROM indexes ORDER BY tbl::text, index::text;
\echo 'S8: o DELETE das chaves vencidas'
SELECT calls, round(total_exec_time) AS total_ms, rows, pg_size_pretty(wal_bytes) AS wal FROM expired;
