# Redis Streams vs RabbitMQ (quorum queues) como broker de envios

Pesquisa do ticket #4 (mapa #1), feita em 2026-12-26. Versões consideradas: Redis 8.12.2 e RabbitMQ 4.4.2, as releases estáveis mais recentes ([redis/redis releases](https://github.com/redis/redis/releases), [rabbitmq-server releases](https://github.com/rabbitmq/rabbitmq-server/releases)). O `docker-compose.yml` usa `rabbitmq:4-management`, que hoje resolve para 4.4 ([Docker Hub](https://hub.docker.com/_/rabbitmq/tags)). Os clientes são go-redis v9.24.1 e amqp091-go v1.17.0.

Trechos marcados **(inferência)** são conclusões minhas e não vêm de nenhuma fonte.

## Resposta

O Redis Streams dá entrega **at-least-once**: consumer groups com PEL e `XACK`, contador de entregas por mensagem e reclaim de órfãs via `XAUTOCLAIM` ou `XREADGROUP ... CLAIM`. Ele funciona como um **kit**, porém. Nada é reentregue sozinho quando um consumidor morre, e DLQ, limite de tentativas, backoff, TTL e prioridade ficam por nossa conta. A durabilidade só se compara à de um broker com `appendfsync always`, e a replicação é assíncrona. O RabbitMQ com quorum queues entrega tudo isso por **configuração** (policy): o fsync do Raft acontece antes do publisher confirm, o requeue de não-ackados é automático, o `delivery-limit` padrão é 20, e DLX, TTL, prioridade estrita e retry com backoff são nativos (os dois últimos desde a 4.3).

Throughput não decide a escolha com 1k msg/s por réplica: os dois passam disso por uma ordem de grandeza. Com 10k+/s, os dois passam a depender da latência de fsync do disco e de espalhar a carga por várias filas ou streams. Não há número publicado para Redis com `appendfsync always`, e o RabbitMQ com padrões e disco lento fica em ~10k msg/s.

**(inferência)** Proposta: RabbitMQ quorum queues como broker de referência, e Redis Streams como adapter alternativo atrás do `Consumer`, com as limitações abaixo documentadas e o reclaim/DLQ encapsulados dentro do adapter.

| Ponto | Redis Streams (8.x) | RabbitMQ quorum queue (4.3+) |
|---|---|---|
| Entrega / ack | At-least-once com consumer group, PEL e `XACK`. Cada mensagem vai a um único consumidor do grupo. | At-least-once com ack manual. |
| Consumidor morre com mensagem em mãos | A mensagem fica no PEL e ninguém a recebe até alguém fazer claim depois de `min-idle-time` (`XAUTOCLAIM` ou `XREADGROUP CLAIM`, 8.4+) ou `XNACK` (8.8+). | Requeue automático quando o canal ou a conexão fecha. |
| Contador de tentativas | Contador de entregas no PEL (`XPENDING`, reply de `XREADGROUP CLAIM`). | `x-delivery-count`. |
| Poison message / DLQ | Não existe DLQ nativa. A doc manda mover "para outro stream" quando o contador passar de um limite escolhido por nós. | `delivery-limit` (padrão 20) e depois DLX. DLX at-least-once é opcional. |
| Retry com atraso | Não existe (nenhum comando na referência). | `x-delayed-retry-*` com backoff linear (4.3+). |
| TTL de mensagem | Não existe por mensagem na referência de comandos (só o `MAXLEN`/`MINID` do stream inteiro). | `x-message-ttl` e `expiration`, expira para a DLX. |
| Prioridade | Não existe na referência de comandos (um stream é um log append-only). | Estrita com 32 níveis, sempre ligada (4.3+). |
| Durabilidade em crash | `appendfsync everysec` (padrão quando AOF está ligado) perde até ~1 s. `always` faz fsync antes da resposta e é "very very slow". O `redis.conf` padrão vem com `appendonly no`. | Fsync no WAL do Raft antes de confirmar ao publisher. |
| Replicação / failover | Assíncrona. `WAIT` reduz o risco, mas o failover é "best effort" e pode promover uma réplica sem dados. | Raft: o confirm só sai depois de replicar para a maioria. **(inferência)** Isso só faz diferença com 3+ nós; com um nó só (o compose atual), a comparação fica fsync contra fsync. |
| Limite de tamanho | `MAXLEN`/`MINID` (`~` aproximado). O padrão `KEEPREF` apaga entradas **ainda não ackadas**. `ACKED` (8.2+) evita isso. Memória: precisa de `maxmemory-policy noeviction` (o padrão). | `max-length` com `overflow` `drop-head` (padrão, vai para a DLX) ou `reject-publish`. |
| Escala horizontal | N consumidores num grupo fazem load balancing em 1 stream. Um stream não se particiona sozinho entre instâncias; para isso são N keys mais Cluster ou sharding nosso. | N consumidores competindo na fila, com prefetch por consumidor. Uma fila tem um líder. |
| Throughput publicado | `XADD` com pipelining: "half a million to one million items per second" numa máquina média. Latência fim-a-fim: 99,9% ≤ 2 ms. | 70.067 msg/s fim-a-fim (AMQP 0.9.1, confirms, 1 nó, disco lento, flow control elevado). 9.931 msg/s com os padrões. |
| Cliente Go | `github.com/redis/go-redis/v9`, apontado pela redis.io. Já expõe `XAutoClaim`, `XReadGroupArgs.Claim`, `XNack`, `XAckDel` e `IDMP`. | `github.com/rabbitmq/amqp091-go`, mantido pelo core team do RabbitMQ. |

Os dois números de throughput não são comparáveis: um mede só `XADD` com pipeline, o outro é fim-a-fim com confirms e fsync. Eles servem apenas para mostrar que 1k/s está longe do teto de qualquer um dos dois. Não dizem nada sobre 10k+/s com durabilidade forte.

## O que seria código nosso no Redis

1. **Loop de reclaim**: rodar `XREADGROUP ... CLAIM <min-idle>` (8.4+) ou um `XAUTOCLAIM` periódico. Sem isso, a mensagem de uma réplica que morreu fica presa no PEL para sempre.
2. **Limite de tentativas**: ler o contador de entregas e decidir quando desistir. O `XAUTOCLAIM` devolve as entradas no formato `XRANGE`, **sem** o contador, então é preciso usar o `XPENDING` estendido ou a reply do `XREADGROUP CLAIM`. No go-redis, `XMessage.DeliveredCount` só vem preenchido com `CLAIM`.
3. **DLQ**: fazer `XADD` num stream `*.dlq` e depois `XACK`/`XACKDEL` no original. **(inferência)** Isso precisa ser atômico via `MULTI`/`EXEC` ou Lua; senão, um crash entre os dois comandos duplica ou perde a mensagem. No Cluster, as duas keys precisam de hash tag para cair no mesmo slot.
4. **Retry com backoff**: não existe primitiva. **(inferência)** Seria um sorted set com score igual ao `ready_at` e um loop que reinsere no stream, ou então `XNACK` sem atraso nenhum.
5. **TTL por mensagem**: **(inferência)** gravar um `expires_at` no payload e descartar no consumo.
6. **Prioridade**: **(inferência)** um stream por nível, lido em ordem no `XREADGROUP`.
7. **Política de trim**: usar `XADD ... ACKED MAXLEN ~ N` ou `MINID` para não apagar pendentes, já que o `KEEPREF` padrão deixa ID com payload `nil` no PEL.
8. **(inferência) Nome de consumidor por réplica**: usar um nome estável, definido explicitamente por env, para que um restart recupere o próprio PEL. Remover consumidores antigos com `XGROUP DELCONSUMER` só **depois** de dar claim nos pendentes deles, porque o comando os torna "unclaimable".
9. **(inferência) Configuração do servidor**: `appendonly yes`, `appendfsync` escolhido de forma consciente e `maxmemory-policy noeviction` com `maxmemory` dimensionado.

No RabbitMQ, os itens 1 a 7 são policy e argumentos de fila. O `// todo jogar para fila dlq` em `internal/providers/consumers/rabbitmq/consumer.go` se resolve sem código no consumer: hoje o `Nack(false, false)` sem DLX configurada descarta a mensagem.

## Evidências

### Consumer groups, PEL e ack (Redis)
- "Each message is served to a different consumer so that it is not possible that the same message will be delivered to multiple consumers." ([streams](https://redis.io/docs/latest/develop/data-types/streams/))
- No `XREADGROUP`, a mensagem entra no PEL, "a list of message IDs delivered but not yet acknowledged", e sai de lá com `XACK`. O `NOACK` serve para quando "occasional message loss is acceptable". ([XREADGROUP](https://redis.io/docs/latest/commands/xreadgroup/))
- Recuperação após crash: o consumidor relê o próprio histórico com ID `0` antes de voltar para `>`. ([XREADGROUP](https://redis.io/docs/latest/commands/xreadgroup/))

### Reclaim de órfãs
- O `XAUTOCLAIM` (6.2+) "transfers ownership to `consumer` of messages pending for more than `min-idle-time`". Ele incrementa "the attempted deliveries count" (exceto com `JUSTID`), varre no máximo `COUNT*10` entradas por chamada e, desde a 7.0, remove do PEL as entradas que já foram trimadas. ([XAUTOCLAIM](https://redis.io/docs/latest/commands/xautoclaim/))
- O `XREADGROUP ... CLAIM min-idle-time` (8.4+) entrega primeiro os pendentes ociosos e depois os novos, e a reply inclui idle e número de entregas. ([XREADGROUP](https://redis.io/docs/latest/commands/xreadgroup/))
- O `XNACK` (8.8+) devolve a mensagem ao grupo com reentrega imediata. Os modos `SILENT`/`FAIL`/`FATAL` ajustam o contador, e `FATAL` marca falha permanente. O comando não é suportado no Redis Software nem no Redis Cloud. ([XNACK](https://redis.io/docs/latest/commands/xnack/))
- `XPENDING` estendido: "The number of times this message was delivered." ([XPENDING](https://redis.io/docs/latest/commands/xpending/))
- `XGROUP DELCONSUMER`: "any pending messages that the consumer had will become unclaimable after it was deleted." ([XGROUP DELCONSUMER](https://redis.io/docs/latest/commands/xgroup-delconsumer/))

### Padrão de DLQ
- Redis: "once the deliveries counter reaches a given large number that you chose, it is probably wiser to put such messages in another stream and send a notification to the system administrator. This is basically the way that Redis Streams implements the *dead letter* concept." ([streams](https://redis.io/docs/latest/develop/data-types/streams/))
- RabbitMQ: o dead-lettering acontece em reject/nack com `requeue=false`, TTL, `max-length` e `delivery-limit` excedido. A DLX é configurável por policy (`dead-letter-exchange`), e o header `x-death` traz o motivo. ([DLX](https://www.rabbitmq.com/docs/dlx))
- "Starting with RabbitMQ 4.0, the delivery limit for quorum queues defaults to 20." O DLX at-least-once exige `dead-letter-strategy: at-least-once` e `overflow: reject-publish`. ([quorum queues](https://www.rabbitmq.com/docs/quorum-queues))
- Requeue automático: "any delivery (message) that was not acked is automatically requeued when the channel (or connection) on which the delivery happened is closed." ([confirms](https://www.rabbitmq.com/docs/confirms#automatic-requeueing))

### Durabilidade e perda em crash
- `appendfsync always`: "Very very slow, very safe" (faz fsync antes de responder, com group commit). `everysec`: "you may lose 1 second of data if there is a disaster". `no`: o kernel decide, cerca de 30 s no Linux. O padrão é `everysec`. ([persistence](https://redis.io/docs/latest/operate/oss_and_stack/management/persistence/))
- O `redis.conf` do 8.12.2 traz `appendonly no`, `appendfsync everysec` e `maxmemory-policy noeviction` como padrões. ([redis.conf](https://raw.githubusercontent.com/redis/redis/8.12.2/redis.conf))
- Streams e o estado dos grupos vão para AOF, RDB e réplicas, mas "By default the asynchronous replication will not guarantee that XADD commands or consumer groups state changes are replicated". O failover "performs only a *best effort* check" e "may promote a replica that lacks some data", mesmo com `WAIT`. ([streams: Persistence, replication and message safety](https://redis.io/docs/latest/develop/data-types/streams/))
- Com qualquer política `allkeys-*`, o Redis pode evictar a key do stream. Com `noeviction`, as escritas falham quando a memória acaba. ([eviction](https://redis.io/docs/latest/develop/reference/eviction/))
- RabbitMQ: "Publisher confirms will only be issued once a published message has been successfully replicated to a quorum of members." ([quorum queues](https://www.rabbitmq.com/docs/quorum-queues)) Além disso, "Before a quorum queue confirms receipt of a message to the publisher, it ensures that any file modifications are flushed to disk". ([AMQP benchmarks](https://www.rabbitmq.com/blog/2024/08/21/amqp-benchmarks))

### Limites de tamanho
- `MAXLEN`/`MINID` com `=` ou `~`, em que `~` "may leave slightly more entries than the threshold". `KEEPREF` (o padrão) remove entradas "regardless of whether they are referenced by any consumer groups". `ACKED` "only removes entries that were read and acknowledged by all consumer groups". ([XADD](https://redis.io/docs/latest/commands/xadd/))
- Com trim ou `XDEL` sem `DELREF`/`ACKED`, "the PELs retain the deleted entries' IDs, but the actual entry payload is no longer available". ([XREADGROUP](https://redis.io/docs/latest/commands/xreadgroup/))
- RabbitMQ: no `max-length`, o padrão é descartar ou mandar para a DLX a partir da cabeça da fila (`drop-head`); `reject-publish` recusa o publish. ([maxlength](https://www.rabbitmq.com/docs/maxlength))

### TTL, prioridade e retry (RabbitMQ nativo)
- TTL por fila (`x-message-ttl`) e por mensagem (`expiration`). "Quorum queues dead letter expired messages when they reach the head of the queue." ([TTL](https://www.rabbitmq.com/docs/ttl))
- "Starting with RabbitMQ 4.3, quorum queues implement strict priority support with 32 priority levels (0-31)", sem argumento de opt-in. ([quorum queues: priorities](https://www.rabbitmq.com/docs/quorum-queues#priorities))
- "Delayed retry support for quorum queues is available as of RabbitMQ 4.3", com `delay = min(min_delay * delivery_count, max_delay)`. ([quorum queues: delayed retry](https://www.rabbitmq.com/docs/quorum-queues#delayed-retry))

### Escala horizontal
- "A single Redis stream is not automatically partitioned to multiple instances." Com "1 stream -> N consumers" se faz load balancing e se perde a ordem por item. ([streams](https://redis.io/docs/latest/develop/data-types/streams/))
- Quorum queues: "The more members a quorum queue has, the lower its throughput generally will be", e elas "benefit from consumers using higher prefetch values". ([quorum queues](https://www.rabbitmq.com/docs/quorum-queues))
- **(inferência)** Para 10k+/s, as duas opções escalam melhor com várias filas ou streams (por canal ou tenant) do que com uma única fila quente.

### Throughput publicado
- Redis: "XADD is very fast and can easily insert from half a million to one million items per second in an average machine if pipelining is used". No benchmark de latência, "99.9% of requests have a latency <= 2 milliseconds", rodado num sistema "very slow compared to today's standards". ([streams](https://redis.io/docs/latest/develop/data-types/streams/))
- RabbitMQ 4.0, quorum queue, AMQP 0.9.1, 1M mensagens de 12 bytes, um nó (Intel NUC 11), disco com fsync de 5 a 15 ms: 70.067 msg/s com flow control elevado e 9.931 msg/s com os padrões. O próprio autor diz que o teste é "somewhat artificial" (uma conexão só). ([AMQP benchmarks](https://www.rabbitmq.com/blog/2024/08/21/amqp-benchmarks))

### Clientes Go
- go-redis: "`go-redis` is the Go client for Redis", instalado com `go get github.com/redis/go-redis/v9`. ([redis.io Go guide](https://redis.io/docs/latest/develop/clients/go/)) A v9.24.1 tem `XAutoClaim`, `XReadGroupArgs.Claim`, `XNack`, `XAckDel`, `XTrim*Mode` e `XAddArgs.IdempotentID`. ([stream_commands.go](https://github.com/redis/go-redis/blob/v9.24.1/stream_commands.go)) `XMessage.DeliveredCount` vem "Only populated when using XREADGROUP with CLAIM". ([command.go](https://github.com/redis/go-redis/blob/v9.24.1/command.go))
- amqp091-go: "maintained by the RabbitMQ core team" ([repo](https://github.com/rabbitmq/amqp091-go)). Na v1.17.0, "If Recovery is nil, automatic reconnection and topology recovery are disabled": o recovery de conexão e topologia é opt-in via `Config.Recovery` ([connection.go](https://github.com/rabbitmq/amqp091-go/blob/v1.17.0/connection.go)), e o consumer atual não usa.
