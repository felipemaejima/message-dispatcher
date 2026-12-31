# Spec: telemetry

Status: implementada

Sexta das 12 specs do v2, depois de [`direct-message`](direct-message.md) e ao lado de [`delivery-guarantees`](delivery-guarantees.md). Ela entrega o que quem opera a instância precisa para ver o serviço por fora:
- a porta interna `TELEMETRY_ADDR`, com `/metrics` e `/health`, em `serve` e `work`;
- o subcomando `healthcheck` e os healthchecks de `api` e `worker` no Compose, que completam o smoke test do job `integration`;
- as métricas Prometheus, medidas só nos adapters;
- os campos e níveis de log, e o que nunca entra em log.

Quem usa: quem opera a instância, que espera o `up --wait` ficar `healthy`, aponta um Prometheus futuro para a porta interna e lê os logs no `docker compose logs`. O benchmark não depende desta spec: ele mede pelo histórico ([Plano de benchmark](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791)).

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Publication**, **Delivery**, **Attempt**, **Channel**, **Provider**, **Project**). Nenhum termo novo. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Contrato de telemetria: logs, métricas, tracing e health de API e worker](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539);
- [Deploy: Compose em prod e Kubernetes opcional](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185), para o `healthcheck` e a porta que o prod não publica;
- [Plano de benchmark e metas de escala](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791), para a definição da latência ponta a ponta;
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421), para o `X-Request-Id`;
- [Garantias de entrega: retry, DLQ, idempotência e falha parcial](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529), com o [ADR 0004](../adr/0004-application-owned-retry.md), para os desfechos do `Consumer`;
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e as resoluções de [`foundation`](https://github.com/felipemaejima/message-dispatcher/issues/28#issuecomment-8128336780), [`direct-message`](https://github.com/felipemaejima/message-dispatcher/issues/31#issuecomment-8129179492) e [`delivery-guarantees`](https://github.com/felipemaejima/message-dispatcher/issues/32#issuecomment-8129825673).

## Tickets

Quatro fatias. A primeira é a base das métricas, e as três seguintes são independentes entre si:
1. **Porta de telemetria e health**: `TELEMETRY_ADDR`, `/metrics` com os collectors padrão e `build_info`, `/health`, o subcomando `healthcheck`, os healthchecks no Compose e o smoke test completo no `integration`.
2. **Métricas do histórico**: no adapter Postgres, depois do commit.
3. **Métricas do `Consumer` e do HTTP**: no adapter RabbitMQ e no middleware do Gin.
4. **Campos e níveis de log**: campos fixos, de contexto e de request, níveis, e o teste de que nada sensível entra em log.

## Porta de telemetria

- **`TELEMETRY_ADDR`**, padrão `127.0.0.1:9090` no binário: fora do Compose, a porta sem autenticação não escuta em todas as interfaces. O `compose.yml` passa `:9090` (`TELEMETRY_ADDR: ${TELEMETRY_ADDR:-:9090}`), que a rede do Compose e o publish do dev precisam. `serve` e `work` abrem nela um `net/http` à parte, com só duas rotas: `GET /metrics` e `GET /health`. Valor que o `net.Listen` recusa faz o processo não subir.
- **Fora do Gin**: o listener vive em `internal/providers/telemetry/`, com um `http.ServeMux` da stdlib. A porta pública da API serve só a API, então `/metrics` e `/health` não são rotas `/v1`, não entram no OpenAPI nem no teste de drift, e não passam pela autenticação nem pelas métricas HTTP.
- **Sem autenticação**: a porta é interna. O `compose.yml` de prod nunca a publica. O Prometheus futuro entra na rede do Compose e raspa `api:9090` e cada `worker`, que o `:9090` do `compose.yml` alcança.
- **Ciclo de vida**: o listener abre antes de qualquer outra coisa no boot (antes do job de partições do `work`) e fecha por último no desligamento. Assim, um `work` ainda no job de partições responde 503, e não conexão recusada.
- `migrate`, `instance-key`, `rotate-credentials` e `healthcheck` são one-shot e não abrem a porta.

## `/health`

Um endpoint só, com semântica de readiness. O Compose tem um estado de health só e não reinicia `unhealthy`, então uma liveness separada só serviria ao Kubernetes, que está fora do v2.

| Processo | Checagem | Nome em `failing` |
|---|---|---|
| `serve` | `pool.Ping` no Postgres | `postgres` |
| `serve` | conexão de publish com o broker (RabbitMQ, ou o `PING` do Redis) | `broker` |
| `work` | `pool.Ping` no Postgres | `postgres` |
| `work` | consumer ativo nas duas filas | `consumer` |

- **Timeout de 1 s por checagem**, em sequência. Responde `200 {"status":"ok"}` ou `503 {"status":"unavailable","failing":["postgres"]}`, com os nomes da tabela, nessa ordem.
- **Broker no `serve`**: o `Publisher` RabbitMQ ganha `Ping(ctx) error` no tipo concreto, fora do port. Com a conexão aberta, devolve nil. Com ela fechada, tenta reabri-la pelo mesmo caminho do publish ([`direct-message`](direct-message.md#topologia)) e devolve o erro se não conseguir. Assim o health também cura a conexão, sem esperar o próximo publish. O `Publisher` Redis de [`redis-broker`](redis-broker.md#port-publisher), com `BROKER=redis`, ganha o mesmo `Ping`, que é um `PING`: o pool do go-redis reabre a conexão sozinho, e o `Ping` respeita o contexto.
- **Consumer ativo no `work`**: o `Consumer` RabbitMQ ganha `Consuming() bool` no tipo concreto, fora do port, como o `Ping` do `serve`. É verdadeiro só dentro do `Consume` e com as duas filas, a normal e a [`bulk`](flows.md#fila-bulk), consumindo: com uma só, o `consumer` aparece em `failing`. Quem sabe quantas filas consomem é o adapter, e não o `cmd/`, que só sabe que chamou o `Consume`. Até o `Dial` do broker, a checagem falha por `errNotReady`. Fica desligado durante o job de partições do boot, durante a pausa por pane de Postgres de [`delivery-guarantees`](delivery-guarantees.md#pausa-por-pane-de-postgres) e depois do SIGTERM. Uma conexão de broker perdida faz o `work` sair ([`direct-message`](direct-message.md#topologia)), então não há checagem de broker à parte.
- **Sem interface nova**: as checagens são funções montadas no `cmd/main.go` e passadas ao listener como uma lista de (nome, função). O core não sabe do health.
- O corpo do 503 não traz o texto do erro. A causa vai no log `error` da própria falha. A falha do `consumer` vem da pausa, que já tem o seu (`consumer paused`); a de `postgres` e `broker`, com o processo ocioso, não teria nenhum, então a checagem a loga ela mesma:
  - **`health check failed`**, nível `error`, com `check` (o nome em `failing`) e `error`, **uma vez por entrada em falha**: a checagem guarda se a última sondagem falhou, e só a passagem de ok para falha loga. O healthcheck do Compose sonda a cada 10 s, então uma pane loga uma vez, e a próxima, depois de uma sondagem ok, loga de novo. A volta não loga.
  - **`errNotReady` não loga nem conta como falha**: é a checagem antes de o `cmd/main.go` abrir o pool ou o broker, um estado do boot, não uma pane. Se contasse, a primeira falha real logo depois do boot não seria uma entrada em falha e sairia muda. O `consumer` só falha por `errNotReady`, e não loga.
  - O log sai quando a função da checagem volta, não no timeout de 1 s do handler: o `pool.Ping` respeita o contexto e volta em 1 s, e o `Ping` do `Publisher` só volta com a discagem, até 10 s depois.
- **Antes do pool e do broker**: como a porta abre primeiro, as checagens de `postgres` e `broker` falham até o `cmd/main.go` abrir o que elas checam. Um `serve` subindo responde 503 com os dois nomes.
- **O timeout é do `/health`**: cada checagem roda numa goroutine, e o handler a dá por falha em 1 s mesmo se ela ignorar o contexto. O `Ping` do `Publisher` ignora: a discagem do amqp091-go tem os seus 10 s.
- **`consumer` depois do SIGTERM**: falha assim que o contexto do `work` acaba, mesmo com o `Consume` ainda terminando o que tinha em mãos.

## Subcomando `healthcheck`

- Lê `TELEMETRY_ADDR`, toma a porta e faz `GET http://127.0.0.1:<porta>/health`, com timeout de 3 s (as duas checagens de 1 s e folga). Sai com 0 no 200 e com 1 em qualquer outro caso, sem imprimir nada.
- Só precisa de `TELEMETRY_ADDR`, que o `compose.yml` declara no `environment:` de `api` e `worker` (`TELEMETRY_ADDR: ${TELEMETRY_ADDR:-:9090}`), os dois serviços que a leem. Vazia, vale o padrão do binário: o `healthcheck` usa só a porta. Não lê `DATABASE_URL` nem as outras obrigatórias de `serve`/`work`.
- Entra no `switch` de `cmd/main.go`, como [`foundation`](foundation.md#binário-e-subcomandos) previa.

## Compose

- **`compose.yml`**: `api` e `worker` ganham, por âncora YAML:

  ```yaml
  healthcheck:
    test: ["CMD", "/dispatcher", "healthcheck"]
    interval: 10s
    timeout: 5s
    retries: 3
    start_period: 30s
    start_interval: 2s
  ```

  Forma exec, porque a imagem distroless não tem shell. O `start_period` cobre o job de partições do boot do `work`, e o `start_interval` faz o `up --wait` não esperar 10 s à toa. O `start_interval` exige Docker Engine 25 ou mais novo, e o README diz isso.
- Com isso, o `up --wait` espera `api` e `worker` `healthy`, não só `running`. Um container em loop de restart deixa de passar.
- **`compose.dev.yml`** publica a porta de telemetria no localhost: `127.0.0.1:${TELEMETRY_PORT:-9090}:9090` no `api` e `127.0.0.1::9090` no `worker`. O `TELEMETRY_PORT` só muda a porta do host, como o `API_PORT`, para dois `make up` ao mesmo tempo. A porta do host do `worker` é efêmera, para não quebrar `--scale worker=N`, e `docker compose port worker 9090` a mostra.
- **Job `integration`**: o `make up` agora falha se `api` ou `worker` não ficarem `healthy`, e o smoke test da imagem e do `compose.yml` fica completo, como [`foundation`](foundation.md#ci) previa. O teste ponta a ponta de `direct-message` passa também a conferir, pela rede do Compose, que `GET http://api:9090/health` e `GET http://worker:9090/health` respondem 200, Com o ticket 2, confere também que o `/metrics` do `worker` conta as Deliveries `sent` e `skipped` que ele gerou.

## Métricas

- **Prometheus por pull**, com `github.com/prometheus/client_golang` (dependência nova). Sem SDK do OTel e sem push.
- **Registry padrão**: cada adapter declara as suas métricas como variáveis do pacote, com `promauto`, e `/metrics` é o `promhttp.Handler()`. O registry padrão já traz os collectors de runtime Go e de processo. Um processo que importa um adapter sem usá-lo expõe só as séries sem rótulo dele, zeradas. `// ponytail: registry padrão; registry por processo se as séries zeradas incomodarem.`
- **Só os adapters medem.** `internal/domain` e `internal/application` nunca importam `client_golang`, e nenhuma interface nasce para isso. Os testes unitários leem os contadores com `testutil.ToFloat64`, pela diferença antes e depois.
- Prefixo `dispatcher_` em todas.

### Lista

| Métrica | Tipo | Rótulos | Onde |
|---|---|---|---|
| `dispatcher_deliveries_total` | counter | `project`, `channel`, `status`, `reason` | histórico |
| `dispatcher_attempts_total` | counter | `project`, `channel`, `provider`, `result` | histórico |
| `dispatcher_attempt_duration_seconds` | histogram | `project`, `channel`, `provider` | histórico |
| `dispatcher_delivery_latency_seconds` | histogram | `project`, `channel` | histórico |
| `dispatcher_history_batch_size` | histogram | (nenhum) | histórico |
| `dispatcher_history_write_seconds` | histogram | (nenhum) | histórico |
| `dispatcher_flow_runs_total` | counter | `project`, `status` | histórico |
| `dispatcher_delivery_reports_total` | counter | `project`, `channel`, `provider`, `type`, `result` | histórico |
| `dispatcher_consumer_outcomes_total` | counter | `outcome`, `queue` | `Consumer` |
| `dispatcher_rejected_publications_total` | counter | `reason`, `queue` | `Consumer` |
| `dispatcher_http_requests_total` | counter | `route`, `method`, `code` | Gin |
| `dispatcher_http_request_duration_seconds` | histogram | `route`, `method` | Gin |
| `dispatcher_build_info` | gauge = 1 | `version` | `serve` e `work` |

### Histórico

Medidas no adapter Postgres do port `History` de [`direct-message`](direct-message.md#port-do-histórico), **depois do commit** do `Record`. Um `Record` que falha não conta nada.

- **Só o que mudou de fato**: o `INSERT … ON CONFLICT DO UPDATE` das Deliveries devolve `RETURNING old.status, new.status, new.reason` (Postgres 18+). **Postgres 18 vira o mínimo**: a imagem de [`foundation`](foundation.md#composeyml-prod-seguro-por-padrão), o estável mais recente, já atende, e o Postgres é sempre o interno. A guarda de estado final de `direct-message` descarta as linhas que não mudam, e elas não voltam no `RETURNING`. Assim, uma reentrega não conta duas vezes, e a métrica bate com o histórico por construção.
- **`deliveries_total`**: uma unidade por linha que nasceu (`old.status` nulo) ou mudou de `status` (`old.status` ≠ `new.status`), com o `status` novo. Conta Deliveries que entraram em cada status, não Attempts:
  - `retrying` → `sending` numa volta conta um `sending`;
  - a Delivery em `sending` reenviada depois de um crash, que ganha uma Attempt e continua `sending`, não conta;
  - `reason` é o da linha, vazio quando não há (`sending`, `retrying`, `sent`).
  - Sem `provider`: a Delivery `failed` por `channel_not_configured` não tem um.
- **`attempts_total`** e **`attempt_duration_seconds`**: uma unidade por Attempt que saiu de `sending` para um desfecho (`succeeded`/`transient`/`rate_limited`/`permanent`), na segunda transação, com o `provider` da Attempt e a duração gravada em `duration_ms`. A instrução das Attempts também devolve, por `RETURNING`, só as linhas que a sua guarda (`result` ainda `sending`) alterou, e só essas contam. A Attempt que fica em `sending` por crash nunca conta. O `project` e o `channel` da Attempt, que a tabela `attempts` não tem, vêm da Delivery dela no mesmo lote: o handler sempre grava a Attempt junto da sua Delivery.
- **`delivery_latency_seconds`**: na transição para `sent`, `started_at` + `duration_ms` da Attempt `succeeded` − `occurred_at` da Publication. Os três valores são os gravados, devolvidos pelo `RETURNING` das duas instruções (o `duration_ms` em milissegundos inteiros). É a definição do p99 ponta a ponta do gate do [benchmark](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791).
  - **Latência negativa não é observada**: o `occurred_at` pode estar até `domain.DaysAhead` (7) dias à frente e os relógios do integrador e do worker divergem, então o fim da Attempt pode cair antes dele. A amostra sai do histogram (sem levar a 0, que distorceria os buckets baixos), para não puxar o `_sum` nem o p99 do gate. O `deliveries_total` conta o `sent` mesmo assim.
- **`flow_runs_total`**: uma unidade por linha de `flow_runs` que nasceu ou passou de `blocked` a `expanded`, com o `status` novo, pelo `RETURNING` da instrução dos Flow runs ([`flows`](flows.md#flow-runs)). A reexpansão que não muda a linha não conta.
- **`delivery_reports_total`**: uma unidade por `RecordReport` que não falhou, depois da sua instrução e fora do `Record`, com o `report_type` em `type` e `recorded` (preencheu a coluna) ou `ignored` (tocou 0 linhas) em `result` ([`delivery-reports`](delivery-reports.md#telemetria)). O report não conta em `deliveries_total`.
- **`history_batch_size`**: o número de Deliveries no `Record`. **`history_write_seconds`**: a duração da transação do `Record`.
- Se o plano B do gravador separado vier, as métricas vão com o adapter.

### `Consumer`

Medidas no adapter RabbitMQ, **depois que o desfecho é aplicado** ao broker, e no adapter Redis, depois do `EXEC` ([`redis-broker`](redis-broker.md#telemetria)).

- **`consumer_outcomes_total`**, com o `outcome` da tabela de [`delivery-guarantees`](delivery-guarantees.md#port-consumer):

  | Desfecho do handler | `outcome` |
  |---|---|
  | `ack` | `ack` |
  | `retry(attempt, n)` | `retry` |
  | `retry(rate_limit)` | `deferred` |
  | `retry(postgres)` | `requeued` |
  | `requeue` (sobra do SIGTERM) | `requeued` |
  | `dead_letter(reason)` | `dead_letter` |

  Conta o que foi aplicado: um `dead_letter` cujo publish na `.dead` falhou e voltou por `nack` conta `requeued`. O `ack`, `nack` ou `reject` que o amqp091-go recusa (canal já fechado) não conta nada: o broker devolve a mensagem sozinho.
- **`rejected_publications_total`**: uma unidade por `dead_letter` aplicado (publish na `.dead` confirmado e `ack` na original), com o `reason` do enum de [`direct-message`](direct-message.md#motivos-de-dead-letter) (`malformed`, `too_large`, `unsupported_version`, `unknown_type`, `invalid`, `unknown_project`, `out_of_window`, `postgres_error` e, só no Redis, `delivery_limit`). Conta também `malformed`, `too_large`, `postgres_error` e `delivery_limit`, que não ganham linha em `rejected_publications`, e a dead-letter de um `flow_batch` ou de um [`delivery_report`](delivery-reports.md#worker-o-delivery_report), que não são Publications: a métrica conta toda dead-letter que o worker decide, para que, no RabbitMQ, a profundidade da `.dead` menos a soma dela continue sendo o poison (ver abaixo; no Redis, o poison já conta como `delivery_limit`). O log separa o caso: `delivery report dead-lettered`. Sem `project`: a Publication inválida pode não ter.
- **Rótulo `queue`** nas duas: a fila de onde a mensagem veio, `default` ou `bulk` ([Fila `bulk`](flows.md#fila-bulk)), com os valores do `domain.Queue`.
- O adiamento por rate limit não gera linha no histórico. Ele só aparece como `deferred`, sem `project` nem `channel`, e o log `warn` leva os dois.

### Poison

A resolução do [Contrato de telemetria](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539) deixou para a spec confirmar se o poison chega ao consumer. **No RabbitMQ, não chega**:
- no RabbitMQ 4.3, o broker decide o `delivery-limit` quando a mensagem é devolvida: com o `delivery-count` acima do limite, ela vai direto para a `.dead`, com `x-death` `delivery_limit` (fato confirmado em [`delivery-guarantees`](delivery-guarantees.md#delayed-retry-no-rabbitmq-43), no código do `rabbit_fifo` da 4.3). O consumer nunca a recebe de novo, e o adapter não tem o que contar;
- com o `reject` só quando `n` > `x-delivery-count`, o `delivery-count` só passa de 20 com um poison que derruba o worker repetidas vezes ([`delivery-guarantees`](delivery-guarantees.md#retryattempt-n-reject-ou-nack)). Quem cai não conta.

Por isso, no RabbitMQ, `rejected_publications_total` conta só a dead-letter decidida pelo worker, e o sinal do poison vem do broker, pelo plugin `rabbitmq_prometheus`, ligado na imagem oficial:
- `rabbitmq_global_messages_dead_lettered_delivery_limit_total{queue_type="rabbit_quorum_queue"}` ([`metrics.md`](https://github.com/rabbitmq/rabbitmq-server/blob/main/deps/rabbitmq_prometheus/metrics.md)), no `/metrics` padrão da porta 15692. A `.dead` recebe o poison das duas filas, a normal e a [`bulk`](flows.md#fila-bulk), e não tem dead-letter própria, então todo incremento é poison de uma delas, e o contador soma as duas;
- a profundidade da `.dead` soma as duas origens, a dead-letter do worker e o poison, das duas filas. A diferença para `rejected_publications_total` é o poison.

O README aponta as duas. Conferido num nó 4.3.9 (`curl rabbitmq:15692/metrics` na rede do Compose, com um poison forçado): o contador sai no `/metrics` padrão, com um rótulo a mais, `dead_letter_strategy`, que é `at_most_once` na topologia de [`direct-message`](direct-message.md#topologia) (sem `x-dead-letter-strategy`). A profundidade por fila sai em `rabbitmq_detailed_queue_messages{vhost,queue}`, e o `/metrics` padrão traz `rabbitmq_queue_messages` sem rótulo, a soma de todas as filas.

**No Redis, chega ao adapter**, e ele o conta direto ([`redis-broker`](redis-broker.md#reclaim-e-poison)): o Redis não tem limite de entregas, então o adapter lê o contador da reply do `CLAIM` e, acima de 20, manda a entrada para a `.dead` com `reason` `delivery_limit`, sem chamar o handler. Conta `outcome` `dead_letter` e `rejected_publications_total{reason="delivery_limit"}`, que é o sinal do poison no Redis, sem exporter, e loga `warn` com `reason` e `queue`, sem `project` nem `publication_id`, que o adapter não lê.

### HTTP

No middleware de [`foundation`](foundation.md#api-regras-gerais), em `internal/providers/http/`, uma vez por request, depois do handler.

- **`route`**: o template do Gin (`c.FullPath()`, como `/v1/publications/:id`), nunca o caminho com os valores. Uma rota inexistente vira `unmatched`.
- **`code`**: o status da resposta. O histogram não leva `code`.
- **`method`**: o método HTTP, quando é um dos nove padrão (`GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `CONNECT`, `OPTIONS`, `TRACE`). Qualquer outro vira `other`: o cliente escolhe o método livremente, e sem isso cada token novo criaria uma série. A linha de log do request leva o método como veio.

### Buckets

Histogramas clássicos, com buckets fixos no código:

| Métrica | Buckets |
|---|---|
| `attempt_duration_seconds` | 0,05; 0,1; 0,25; 0,5; 1; 2,5; 5; 10; 15; 30 |
| `delivery_latency_seconds` | 0,1; 0,25; 0,5; 1; 2,5; 5; 10; 30; 60; 300; 900; 1800; 3600; 7200 (cobre os retries) |
| `history_batch_size` | 1; 5; 10; 50; 100; 500; 1000; 5000; 10000 |
| `history_write_seconds`, `http_request_duration_seconds` | os padrão do `client_golang` (`prometheus.DefBuckets`) |

### Cardinalidade

- **Rótulos fechados**: só `project`, `channel`, `provider`, `status`, `reason`, `result`, `type`, `outcome`, `queue`, `version` e, no HTTP, `route`/`method`/`code`.
- Os valores de `status`, `reason`, `result`, `type` (o tipo do Delivery report) e `queue` vêm de enums de `internal/domain`, e os de `outcome` derivam do `Outcome` do domínio, do seu `Kind` e da sua `Cause` (a [tabela do `Consumer`](#consumer)): `deferred` e `requeued` não têm constante própria. Nunca do texto do Provider.
- **Nunca são rótulo**: nome de Event, Flow, Template ou Group, `external_id`, Address e qualquer id.
- O custo aceito é dezenas de Projects × poucos Channels por instância.

### Backlog

A profundidade das filas fica fora do app: o plugin `rabbitmq_prometheus` (porta 15692) do RabbitMQ. O `/metrics` padrão dele agrega todas as filas, em `rabbitmq_queue_messages`, sem rótulo, e a profundidade por fila, inclusive a da `.dead`, sai de `/metrics/detailed?family=queue_coarse_metrics`, em `rabbitmq_detailed_queue_messages{vhost,queue}`, como [Poison](#poison) conferiu. O README aponta os dois. A porta não é publicada no prod: o Prometheus futuro a alcança pela rede do Compose.

## Log

`slog` JSON no stdout, nível por `LOG_LEVEL` ([`foundation`](foundation.md#log)), chaves em snake_case.

### Campos

- **Em todo log**: `time`, `level`, `msg`, `cmd` (`serve`, `work`, `migrate`, `instance-key`, `rotate-credentials`) e `version`. O `logger` de cada subcomando nasce em `cmd/main.go` com `slog.New(handler).With("cmd", …, "version", …)` e vira o `slog.Default()`.
  - **Desvio**: a resolução do [Contrato de telemetria](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539) dava o `version` como o `DISPATCHER_VERSION`. Aqui ele é o `main.version` do binário (o `-ldflags` de [`foundation`](foundation.md#binário-e-subcomandos)), o mesmo do `build_info`. Na release ele é a tag, a mesma do `DISPATCHER_VERSION` do `compose.yml`, e lê-lo do binário evita que um `.env` errado minta no log.
- **De contexto, quando existem**: `project`, `publication_id`, `delivery_id`, `channel`, `provider`, `attempt` (o número), `reason`, `http_status` e `provider_code` (do erro do Provider), `error` e `flow_run_id` (na expansão do Event, por Flow, com a `key` do Flow em `flow`). O handler da Publication monta um `slog.With("project", …, "publication_id", …)` no começo e o estende por Delivery. O `publication_id` é a chave de correlação entre a API e o worker. Um Flow `blocked` loga `warn` com `project`, `publication_id`, `flow_run_id` e os caminhos que faltaram (`missing`).
  - O `slog.With` sai do logger que o `cmd/main.go` injeta no handler, o mesmo do `slog.Default()`: o core não lê estado global.
  - Cada Delivery gravada ganha uma linha pelo seu `status` (`delivery sent`, `delivery skipped`, `delivery retrying`, `delivery failed`, nos níveis da tabela), e cada Attempt que saiu de `sending`, uma linha `attempt`, em `debug`, com o `result`. As duas levam `delivery_id`, `channel` e, quando há, `provider`, `attempt` (de 1 em diante), `reason`, `http_status` e `provider_code`.
- **Request da API**: uma linha por request, emitida pelo middleware de log de [`foundation`](foundation.md#api-regras-gerais) depois do handler, com `request_id` (o `X-Request-Id` de `foundation`), `method`, `route` (o mesmo template das métricas), `status`, `duration_ms` e, quando a chave autentica, `project` e `key_id` ([`tenancy`](tenancy.md#middleware-de-autenticação)). Na [rota de webhook](delivery-reports.md#telemetria), que não tem chave, `project` e `channel` da URL só depois que o Channel foi achado: um segmento fora da regra ou inexistente não entra no log. Nunca o caminho cru nem a query string: o `external_id` e os filtros de `GET /v1/deliveries` viajam neles.
- **5xx**: o adaptador de erro de `foundation` guarda o erro interno no contexto do Gin (`c.Error`), e a linha do request o leva em `error`.
- **Panic**: o recovery de `foundation` escreve uma linha `panic`, nível `error`, com `request_id`, o valor em `panic` e a `stack`. A linha do request desse request sai com status 500 (ou o já enviado), sem `error`: o `request_id` liga as duas.

### `error` e o erro do Provider

- O campo `error` é só para erro de infraestrutura (Postgres, broker, decifragem).
- **O erro do Provider nunca vai em `error`**: o `*domain.ProviderError` de [`direct-message`](direct-message.md#classificação-do-send) carrega a mensagem do Provider, que pode ecoar Address ou conteúdo. O log leva só `reason`, `http_status` e `provider_code`. O texto truncado em 1 KiB fica no histórico, sob o controle de acesso da API.

### Nunca entram em log

Em nenhum nível:
- valor de Address, `external_id` (o integrador pode usar o e-mail) e `attributes` do Recipient;
- `content`, `data`, conteúdo renderizado e o corpo da Publication;
- Project key, Instance key e o header `Authorization` (o `key_id` pode entrar);
- `credentials` e `settings` de Channel, `CREDENTIALS_KEY` e `CREDENTIALS_KEY_PREVIOUS`;
- bodies de request e response, o caminho cru e a query string;
- o valor do `Idempotency-Key` e a impressão digital;
- o texto do erro do Provider;
- o corpo do webhook, os headers de assinatura, o `webhook_secret` e o Address que o corpo do Provider traz.

### Níveis

| Nível | O quê |
|---|---|
| `debug` | request 2xx; Delivery `sent` ou `skipped`; cada Attempt; Delivery report descartado na rota de webhook (`delivery report discarded`, com `project`, `channel` e `provider`) |
| `info` | boot (com as portas: `api started` com `addr` e `telemetry_addr`, `worker started` com `queue` e `telemetry_addr`), topologia declarada (`topology declared`, com `queue`, depois do `Dial` do broker em `serve` e `work`), desligamento; tick do job de partições que criou ou apagou algo, com as contagens; `rotate-credentials` com as contagens; retomada do consumo depois da pausa; request 4xx; Delivery que vai para `retrying` |
| `warn` | Delivery `failed`; dead-letter, com `reason` e, quando existem, `project` e `publication_id` (a de um `delivery_report` é `delivery report dead-lettered`, com `reason` e, quando existem, `project` e `channel`); adiamento por rate limit, com `project` e `channel`; Flow `blocked`, com `flow_run_id` e `missing`; lote que o broker não aceitou, com `flow_run_id`; corpo de webhook assinado que o adapter não entende (`webhook body not understood`, com `project`, `channel` e `provider`); script do mover do atraso do Redis que falhou, com `queue` e `error` ([`redis-broker`](redis-broker.md#mover-do-atraso)) |
| `error` | Postgres ou broker fora, inclusive a checagem do `/health` que passa a falhar (`health check failed`, uma vez por entrada em falha, ver [`/health`](#health)), a pausa por pane de Postgres (uma vez por pausa), cada falha de Postgres de um handler (`postgres failed`, com o erro, inclusive a que vai para a dead-letter como `postgres_error`) e a conexão do broker perdida; credencial que nenhuma chave decifra, com `project` e `channel`; request 5xx |

- Sucesso por unidade só em `debug`. No padrão (`info`), o volume se vê pelas métricas.
- As linhas de `info`, `warn` e `error` que [`channels`](channels.md#log), [`direct-message`](direct-message.md#log) e [`delivery-guarantees`](delivery-guarantees.md#log) já fixaram ficam como estão: esta tabela as reúne.
- O `healthcheck` não loga.

## `.env.example`

| Variável | Uso |
|---|---|
| `TELEMETRY_ADDR` | endereço da porta interna de `/metrics` e `/health` em `serve` e `work` (padrão `127.0.0.1:9090` no binário, `:9090` no `compose.yml`). Nunca publicada no prod |
| `TELEMETRY_PORT` | só do `make up`: porta do localhost em que o `compose.dev.yml` publica a telemetria do `api` (padrão `9090`) |

## Docs que mudam junto

- **`README.md`**:
  - a porta interna `TELEMETRY_ADDR`, `/metrics` e `/health` (o 503 e os nomes em `failing`), e o `healthcheck` no Compose, com o Docker Engine 25 como mínimo;
  - o Postgres 18 como mínimo da imagem do `compose.yml`;
  - a lista de métricas e rótulos, e como ver a porta do `worker` em dev (`docker compose port worker 9090`);
  - o backlog e o poison pelo `rabbitmq_prometheus`, com as métricas que [Poison](#poison) e [Backlog](#backlog) citam;
  - os níveis de log e o que nunca entra em log.
- **`.env.example`**: como acima.
- **`docs/specs/foundation.md`**:
  - "API: regras gerais": "Os campos e níveis desse log são de `telemetry`" aponta para cá;
  - "Log": a linha dos campos fixos aponta para cá, e sai o "Até lá";
  - "Compose": a linha "Healthchecks" passa a citar os de `api` e `worker`, e sai o "Até lá, `up --wait` espera … `running`";
  - "CI": o job `integration` deixa de dizer que o smoke test fica incompleto até `telemetry`;
  - "`.env.example`" e "Fora desta spec": sai `TELEMETRY_ADDR` da lista das specs seguintes e a linha de `telemetry`.
- **`docs/specs/tenancy.md`**: "Log" e "Fora desta spec" apontam para cá, e sai a linha de `telemetry`.
- **`docs/specs/channels.md`**: "Log" e "Fora desta spec" apontam para cá, e sai a linha de `telemetry`.
- **`docs/specs/direct-message.md`**:
  - "Topologia": o `/health` do `serve` aponta para [`/health`](#health);
  - "Port do histórico": a linha das métricas aponta para [Histórico](#histórico);
  - "Log": sai o "Até lá", e a seção aponta para cá;
  - "Fora desta spec": sai a linha de `telemetry`.
- **`docs/specs/delivery-guarantees.md`**: "Pausa", "Reserva antes da primeira transação" e "Log" apontam para cá, e sai a linha de `telemetry` de "Fora desta spec".

Sem mudança no `GLOSSARY.md`, nos ADRs, no `payload.json` nem no OpenAPI: não há termo novo, o envelope não muda e a porta de telemetria não é rota da API.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| Cenários, coleta e relatório do benchmark | [`benchmark`](benchmark.md) |

Fora do v2: tracing distribuído (OTel, com o `traceparent` num header do broker, fora do payload), Prometheus, Grafana e Loki implantados, alertas, liveness separada e métricas de backlog dentro do app.

## Critérios de aceite

- No `make up`, `api` e `worker` ficam `healthy`. Parando o `postgres`, os dois ficam `unhealthy` e o `GET /health` de cada um responde 503 com `postgres` em `failing` (no `work`, `consumer` também aparece depois que a pausa começa). Subindo o `postgres` de novo, voltam a `healthy`.
- Com o `compose.dev.yml`, `curl localhost:9090/metrics` traz `dispatcher_build_info{version="dev"} 1` e os collectors de Go. O `compose.yml` sozinho (`docker compose -f compose.yml config`) não publica a porta 9090.
- `GET /metrics` e `GET /health` na porta da API (8080) respondem 404.
- Depois de uma Direct message com um Recipient com Address e outro sem, o `/metrics` do `worker` mostra `dispatcher_deliveries_total` com `status="sent"` e com `status="skipped",reason="missing_address"`, e `dispatcher_attempts_total{result="succeeded"}`.
- Os testes unitários provam:
  - o `/health`: 200 com todas as checagens ok, 503 com os nomes das que falham na ordem da tabela, e o timeout de 1 s numa checagem que trava;
  - a checagem que falha: uma linha `health check failed` com `check` e `error` por entrada em falha, nenhuma nas sondagens seguintes nem no `errNotReady`, e outra depois de uma sondagem ok;
  - o `delivery_latency_seconds` não observa a transição para `sent` cujo fim da Attempt cai antes do `occurred_at`;
  - o `healthcheck`: sai com 0 no 200 e com 1 no 503 e sem listener;
  - o `Consumer`, com um canal falso: cada desfecho incrementa o seu `outcome`, o `dead_letter` incrementa `rejected_publications_total` com o `reason`, e o `dead_letter` cujo publish falha conta `requeued` e não conta rejeição;
  - o HTTP: `route` é o template do Gin, e uma rota inexistente vira `unmatched`;
  - o log, com um handler `slog` sobre um buffer em `debug`: uma Direct message com Address, `external_id`, `content` e um erro do Provider com texto conhecidos, e um request com `Authorization`, `Idempotency-Key` e `external_id` no caminho, não deixam nenhum desses valores na saída, e toda linha leva `cmd` e `version`;
  - o nível da linha do request: 2xx em `debug`, 4xx em `info`, 5xx em `error` com o `error`, salvo num panic, que tem a linha `panic` ao lado.
- O teste de integração do adapter Postgres do histórico prova que:
  - um `Record` repetido com o mesmo lote não incrementa `deliveries_total` nem `attempts_total` de novo;
  - um `Record` com `failed` sobre uma Delivery já `sent` não conta;
  - `retrying` → `sending` conta um `sending`, e `sending` → `sending` com Attempt nova não conta;
  - `delivery_latency_seconds` observa `started_at` + `duration_ms` − `occurred_at` na transição para `sent`;
  - um `Record` que falha não conta nada.
- `make ci` passa, e o job `integration` só passa com `api` e `worker` `healthy`.
