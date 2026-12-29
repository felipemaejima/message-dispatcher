-- Numeros de uma rodada (docs/specs/benchmark.md, O que o report.sql calcula). Pelo stdin:
--   psql -X -U app -d app -v project=bench [-v warmup=<s> -v duration=<s>] [-v per_minute=1] < bench/sql/report.sql
-- As linhas chave=valor vao para o summary.txt, vazias sem dado; sem duration (drenagem), chegada e latencia nao rodam.
\set ON_ERROR_STOP on
\set QUIET on
\pset footer off

-- Attempts succeeded do Project: com 0% de erro, uma por Delivery sent. attempts nao tem project.
CREATE TEMP VIEW done AS
SELECT d.occurred_at, a.started_at + a.duration_ms * interval '1 millisecond' AS done_at
FROM attempts a JOIN deliveries d ON d.id = a.delivery_id AND d.occurred_at = a.occurred_at
WHERE d.project = :'project' AND a.result = 'succeeded';

-- Drenagem: sem os primeiros e os ultimos 10% por conclusao; 80% de N / o intervalo restante.
SELECT (SELECT count(*) FROM deliveries WHERE project = :'project' AND status = 'sent') AS sent,
       coalesce(round(extract(epoch FROM max(done_at) - min(done_at)), 1)::text, '') AS drain_s,
       coalesce(round(count(*) FILTER (WHERE kept) / nullif(extract(epoch FROM max(done_at) FILTER (WHERE kept)
             - min(done_at) FILTER (WHERE kept)), 0), 1)::text, '') AS sent_per_s
FROM (SELECT done_at, rn > n / 10 AND rn <= n - n / 10 AS kept
      FROM (SELECT done_at, row_number() OVER (ORDER BY done_at) AS rn, count(*) OVER () AS n FROM done) r) k
\gset
\echo sent=:sent
\echo drain_s=:drain_s
\echo sent_per_s=:sent_per_s

\if :{?duration}
-- Patamar: de min(occurred_at) + warmup ate + duration.
CREATE TEMP VIEW plateau AS
SELECT min(occurred_at) + :warmup * interval '1 second' AS t0,
       min(occurred_at) + (:warmup + :duration) * interval '1 second' AS t1
FROM done;

-- O patamar em UTC, no formato do queue.csv, que o run.sh filtra por ele.
SELECT coalesce(to_char(t0 AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), '') AS plateau_from,
       coalesce(to_char(t1 AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), '') AS plateau_to
FROM plateau
\gset
\echo plateau_from=:plateau_from
\echo plateau_to=:plateau_to

SELECT round(count(*) / :duration::numeric, 1) AS arrival_per_s
FROM done, plateau WHERE done_at >= t0 AND done_at < t1
\gset
\echo arrival_per_s=:arrival_per_s

-- Attempts de qualquer resultado concluidas no patamar, por segundo: com erro, passa da vazao sent (S6).
SELECT round(count(*) / :duration::numeric, 1) AS attempts_per_s
FROM attempts a JOIN deliveries d ON d.id = a.delivery_id AND d.occurred_at = a.occurred_at, plateau
WHERE d.project = :'project' AND a.duration_ms IS NOT NULL
  AND a.started_at + a.duration_ms * interval '1 millisecond' >= t0
  AND a.started_at + a.duration_ms * interval '1 millisecond' < t1
\gset
\echo attempts_per_s=:attempts_per_s

-- Ponta a ponta das Attempts cuja occurred_at cai no patamar, em ms.
SELECT coalesce(round(p[1])::text, '') AS latency_p50_ms, coalesce(round(p[2])::text, '') AS latency_p95_ms,
       coalesce(round(p[3])::text, '') AS latency_p99_ms, coalesce(round(p[4])::text, '') AS latency_p999_ms
FROM (SELECT percentile_cont(ARRAY[0.5, 0.95, 0.99, 0.999]::float8[]) WITHIN GROUP (
             ORDER BY extract(epoch FROM done_at - occurred_at) * 1000)::numeric[] AS p
      FROM done, plateau WHERE occurred_at >= t0 AND occurred_at < t1) l
\gset
\echo latency_p50_ms=:latency_p50_ms
\echo latency_p95_ms=:latency_p95_ms
\echo latency_p99_ms=:latency_p99_ms
\echo latency_p999_ms=:latency_p999_ms
\endif

\echo
\echo 'pg_stat_statements: as 15 instrucoes de maior total_exec_time'
SELECT calls, round(total_exec_time) AS total_ms, round(mean_exec_time::numeric, 3) AS mean_ms, wal_bytes,
       left(regexp_replace(query, '\s+', ' ', 'g'), 160) AS query
FROM pg_stat_statements ORDER BY total_exec_time DESC LIMIT 15;

\echo 'pg_stat_user_tables: particoes de deliveries e attempts com escrita'
SELECT relname, n_tup_ins, n_tup_upd, n_tup_hot_upd, n_dead_tup, autovacuum_count
FROM pg_stat_user_tables
WHERE relid IN (SELECT inhrelid FROM pg_inherits WHERE inhparent IN ('deliveries'::regclass, 'attempts'::regclass))
  AND n_tup_ins + n_tup_upd > 0
ORDER BY relname;

\if :{?per_minute}
-- S7: Attempts succeeded por minuto UTC de conclusao, no formato do queue.csv ate o minuto: minute=<minuto> <n>.
SELECT 'minute=' || m || ' ' || count(*)
FROM (SELECT to_char(done_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI') AS m FROM done) d GROUP BY m ORDER BY m
\g (format=unaligned tuples_only=on)
\endif
