# Histórico confiável em Postgres a alto volume

Pesquisa do ticket [#6](https://github.com/felipemaejima/message-dispatcher/issues/6), que alimenta o [#16](https://github.com/felipemaejima/message-dispatcher/issues/16) (modelo do histórico).

Fontes: documentação do PostgreSQL 19 (a versão "current" em dez/2026), pgx v5.14.0, pg_partman 5.x e documentação oficial do RabbitMQ e do Redis. Números sem fonte são **aritmética rotulada** ou **a medir no benchmark**.

## Resposta

**Padrão recomendado:** tabelas append-only (`eventos`, `envios`, `tentativas` e `cadastro_alteracoes`), particionadas por `RANGE` diário. Particionamento nativo, com um job de manutenção pequeno no próprio serviço, sem `pg_partman` por enquanto. O worker grava em lote: uma transação síncrona a cada N mensagens ou T ms, e só depois faz o ack do lote no broker. A retenção é `DROP`/`DETACH` de partição. Outbox só onde uma mesma requisição precisa alterar o Postgres **e** publicar na fila.

1. **O worker é o único escritor do histórico de Eventos, envios e tentativas.**
   - Eventos podem chegar direto na fila, publicados por sistemas externos, e não só pela API. Por isso quem grava é quem consome.
   - O worker acumula os resultados em memória e grava em uma transação por lote. Depois do `COMMIT` faz um único ack: `basic.ack` com `multiple=true` no RabbitMQ, ou `XACK` com vários IDs no Redis.
   - Crash antes do commit: as mensagens são reentregues e o histórico fica completo. Os envios já feitos ao Provedor nesse lote, porém, não ficaram registrados e **serão reenviados**. A janela de envio duplicado por crash é um lote (N mensagens ou T ms).
   - Crash depois do commit e antes do ack: há reentrega, e a checagem do item 4 impede o reenvio.
   - Assim, "processado" implica "registrado", sem 2PC.
2. **Cada commit vai a disco: o ganho de vazão vem do lote, não de `synchronous_commit=off`.**
   - A 10k envios/s, um commit por mensagem daria 10k flushes de WAL por segundo.
   - Com lotes de ~200–500 mensagens a cada ≤100 ms, isso cai para dezenas de commits/s por réplica. O tamanho do lote é **a medir no benchmark**.
   - Não combine `synchronous_commit=off` com ack após commit. Um crash perde até 3×`wal_writer_delay` (600 ms no default) de lotes que já foram confirmados no broker, ou seja, histórico perdido sem reentrega.
   - Se o lote não bastar, a alavanca durável é `commit_delay` (group commit síncrono).
3. **A deduplicação define a forma da escrita.**
   - Os brokers entregam pelo menos uma vez (at-least-once), então a reentrega acontece.
   - Um índice único em tabela particionada precisa conter a chave de partição. Por isso **a chave de partição tem que ser determinística por mensagem**: o `ocorrido_em` do Evento, carimbado na publicação e levado no payload, nunca o `now()` do insert.
   - **Chaves:** `eventos (evento_id, ocorrido_em)` e `envios (envio_id, ocorrido_em)`. O `evento_id` e o `ocorrido_em` são carimbados pelo publicador. O `envio_id` é derivado de forma determinística de (`evento_id`, Canal, receptor), por exemplo com UUID v5, e **nunca** gerado no insert, senão o `ON CONFLICT` nunca dispara. `tentativas` não tem chave de deduplicação: o que impede tentativa repetida é a checagem do item 4.
   - Isso torna `evento_id` + `ocorrido_em` um **contrato obrigatório do payload v2** para publicadores externos.
   - **Validação de janela antes do envio:** uma mensagem com `ocorrido_em` sem partição (mais antiga que a retenção, além do premake, ou lixo) derrubaria o lote inteiro em loop de reentrega. O worker valida `agora − retenção ≤ ocorrido_em ≤ agora + premake` antes de chamar o Provedor. Fora da janela, a mensagem é rejeitada sem requeue e vai para dead-letter.
   - Particionar `envios` e `tentativas` pelo mesmo `ocorrido_em` do Evento tem um efeito colateral bom: a árvore Evento → envios → tentativas cai na mesma faixa de partições, e o `DROP` da retenção apaga árvores inteiras, sem órfãos.
   - `COPY` não tem `ON CONFLICT`, e uma única duplicata derruba o comando todo.
   - Comece com `INSERT ... ON CONFLICT DO NOTHING` multi-linha, as várias tabelas em um `SendBatch` do pgx. Use `CopyFrom` só para tabelas sem chave única ou se o benchmark mostrar necessidade.
4. **A chamada ao Provedor nunca é transacional.**
   - A garantia é pelo menos uma vez com idempotência.
   - **Uma consulta por lote, antes de enviar:** "quais destes `envio_id` já têm tentativa bem-sucedida?" (`tentativas (envio_id)` indexado). Esses envios são pulados.
   - A checagem não depende de flag de reentrega, porque duplicatas vindas de cima (republicação do relay da outbox, publicador que reenvia após perder o confirm) chegam como mensagens novas, sem `redeliver=true` no RabbitMQ e com contador de entregas zerado no PEL do Redis. Elas são pegas porque o `envio_id` é o mesmo.
   - **O que ainda duplica:** o envio feito no lote que crashou antes do commit (item 1), a corrida entre duas réplicas com a mesma duplicata, e duplicatas do publicador com outro `evento_id`. Para fechar isso, só uma chave de idempotência no Provedor, onde ele aceitar.
   - Uma tentativa repetida de verdade (o Provedor foi chamado de novo) **é** um fato novo e entra como nova linha em `tentativas`.
5. **Sem `UPDATE` no histórico.**
   - O estado de um envio é a sua última tentativa, não uma coluna `status` atualizada.
   - Com update, o HOT só funciona se `status` não for indexado, e um dashboard vai querer indexá-lo. Append-only não gera tuplas mortas, então o vacuum só congela (freeze) e não limpa.
6. **Integridade sem FKs entre as tabelas particionadas do histórico.**
   - Uma FK para tabela particionada teria que referenciar uma chave única que inclui a chave de partição. Além disso, o `DETACH` passa a travar as tabelas que referenciam.
   - A integridade vem de três coisas: o mesmo lote/transação grava a árvore de uma mensagem, os IDs são imutáveis e a chave de partição é compartilhada.
   - O cadastro (receptores, templates) segue com FKs normais.
7. **Mudanças de cadastro: mesma transação da mudança, tabela simples.**
   - O volume é baixo, então o registro de auditoria entra no mesmo `BEGIN … COMMIT` do `UPDATE` no cadastro. Particionar só se o volume justificar.
8. **Outbox:** só quando uma requisição da API altera o Postgres e também precisa publicar.
   - Exemplo: uma mudança de cadastro que dispara um Evento, ou a API persistindo o Evento para devolvê-lo já consultável.
   - Na mesma transação vai a linha de `outbox`. Um relay faz `SELECT … FOR UPDATE SKIP LOCKED LIMIT n`, publica com publisher confirms e apaga a linha.
   - A `outbox` é o único ponto de churn (insert + delete por mensagem). Fica pequena, sem particionamento, e o relay pode publicar em duplicata, o que é coberto pelo `evento_id` estável (itens 3 e 4).
   - Se a API só publica, sem gravar no Postgres, basta publisher confirm, sem outbox.

**O que é transacional e o que é eventual**

| Transacional (mesmo commit) | Eventual (atraso aceito) |
|---|---|
| Lote de histórico do worker, antes do ack | Visibilidade do histórico (≤ T ms do flush) |
| Mudança de cadastro + sua linha de auditoria | Publicação via outbox (latência do relay) |
| Alteração no Postgres + linha de `outbox` | Status vindo de webhooks dos Provedores |
| | Criação/expurgo de partições, `ANALYZE` do pai, agregados para Grafana |

**Particionamento nativo ou `pg_partman`:** nativo, com um job no serviço.
- **O que o job faz:** no boot e uma vez por dia, cria as partições dos próximos 7 dias com `CREATE TABLE IF NOT EXISTS … PARTITION OF`, faz `DETACH`/`DROP` das partições mais antigas que a retenção e roda `ANALYZE` nas tabelas pai.
- **Por que não `pg_partman`:** exige uma imagem Docker customizada, e o background worker dele exige `shared_preload_libraries` e restart. Para 4 tabelas, são poucas dezenas de linhas de Go contra uma dependência de infra a mais.
- **Sem partição `DEFAULT`:** ela impede `DETACH … CONCURRENTLY` e obriga um scan a cada `ATTACH`. Com a validação de janela do item 3, uma partição faltando significa premake atrasado: o insert falha alto, sem perda, mas com reenvio do lote. Por isso merece alerta.
- Adote o `pg_partman` quando houver muitos conjuntos de partições.

**Índices:** o mínimo, porque cada índice é custo em toda inserção.
- `envios (receptor_id, ocorrido_em)` e `envios (evento_id)`, além de `tentativas (envio_id)`, criados na tabela pai para propagar às partições.
- Toda consulta da API deve exigir um intervalo de período, para haver poda de partições. Uma consulta por receptor sem período varre o índice de todas as partições.
- BRIN em `ocorrido_em` é opcional, só se houver consultas de sub-faixas dentro do dia.

**Números aproximados (aritmética, não medição)**

| | 1k envios/s | 10k envios/s |
|---|---|---|
| Envios/dia | 86,4 M | 864 M |
| Linhas/s (envio + ≥1 tentativa, + Evento) | ~2–3k | ~20–30k |
| Heap/dia, supondo ~200 B/linha, sem índices | ~35–50 GB | ~350–500 GB |
| Partições (4 tabelas × 1/dia × 90 dias, retenção **suposta**) | ~360 | ~360 (ou horárias: ~8.600, acima de "alguns milhares") |

**Trade-offs:**
- A retenção é decisão de primeira classe para o #16. A 10k/s, o disco manda.
- Cada crash reenvia ao Provedor até um lote de mensagens que já tinham sido enviadas. Lote menor encolhe essa janela, mas custa mais commits.
- O ack fica atrasado em até T ms (o flush). O prefetch do RabbitMQ (em mensagens) precisa ser ≥ ao tamanho do lote, e a faixa recomendada de 100–300 é um bom ponto de partida.
- Sem FKs, a integridade depende do código do worker, e um teste precisa cobrir isso.
- Partições diárias a 10k/s ficam grandes. Partições horárias multiplicam o número de partições e o tempo de planejamento.

## Evidências

### Particionamento, retenção e limites
- "Dropping an individual partition using `DROP TABLE`, or doing `ALTER TABLE DETACH PARTITION`, is far faster than a bulk operation. These commands also entirely avoid the `VACUUM` overhead caused by a bulk `DELETE`." [ddl-partitioning](https://www.postgresql.org/docs/19/ddl-partitioning.html)
- O `DETACH … CONCURRENTLY` pede só o lock `SHARE UPDATE EXCLUSIVE` no pai [ddl-partitioning](https://www.postgresql.org/docs/19/ddl-partitioning.html). Ele "cannot be run in a transaction block and is not allowed if the partitioned table contains a default partition", e o `DETACH` obtém o lock `SHARE` "on any tables that reference this partitioned table in foreign key constraints" [sql-altertable](https://www.postgresql.org/docs/19/sql-altertable.html).
- Uma constraint única ou PK em tabela particionada: "the constraint's columns must include all of the partition key columns" [ddl-partitioning](https://www.postgresql.org/docs/19/ddl-partitioning.html). Uma FK "must reference columns that either are a primary key or form a unique constraint" [ddl-constraints](https://www.postgresql.org/docs/19/ddl-constraints.html).
- Um insert sem partição correspondente "will cause an error". Com partição `DEFAULT`, o `ATTACH` faz scan nela, a menos que exista um `CHECK` excludente [ddl-partitioning](https://www.postgresql.org/docs/19/ddl-partitioning.html).
- O planner lida bem com "up to a few thousand partitions" quando a poda deixa poucas. Planejamento e memória crescem com as partições que sobram, e a poda "is driven only by the constraints defined implicitly by the partition keys, not by the presence of indexes" [ddl-partitioning](https://www.postgresql.org/docs/19/ddl-partitioning.html).
- Um índice criado no pai cria um índice equivalente em cada partição, inclusive nas futuras [ddl-partitioning](https://www.postgresql.org/docs/19/ddl-partitioning.html).
- O autovacuum não roda `ANALYZE` em tabelas particionadas (o pai), então é preciso rodá-lo manualmente [routine-vacuuming](https://www.postgresql.org/docs/19/routine-vacuuming.html). O PG 18 adicionou `ANALYZE ONLY` para o pai [release 18](https://www.postgresql.org/docs/release/18.0/).

### `pg_partman` e Docker
- O pg_partman 5.x só suporta particionamento declarativo nativo ("trigger-based partitioning is no longer supported"). Tem `premake` com default 4, retenção desligada por default e `retention_keep_table` com default true (só faz detach). O BGW exige `pg_partman_bgw` em `shared_preload_libraries` e roda por default a cada 3600 s. Toda partition set ganha uma partição default [pg_partman.md](https://github.com/pgpartman/pg_partman/blob/master/doc/pg_partman.md).
- A imagem oficial `postgres` não menciona o pg_partman. Extensões entram por imagem própria (pacotes no Debian, compilação no Alpine) [Docker Hub postgres](https://hub.docker.com/_/postgres).

### Escrita em lote
- "loading a large number of rows using `COPY` is almost always faster than using `INSERT`, even if `PREPARE` is used and multiple insertions are batched into a single transaction". Commit por linha faz o PostgreSQL "doing a lot of work for each row". Atualizar índices incrementalmente custa mais que criá-los depois. Rode `ANALYZE` após cargas grandes [populate](https://www.postgresql.org/docs/19/populate.html).
- `COPY` não tem cláusula `ON CONFLICT`. Por default ele "will fail if it encounters an error", e o `ON_ERROR` cobre só erros de conversão de tipo. Linhas de um `COPY` que falhou "are left in a deleted state … `VACUUM` should be used to recover the wasted space". `COPY FREEZE` não funciona em tabela particionada [sql-copy](https://www.postgresql.org/docs/19/sql-copy.html).
- "`ON CONFLICT DO NOTHING` simply avoids inserting a row". Em tabela particionada, cada linha "is routed to the appropriate partition", e o `VALUES` multi-linha é suportado [sql-insert](https://www.postgresql.org/docs/19/sql-insert.html).
- pgx: "CopyFrom can be faster than an insert with as few as 5 rows". O `Batch` existe "to avoid unnecessary network round trips", e as queries de um `SendBatch` rodam "in an implicit transaction unless explicit transaction control statements are executed" [pgx v5.14.0](https://pkg.go.dev/github.com/jackc/pgx/v5@v5.14.0).

### WAL e durabilidade
- Com o commit assíncrono, o risco "is of data loss, not data corruption", e a janela máxima "is three times `wal_writer_delay`". O modo pode ser escolhido por transação [wal-async-commit](https://www.postgresql.org/docs/19/wal-async-commit.html). O default do `wal_writer_delay` é 200 ms [runtime-config-wal](https://www.postgresql.org/docs/19/runtime-config-wal.html).
- O `commit_delay` "can improve group commit throughput by allowing a larger number of transactions to commit via a single WAL flush" e é um método síncrono [runtime-config-wal](https://www.postgresql.org/docs/19/runtime-config-wal.html), [wal-async-commit](https://www.postgresql.org/docs/19/wal-async-commit.html).
- Na primeira modificação de cada página após um checkpoint, o WAL grava a página inteira. Aumentar `checkpoint_timeout`/`max_wal_size` reduz esse custo, mas aumenta o tempo de recuperação. O `wal_compression` (`lz4`/`zstd`) comprime essas imagens [runtime-config-wal](https://www.postgresql.org/docs/19/runtime-config-wal.html).

### Vacuum em append-only
- Tabelas só com insert disparam autovacuum pelo limiar de inserts, o que marca páginas como all-visible (habilitando index-only scans) e congela tuplas. Para elas, "it may be beneficial to lower the table's autovacuum_freeze_min_age". O vacuum anti-wraparound continua obrigatório [routine-vacuuming](https://www.postgresql.org/docs/19/routine-vacuuming.html).
- O PG 18 permite que vacuums normais congelem páginas all-visible, o que "reduces the overhead of later full-relation freezing" [release 18](https://www.postgresql.org/docs/release/18.0/).
- O HOT exige que o update não modifique colunas indexadas (exceto BRIN) e que haja espaço na página [storage-hot](https://www.postgresql.org/docs/19/storage-hot.html).
- O BRIN serve para tabelas muito grandes com correlação física, como datas em append-only. É minúsculo e lossy (faz recheck), e o `autosummarize` vem desligado por default [brin](https://www.postgresql.org/docs/19/brin.html).

### Consistência banco ↔ fila
- Outbox: grava a mensagem "as part of the transaction that updates the business entities", e um relay publica, por polling ou log tailing. O relay pode publicar mais de uma vez, então o consumidor precisa ser idempotente [microservices.io](https://microservices.io/patterns/data/transactional-outbox.html).
- `SKIP LOCKED` "can be used to avoid lock contention with multiple consumers accessing a queue-like table" [sql-select](https://www.postgresql.org/docs/19/sql-select.html).
- RabbitMQ: acks "can be batched" com `multiple=true`. Entregas sem ack são reenfileiradas quando o canal fecha e chegam com `redeliver=true`. O prefetch recomendado é "100 through 300". O publisher confirm só chega depois de o broker persistir em disco, ou de um quórum de réplicas aceitar a mensagem [confirms](https://www.rabbitmq.com/docs/confirms).
- Redis: `XACK key group id [id ...]` remove do PEL. Até lá a mensagem continua pendente e pode ser reentregue ou reivindicada [XACK](https://redis.io/docs/latest/commands/xack/). O contador de entregas do PEL sobe com `XCLAIM` e com a reentrega via `XREADGROUP` [XPENDING](https://redis.io/docs/latest/commands/xpending/).

### Inferências (sem fonte direta)
- `uuidv7()` (PG 18, "temporally sortable" [release 18](https://www.postgresql.org/docs/release/18.0/)) serve só para IDs sem papel de deduplicação (`tentativa_id`, `outbox`). Nesse uso, deve dar inserção mais local no índice B-tree do que UUID v4. Isso não está documentado, e é **a medir**.
- `INSERT … SELECT FROM unnest($1::uuid[], …)` como forma de mandar o lote em uma única instrução segue da sintaxe geral `INSERT … query`, mas não aparece como exemplo na documentação.
