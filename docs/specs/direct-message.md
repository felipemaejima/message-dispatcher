# Spec: direct-message

Status: implementada

Quarta das 12 specs do v2, depois de [`channels`](channels.md). Ela entrega o pipeline Publication → Delivery → Attempt e fecha o primeiro corte ponta a ponta: uma Direct message pela API → RabbitMQ → worker → Provider → histórico, com Project, chave e Channel reais. Ela traz:
- o envelope v2 da Publication e a sua validação, igual na API e no worker;
- `POST /v1/direct-messages` e o port `Publisher`, com publisher confirms;
- o port `Consumer` v2, com desfecho por mensagem e a dead-letter;
- o handler da Direct message no worker, com o cache de Channels ligado e o `Send` recebendo a Delivery;
- o histórico (`publications`, `deliveries`, `attempts`, `rejected_publications`), com partição diária, o job de partições e a retenção;
- a consulta do histórico pela API;
- a remoção do v1.

Quem usa: o sistema integrado, que publica com uma Project key `publish` ou `admin` (pela API ou direto na fila) e acompanha o que publicou, e quem gere o Project com `manage`, que consulta o histórico. Quem opera a instância dimensiona o disco pela retenção.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Publication**, **Direct message**, **Delivery**, **Attempt**, **Recipient**, **Address**, **Channel**, **Provider**). Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Contrato da mensagem na fila v2: uma mensagem para n Channels](https://github.com/felipemaejima/message-dispatcher/issues/12#issuecomment-8103531761), com o [ADR 0001](../adr/0001-multi-project-tenancy.md) e o [ADR 0003](../adr/0003-project-configured-channels.md);
- [Modelo de domínio: receptor, grupo, template e Flow](https://github.com/felipemaejima/message-dispatcher/issues/10#issuecomment-8101426770);
- [Garantias de entrega: retry, DLQ, idempotência e falha parcial](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529) e [Execução de Flow e fan-out de grupos grandes](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248), com o [ADR 0004](../adr/0004-application-owned-retry.md);
- [Modelo do histórico e auditoria](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380), com o [ADR 0005](../adr/0005-outcome-history.md), e a [pesquisa de histórico em Postgres](https://github.com/felipemaejima/message-dispatcher/blob/research/historico-postgres-alto-volume/docs/research/historico-postgres-alto-volume.md);
- [Templates: renderização, variáveis e variantes por Channel](https://github.com/felipemaejima/message-dispatcher/issues/15#issuecomment-8121902503), para a checagem do conteúdo contra o Provider;
- [Topologia: API e worker juntos ou separados, e framework](https://github.com/felipemaejima/message-dispatcher/issues/11) e [Deploy: Compose em prod e Kubernetes opcional](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185);
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [Contrato de telemetria: logs, métricas, tracing e health de API e worker](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e a [resolução de `channels`](https://github.com/felipemaejima/message-dispatcher/issues/30#issuecomment-8128800807).

## Primeiro ticket: o corte ponta a ponta

O épico abre com um ticket que, sozinho, leva uma Direct message da API ao histórico. Ele troca o v1 pelo v2 de uma vez, porque o `work` consome uma fila só e a `main` nunca fica sem entrega:
- o envelope v2 e a validação da Direct message em `internal/domain`;
- `POST /v1/direct-messages`, o `Publisher` RabbitMQ e a declaração da topologia (fila e dead-letter) em `serve` e `work`;
- a pasta `internal/providers/brokers/rabbitmq/` e o `Consumer` v2;
- o handler da Direct message, com o cache de Channels, a checagem de conteúdo, o `Send` novo do Resend e do `fake` e a classificação do erro;
- a migration do histórico, a criação de partições no boot do `work` e a gravação em duas transações;
- a janela de `occurred_at`, que precisa da `HISTORY_RETENTION_DAYS`;
- a remoção do v1 (código, `RESEND_API_KEY`/`EMAIL_FROM`, `payload.json` antigo);
- o teste ponta a ponta pelo `fake` no job `integration`.

Ficam para os tickets seguintes do épico: `rejected_publications` e a sua listagem, o `DROP` da retenção, as rotas de consulta do histórico e as docs que dependem delas. Até a consulta chegar, o teste ponta a ponta lê o histórico direto no Postgres.

## Publication: o envelope v2

Uma fila, um objeto JSON, com os campos no nível de cima ([Contrato da fila v2](https://github.com/felipemaejima/message-dispatcher/issues/12#issuecomment-8103531761)). A Direct message na fila:

```json
{"version": 2, "type": "direct_message", "project": "acme",
 "id": "0f8e…", "occurred_at": "2026-12-27T14:03:00.123456Z",
 "content": {"resend": {"subject": "Oi", "html": "<p>…</p>"}},
 "to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}}]}
```

| Campo | Regra |
|---|---|
| `version` | `2`. Ausente ou outro valor: dead-letter `unsupported_version`. Um campo opcional novo não muda a versão |
| `type` | `direct_message` nesta spec. `event` é o [Event de `flows`](flows.md#event) |
| `project` | slug de um Project existente |
| `id` | UUID, diferente do UUID nulo (`00000000-…`), que em `rejected_publications` quer dizer "sem id" |
| `occurred_at` | RFC 3339, dentro da [janela](#janela-de-occurred_at) |
| `content` | objeto indexado pelo nome do Channel, com pelo menos 1 Channel. Cada valor é um objeto, opaco para o core e checado contra o Provider no worker |
| `to` | de 1 a 1.000 Recipients |

- **Recipient**: tem `external_id`, `addresses` ou os dois. O `external_id` vai até 255 caracteres, sem caractere de controle, e não é `.` nem `..`. As chaves de `addresses` seguem a regra de `address_label` de [`channels`](channels.md#channel) (`^[a-z][a-z0-9_]{0,63}$`), e cada valor é uma string não vazia, sem caractere de controle. `attributes` é um objeto opcional, sem NUL (`\u0000`) em chave ou string e sem número acima de 100 dígitos escrito por extenso (o [teto dos números](recipients-groups.md#teto-dos-números)) e sem array ou objeto, em qualquer profundidade, acima de 1.000 elementos ou chaves (o [teto de elementos](templates.md#teto-de-elementos)), e os números do envelope são lidos com todos os dígitos, sem passar por `float64`. `save` é booleano e exige `external_id`.
- **O mesmo `external_id` duas vezes no `to`** recusa a Publication inteira.
- **Chaves de `content`**: seguem a regra de nome de Channel de [`channels`](channels.md#channel) (`^[a-z0-9-]{1,64}$`), pela mesma função de `internal/domain`. **Desvio**: o [Contrato da fila v2](https://github.com/felipemaejima/message-dispatcher/issues/12#issuecomment-8103531761) dava `^[a-z0-9][a-z0-9_-]{0,63}$`, mas a spec `channels`, posterior, fixou o nome do Channel em outra regra. Com duas regras, um Channel `-x` seria criável e nunca roteável, e uma chave `a_b` passaria sem poder existir como Channel.
- **Tamanho**: até 1 MiB por Publication serializada. Acima disso, dead-letter `too_large`.
- **Campo desconhecido**: ignorado na fila. Na API, responde 400 (`foundation`).
- **Uma função só**: a validação estrutural fica em `internal/domain`, chamada pela API e pelo worker. Ela devolve todos os erros de uma vez, na forma `{field, rule}` de `foundation`.
- **Regras dos erros**: `required` (campo obrigatório ausente ou `null`; Address vazio ou `null`; Recipient sem `external_id` nem `addresses`), `type` (tipo JSON errado, em qualquer campo: `project`, `id` ou `occurred_at` que não é string, Address que não é string; também `null` num campo opcional do Recipient), `pattern` (`project`, chave de `content`, rótulo de Address), `uuid` (`id`), `rfc3339` (`occurred_at`), `min` e `max` (`content` vazio; `to` vazio ou acima de 1.000; `external_id` vazio ou acima de 255 caracteres), `control` (`external_id` ou Address com caractere de controle, que o `text` do Postgres nem aceita no caso do NUL), `unique` (o segundo `external_id` repetido), `dot` (`external_id` igual a `.` ou `..`, que não teriam `Location` alcançável no cadastro), `nul` (`to[i].attributes` com NUL em alguma chave ou string, que o `jsonb` não guarda), `range` (`to[i].attributes` com número acima de 100 dígitos por extenso), `too_many_items` (array ou objeto de `to[i].attributes` acima de 1.000 elementos ou chaves, com o caminho do primeiro: `to[i].attributes.tags`; só quando `nul` e `range` passam) e `external_id` (`save: true` sem `external_id`). O `field` é o caminho JSON (`to[3].addresses.email`). Na API, o `project` divergente da chave dá `{"field": "project", "rule": "eq"}`, junto com os demais.
- **`occurred_at` em microssegundos**: é a precisão do `timestamptz`. O valor é truncado para microssegundos ao ler, na fila e na consulta, para que a chave de deduplicação e o `?occurred_at=` casem com o que o Postgres guarda.

### Interino até `recipients-groups`

Encerrado: o cadastro de Recipients, a busca do `external_id`, a precedência do Address inline e o `save` estão em [`recipients-groups`](recipients-groups.md#worker-a-direct-message-com-o-cadastro).

### Identidade da Delivery

- **Id**: UUID v5 (SHA-1) com um namespace constante de `internal/domain`, sobre `project`, `id` da Publication, id do Flow (vazio na Direct message), identidade do Recipient e nome do Channel, unidos por `\x00`. Nenhum desses campos aceita caractere de controle, então a junção é inequívoca.
- **Identidade do Recipient**: `e:` + `external_id`, ou `p:` + a posição no `to` (base 0) quando ele só tem Addresses. O prefixo impede que o `external_id` `"3"` colida com a posição 3.
- **Chave no histórico**: (`id`, `occurred_at`). Duas Publications com o mesmo `id` e `occurred_at` diferentes geram os mesmos ids de Delivery, então toda busca por Delivery usa os dois campos.

## API: `POST /v1/direct-messages`

Só Project key `publish` ou `admin`, com as regras gerais de [`foundation`](foundation.md#api-regras-gerais) e o middleware de [`tenancy`](tenancy.md#middleware-de-autenticação).

- **Body**: a Direct message sem `version`, `id`, `occurred_at` e `type`. Um campo desconhecido dentro de um Recipient também responde 400; o objeto de cada Channel em `content` é opaco, conferido só no worker. O `project` é opcional, e um valor diferente do da chave responde 400. `id`, `occurred_at`, `version` ou `type` no body respondem 400, como campo desconhecido.
- **Carimbo**: a API põe `version: 2`, `type: "direct_message"`, o `project` da chave, um UUID v4 novo em `id` e `occurred_at` = agora em UTC, truncado para microssegundos e escrito com largura fixa, sempre 6 casas de fração (`2026-12-27T14:03:00.120000Z`), para que um replay do [`Idempotency-Key`](delivery-guarantees.md#fluxo-na-api) pese o mesmo que o carimbo candidato. A resposta e o `Location` usam o RFC 3339 sem os zeros finais, o mesmo instante. Depois valida com a função de `internal/domain` e publica exatamente esse objeto.
- **Tamanho depois do carimbo**: se o objeto carimbado passar de 1 MiB, responde 413. Assim um body de quase 1 MiB não é aceito pela API e mandado para a dead-letter pelo worker.
- **Sem pré-checagem de Channel**: a API não confere se os Channels existem nem o conteúdo. A configuração pode mudar entre aceitar e entregar, e isso é do worker.
- **Resposta**: `202 {"id", "occurred_at"}` com `Location: /v1/publications/{id}?occurred_at=…` (URL-escaped). O GET pode responder 404 até o worker consumir a Publication.
- **Falha ao publicar** (broker fora, confirm negativo, mensagem sem rota, timeout de 5 s no confirm): 503 `unavailable`, como na [rota de webhook](delivery-reports.md#rota-de-webhook): é uma dependência fora, e repetir depois resolve. O `detail` diz só que o broker não tomou a Publication e que é para repetir depois; a causa fica no log. O cliente pode repetir: com o [`Idempotency-Key`](delivery-guarantees.md#idempotency-key), a repetição republica o mesmo `id`; sem ele, pode duplicar, e o README avisa.

| Caso | Status | `type` |
|---|---|---|
| forma, validação estrutural, `project` divergente, `id`/`occurred_at`/`version`/`type` no body | 400 | `validation` |
| chave sem escopo `publish` | 403 | `forbidden` |
| body acima de 1 MiB, ou objeto carimbado acima de 1 MiB | 413 | `payload-too-large` |
| falha ao publicar | 503 | `unavailable` |

## Broker

### Topologia

- `serve` e `work` declaram a mesma topologia ao subir, pela mesma função do adapter, de forma idempotente:
  - `MESSAGES_QUEUE`, quorum, com `x-dead-letter-exchange: ""` e `x-dead-letter-routing-key: <MESSAGES_QUEUE>.dead`, e o delayed retry e o `delivery-limit` explícito da [Topologia de `delivery-guarantees`](delivery-guarantees.md#topologia);
  - `<MESSAGES_QUEUE>.bulk`, com os mesmos argumentos, da [Fila `bulk` de `flows`](flows.md#fila-bulk);
  - `<MESSAGES_QUEUE>.dead`, quorum, sem consumidor, a dead-letter das duas.
- Um poison que estoura o `delivery-limit` vai para a `.dead` pelo próprio broker.
- **Argumentos mudam a fila**: o RabbitMQ recusa redeclarar uma fila com argumentos diferentes. Um volume de dev com a fila declarada por `foundation` precisa de `docker compose down -v`, como `foundation` já previa. Não há release antes da `v2.0.0`.
- **Pasta**: `internal/providers/consumers/rabbitmq/` vira `internal/providers/brokers/rabbitmq/`, com `Consumer` e `Publisher`, como decidido em [Topologia](https://github.com/felipemaejima/message-dispatcher/issues/11).
- **Conexão**: uma por processo, aberta no boot. Sem broker no boot, o processo não sobe, e o `restart: unless-stopped` tenta de novo.
  - **`serve`**: se a conexão cair, o publish seguinte reabre a conexão antes de publicar. Enquanto o broker não volta, `POST /v1/direct-messages` responde 503, e o resto da API segue de pé. O [`/health`](telemetry.md#health) de `telemetry` mostra o broker como falho.
  - **`work`**: se a conexão cair, o consumo para e os handlers seguem o caminho do SIGTERM (terminam as chamadas em andamento e gravam a segunda transação), sem ack possível: o broker devolve as mensagens à fila. Depois o processo loga `error` e sai com 1, e o Compose o sobe de novo. `// ponytail: work sai e o restart reconecta; reconectar no adapter se o restart pesar.`

### Port `Publisher`

```go
type Publisher interface {
	Publish(ctx context.Context, queue domain.Queue, body []byte) error
}
```

- **Fila de destino**: `domain.QueueDefault` ou `domain.QueueBulk`, que o adapter traduz para `MESSAGES_QUEUE` e `<MESSAGES_QUEUE>.bulk` ([Fila `bulk`](flows.md#port-publisher)). A API publica a Direct message em `QueueDefault`.

- `mandatory` + publisher confirms. Volta erro se a mensagem não tem rota (`basic.return`), se o confirm é negativo ou se o `ctx` expira.
- `content-type: application/json` e entrega persistente.
- Usado pela API nesta spec. O `flow_batch` de `flows` usa o mesmo port.
- A segunda implementação é a de Redis Streams, de [`redis-broker`](redis-broker.md#port-publisher): `XADD <stream> NOMKSTREAM * body <json>`, escolhida por `BROKER=redis`.

### Port `Consumer` v2

```go
type Consumer interface {
	Consume(ctx context.Context, handler func(ctx context.Context, body []byte) domain.Outcome) error
}
```

`domain.Outcome` é um destes desfechos:

| Desfecho | RabbitMQ |
|---|---|
| `ack` | `basic.ack` |
| `retry(causa)` | o de [Desfechos do handler em `delivery-guarantees`](delivery-guarantees.md#port-consumer): `retry(attempt, n)`, `retry(rate_limit)` ou `retry(postgres)` |
| `requeue` | `basic.nack` com requeue, que no RabbitMQ 4.3+ não conta no `delivery-count`, e que sob o delayed retry espera pelo menos o `min_delay` (2 min) |
| `dead_letter(reason)` | publica o corpo em `<MESSAGES_QUEUE>.dead` com o header `x-dispatcher-reason`, espera o confirm e dá `basic.ack` na original |

- **Por que republicar**: o [dead-lettering do broker](https://www.rabbitmq.com/docs/dlx) (`basic.reject` sem requeue) só acrescenta os seus próprios headers (`x-death`, `x-first-death-reason`). Para o motivo viajar com a mensagem, o mecanismo escolhido é o adapter publicar na `.dead` e só depois confirmar a original. Se o publish falhar, a original volta por `basic.nack` com requeue.
- **Concorrência**: o adapter roda até `prefetch` handlers ao mesmo tempo, uma goroutine por mensagem, com `basic.qos` igual. O `prefetch` é uma constante, **400**, calibrada no S1 pela [calibração do `prefetch`](benchmark.md#calibração-do-prefetch-e-do-semáforo) ([registro](../benchmarks/2026-12-29-s1-prefetch.md)). O ack é por mensagem, sem `multiple`. Desde [`flows`](flows.md#port-consumer), o adapter consome também a `bulk`, num canal próprio com o mesmo `prefetch`, então uma réplica segura até o dobro.
- **`requeue` ficou só para a sobra do SIGTERM**: a pane de Postgres devolve `retry(postgres)`.
- **SIGTERM**: o `ctx` cancelado faz o adapter cancelar o consumo das duas filas (`basic.cancel`) e esperar os handlers em andamento. O `Consume` retorna quando o último desfecho foi aplicado.

### Motivos de dead-letter

Enum fechado em `internal/domain`, o mesmo valor no header `x-dispatcher-reason`, na coluna `reason` de `rejected_publications` e no rótulo de métrica de `telemetry`:

| `reason` | Quando |
|---|---|
| `malformed` | o corpo não é um objeto JSON |
| `too_large` | acima de 1 MiB, só num `type` `direct_message` ou `event`: o worker lê o `type` primeiro, e o `flow_batch` de `flows` não tem teto ([`too_large` por tipo](flows.md#too_large-por-tipo)). Um corpo que não é objeto JSON continua `malformed` |
| `unsupported_version` | `version` ausente ou diferente de 2 |
| `unknown_type` | `type` ausente ou fora dos tratados pelo worker, de qualquer tamanho: acima de 1 MiB, um `type` desconhecido é `unknown_type`, não `too_large` |
| `invalid` | a validação estrutural falhou; os erros vão no `detail` |
| `unknown_project` | o `project` não existe |
| `out_of_window` | `occurred_at` fora da janela |
| `postgres_error` | o Postgres recusou os dados num dos handlers do worker (uma constraint violada, uma partição ausente): um erro que não é pane e que toda reentrega encontraria de novo ([Pausa por pane de Postgres](delivery-guarantees.md#erro-de-dados-postgres_error)). Nunca ganha linha na tabela `rejected_publications`, porque gravá-la também tocaria o Postgres, mas conta na métrica |
| `delivery_limit` | só no Redis: a entrada foi entregue mais de 20 vezes, por quedas do worker, e o adapter a manda para a `.dead` sem chamar o handler ([`redis-broker`](redis-broker.md#reclaim-e-poison)). Nunca ganha linha na tabela `rejected_publications`, mas conta na métrica. No RabbitMQ, o poison é do broker, com `x-death` `delivery_limit`, e não passa pelo enum |

## Worker: o handler da Direct message

O `work` ganha nesta spec o `pgxpool` e o cache de Channels de [`channels`](channels.md#cache-de-channels-do-worker), e passa a exigir `DATABASE_URL` e `CREDENTIALS_KEY`. Ele lê também `HISTORY_RETENTION_DAYS`, com padrão. O `serve` passa a exigir `RABBITMQ_BROKER_URL`, só com `BROKER=rabbitmq` (o padrão) desde [`redis-broker`](redis-broker.md#escolha-do-broker), que com `BROKER=redis` exige a `REDIS_URL`, e os dois leem `MESSAGES_QUEUE` (padrão `messages`). Sem uma variável obrigatória, o processo não sobe e lista as que faltam, como em `foundation`.

### Ordem

1. **Validação** com a função de `internal/domain`. Falhou: `dead_letter`.
2. **Project**: a existência é conferida por Publication. Um Project encontrado fica num conjunto em memória sem expiração, um só para os handlers da Direct message, do Event e do `flow_batch`, porque no v2 Project não é apagado. Não encontrado: `dead_letter(unknown_project)`, sem cache negativo.
3. **Janela** de `occurred_at`. Fora: `dead_letter(out_of_window)`.

Toda rejeição dos passos 1 a 3 passa antes pelo registro em `rejected_publications`: o handler lê o `project` do corpo, se ele é uma string, e confere se o Project existe. Se existe, grava a rejeição pelo `Reject`. Em `malformed` e `too_large`, o envelope não é lido, e não há registro. Um `Reject` que falha devolve `retry(postgres)` numa pane, ou `dead_letter(postgres_error)` se o Postgres recusou os dados. Uma reentrega depois de um `Reject` gravado pode gravar uma segunda linha, porque a tabela não deduplica. `// ponytail: rejeição repetida na reentrega; chave de deduplicação se incomodar.`
4. **Estado atual**: uma query lê, por (`id`, `occurred_at`), as Deliveries da Publication que já existem. As finais (`sent`, `failed`, `skipped`) são puladas. Se todas são finais, o handler devolve `ack` sem escrever nada.
   - **4a. `save`**: se a Publication ainda não tem nenhuma Delivery gravada, os Recipients do `to` com `save` vão para o cadastro num upsert só (ver [`recipients-groups`](recipients-groups.md#worker-a-direct-message-com-o-cadastro)). Com Delivery já gravada, o passo é pulado. O passo 1 já recusa um número de `attributes` acima do [teto](recipients-groups.md#teto-dos-números). Um resultado de merge acima do [teto de elementos](templates.md#teto-de-elementos) desfaz o `save` e rejeita a Publication como no passo 1, com o `field` `to[i].attributes` do Recipient, mais o caminho da violação (`to[2].attributes.tags`); uma recusa do jsonb que ainda escapasse rejeita a Publication como no passo 1 (`dead_letter(invalid)`, com o registro), e uma pane de Postgres devolve `retry(postgres)`.
5. **Channels**: o cache resolve os nomes das chaves de `content` numa query só para os que faltam.
   - **5a. Recipients**: uma query lê do cadastro os Addresses dos `external_id` do `to` sem Address inline no rótulo de algum Channel resolvido no passo 5. Se todos têm, não há query.
6. **Primeiro toque**, por Recipient × Channel, para cada Delivery ainda não final. O Recipient e o seu Address seguem a [tabela de `recipients-groups`](recipients-groups.md#worker-a-direct-message-com-o-cadastro): o Address inline no rótulo do Channel, senão o cadastrado nesse rótulo, senão `skipped` com `missing_address` ou `recipient_not_found`. O `missing_address` vale só quando o Provider do Channel exige o Address: com `AddressOptional` declarado ([`channels`](channels.md#fields-o-que-o-provider-declara)), a Delivery segue com o Address vazio e a coluna `address` nula ([`discord`](discord.md#address-opcional)). O `recipient_not_found` não muda: sem Recipient não há a quem entregar. As demais linhas:

| Situação | Delivery | Attempt |
|---|---|---|
| Channel inexistente, com credencial ilegível, ou com Provider fora do registro | `failed`, `channel_not_configured` | nenhuma |
| conteúdo recusado pela checagem do Provider | `failed`, `invalid_content` | nenhuma |
| sem Address no rótulo do Channel, pela tabela de `recipients-groups`, num Provider que exige o Address | `skipped`, `missing_address` ou `recipient_not_found` | nenhuma |
| `sending` ou `retrying` achada na reentrega com o máximo de Attempts do Provider atual do Channel ou mais (8 por padrão, ver [Máximo de Attempts](delivery-guarantees.md#máximo-de-attempts)) | `failed`, `attempts_exhausted` | nenhuma |
| as demais | `sending` | uma nova, `sending` |

7. **Reserva**, da [ordem de `delivery-guarantees`](delivery-guarantees.md#reserva-antes-da-primeira-transação): num Channel com `rate_limit`, as Deliveries que ganhariam Attempt reservam um token cada, na ordem do `to`. A que esperaria mais de 5 s e as seguintes do Channel ficam adiadas: não ganham Attempt nesta volta, a nova não ganha linha e a existente fica como está.
8. **Primeira transação**: a linha de `publications` (`ON CONFLICT DO NOTHING`), as Deliveries do primeiro toque que não foram adiadas e as Attempts `sending`, numa transação só. Se ela falha, as reservas são canceladas, e o desfecho é `retry(postgres)`, ou `dead_letter(postgres_error)` num erro de dados.
9. **Envio**: uma goroutine por Channel. Cada uma chama o `Send` das suas Deliveries em sequência, cada um depois do horário da sua reserva e com uma vaga do [semáforo do Channel](delivery-guarantees.md#semáforo-por-channel). **Desvio**: o `sync.WaitGroup.Go` da stdlib no lugar do `errgroup`, porque as goroutines não devolvem erro (cada desfecho vai para a sua Attempt) e não há o que cancelar.
10. **Segunda transação**: o desfecho de cada Attempt e o `status`/`reason` de cada Delivery.
11. **Desfecho**: `ack`, `retry(attempt, n)` se alguma Delivery foi para `retrying`, ou `retry(rate_limit)` se nenhuma foi e alguma foi adiada, pela [precedência](delivery-guarantees.md#port-consumer).

- Uma pane de Postgres em qualquer passo devolve `retry(postgres)`, que pausa o consumo até o Postgres responder, e qualquer outra falha dele, `dead_letter(postgres_error)` (ver [Pausa por pane de Postgres](delivery-guarantees.md#pausa-por-pane-de-postgres)).
- **O lote é a Publication**: duas transações por Publication, e o prefetch dá a concorrência entre elas. Commits concorrentes já se agrupam no flush do WAL. `// ponytail: uma transação por Publication; juntar Publications num commit se o S1 acusar o Postgres.` O [S1 e o S2](benchmark.md#constantes-e-atalhos-que-o-benchmark-decide) decidem: o S1 ([calibração](../benchmarks/2026-12-29-s1-prefetch.md)) e o [gate](../benchmarks/2026-12-29-s2.md) mostram o flush do WAL como o recurso perto da saturação, mas o gate passa.
- **Duas réplicas com a mesma Publication** (uma republicação concorrente) podem enviar em dobro. É a janela aceita pela [pesquisa](https://github.com/felipemaejima/message-dispatcher/blob/research/historico-postgres-alto-volume/docs/research/historico-postgres-alto-volume.md), e a chave de idempotência do Provider é a camada extra.

### Checagem do conteúdo

Roda uma vez por Channel da Publication, contra o `Fields().Content` do Provider atual do Channel ([`channels`](channels.md#fields-o-que-o-provider-declara)):
- campo não declarado, campo `required` ausente ou vazio, ou valor que não é string: `invalid_content` em todas as Deliveries daquele Channel. Os outros Channels seguem. A checagem declarativa (campo não declarado `unknown`, obrigatório ausente ou vazio `required`) é a mesma função que `domain.CompileContent` usa no cadastro do Template ([`templates`](templates.md#campos-declarados));
- um campo `line` tem CR e LF removidos antes do `Send`, o mesmo tratamento que `templates` dá depois de renderizar. Assim o Provider nunca recebe quebra de linha num campo de uma linha.

### Attempts

O máximo de Attempts, o status `retrying` e a volta com atraso são de [Retry por Delivery em `delivery-guarantees`](delivery-guarantees.md#retry-por-delivery). A Attempt que ficou em `sending` por crash conta para o máximo, e a Delivery em `sending` reenviada na reentrega é a janela de duplicata do [ADR 0004](../adr/0004-application-owned-retry.md).

### Classificação do `Send`

O `Send` de [`channels`](channels.md#send) troca a `domain.Message` do v1 pela Delivery e passa a devolver o id da mensagem no Provider:

```go
Send(ctx context.Context, channel domain.ChannelConfig, delivery domain.OutboundDelivery) (providerMessageID string, err error)
```

- `domain.OutboundDelivery` leva o id da Delivery, o `Ref` (a [referência opaca](delivery-reports.md#referência-opaca-da-delivery) que o Provider ecoa nos Delivery reports), o Address e o conteúdo do Channel (`map[string]string`).
- Um erro do tipo `*domain.ProviderError` traz a classe (`permanent`, `transient` ou `rate_limited`), o status HTTP e o código do Provider, cada um separado, e a mensagem. Qualquer outro erro conta como `transient`.

| Classe | Attempt | Delivery |
|---|---|---|
| sem erro | `succeeded`, com o id do Provider (`null` se ele não deu um) | `sent` |
| `permanent` | `permanent` | `failed`, `provider_rejected` |
| `transient` ou `rate_limited`, com Attempts restantes | `transient` ou `rate_limited` | `retrying`, sem `reason` ([Status e classificação](delivery-guarantees.md#status-e-classificação)) |
| `transient` ou `rate_limited`, na última Attempt | `transient` ou `rate_limited` | `failed`, `attempts_exhausted` |

- **Resend**: 429 é `rate_limited`, 409 (outra chamada em andamento com o mesmo `Idempotency-Key`, que ainda pode dar certo) é `transient`, os outros 4xx (inclusive 401/403 de chave errada) são `permanent`, e 5xx, erro de rede e timeout são `transient`. Como todo `transient`, o 409 deixa a Delivery em `retrying`, e a volta acha a outra chamada concluída. Um 2xx aceitou o e-mail: sem `id` na resposta, ou com um corpo ilegível, a Attempt é `succeeded` com `provider_message_id` nulo. O id da Delivery vai no header `Idempotency-Key` do Resend, como camada extra contra a duplicata da reentrega. O adapter chama a API HTTP do Resend (`POST /emails`) com `net/http`, sem o SDK `resend-go`, que sai do `go.mod`: o SDK devolve os 4xx e 5xx como o mesmo erro de texto, sem o status. O `code` da Attempt é o `name` do erro do Resend.
- **`fake`**: o erro sorteado por `error_rate` é `transient`. O id devolvido é um UUID novo.
- **SIGTERM**: as chamadas ao Provider em andamento terminam dentro do timeout do adapter (15 s no Resend), num contexto que não herda o cancelamento do consumo. Nenhuma chamada nova começa, e a segunda transação grava o que houve.

### SIGTERM no `work`

1. Para de consumir.
2. Cada handler deixa de chamar o Provider, espera as chamadas em andamento e grava a segunda transação.
3. A Publication em que toda Delivery ficou final recebe `ack`. O resto volta por `requeue`, que espera pelo menos 2 min, ou por `retry(attempt, n)` se alguma Delivery foi para `retrying`.
4. Depois do último desfecho, o adapter espera **1 s** antes de fechar o channel, para o broker aplicar os últimos `nack` sem contá-los no `delivery-count` (ver a [Pausa](delivery-guarantees.md#pausa-por-pane-de-postgres), que faz o mesmo).
5. O `work` sai dentro dos 30 s de `stop_grace_period`.

As Deliveries que já tinham Attempt `sending` gravada e não chegaram a ser chamadas ficam em `sending` e são reenviadas na reentrega, gastando uma das Attempts. **Desvio**: o [Deploy](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185) diz que o que volta por nack não gasta Attempt. Aqui a Attempt foi gravada para a Publication inteira antes do envio, como pede o [ADR 0004](../adr/0004-application-owned-retry.md), e desfazê-la exigiria apagar linhas do histórico. O custo só aparece numa Publication com muitas Deliveries num Channel, interrompida no meio. `// ponytail: Attempt gravada para a Publication inteira antes do envio; gravar por trecho se o desligamento no meio de Publications grandes pesar.`

### Janela de `occurred_at`

O worker aceita `agora − HISTORY_RETENTION_DAYS ≤ occurred_at ≤ agora + 7 dias`, com os 7 dias numa constante. Fora disso não há partição, e o insert derrubaria a Publication em laço. O premake vai um dia além da janela (`hoje + 8`, ver o [job](#job-de-partições-e-retenção)).

## Histórico

Como no [ADR 0005](../adr/0005-outcome-history.md): desfechos, não conteúdo, e o estado avança no lugar, só para a frente. A API não edita nem apaga, e só a retenção remove.

### Migration `003_history.sql`

Quatro tabelas particionadas por `RANGE` diário, sem partição `DEFAULT` e sem FK entre elas:

| Tabela | Partição | Colunas | Chave e índices |
|---|---|---|---|
| `publications` | `occurred_at` | `project`, `id` uuid, `occurred_at`, `type`, `recipient_count`, `received_at` | PK (`project`, `id`, `occurred_at`) |
| `deliveries` | `occurred_at` da Publication | `id` uuid, `occurred_at`, `project`, `publication_id`, `channel`, `recipient_external_id` nulo, `address` nulo, `status`, `reason` nulo, `attempt_count`, `created_at`, `updated_at` | PK (`id`, `occurred_at`); (`project`, `publication_id`); (`project`, `recipient_external_id`, `occurred_at`); (`project`, `occurred_at`) |
| `attempts` | `occurred_at` da Publication | `delivery_id`, `occurred_at`, `number`, `started_at`, `duration_ms` nulo, `result`, `provider`, `provider_message_id` nulo, `http_status` nulo, `provider_code` nulo, `error` nulo | PK (`delivery_id`, `number`, `occurred_at`) |
| `rejected_publications` | `received_at` | `id` bigint identity, `project`, `received_at`, `publication_id` nulo, `reason`, `detail` jsonb nulo | PK (`id`, `received_at`); (`project`, `received_at`) |

- **`status`** tem `check` com os cinco valores do [Modelo do histórico](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380) (`sending`, `retrying`, `sent`, `failed`, `skipped`), já com o `retrying` de `delivery-guarantees`. O `reason` é texto sem `check`, porque cada spec acrescenta os seus. O enum fica em `internal/domain`.
- **Sem índice em `status`**, para que o `UPDATE` no lugar seja HOT.
- **`address`** guarda o valor usado no envio. É nulo quando a Delivery foi pulada ou falhou antes de ter Address.
- **`error`** guarda a mensagem do Provider truncada em 1 KiB. O corpo cru da resposta não é guardado.
- **`rejected_publications`** é particionada por `received_at`, não por `occurred_at`, porque um `occurred_at` ausente ou fora da janela é justamente um dos motivos de rejeição.
- **Colunas de outras specs**: [`flows`](flows.md#migrations) acrescenta o Flow e a versão do Template em `deliveries` e cria a tabela de Flow runs. [`delivery-reports`](delivery-reports.md#migration-011_delivery_reportssql) acrescenta `delivered_at`/`bounced_at`/`complained_at`/`rejected_at`. Todas entram por migration aditiva.
- **Dias em UTC**: os limites de partição são dias UTC, criados com `FOR VALUES FROM ('2026-12-27 00:00+00') TO ('2026-12-28 00:00+00')`, com nome `<tabela>_pYYYYMMDD`.

### O que cada Publication grava

- **`publications`**: uma linha por Publication aceita, com `type`, `recipient_count` e `received_at`. Sem `content` nem `to`.
- **`deliveries`**: a linha nasce no primeiro toque. Não há `pending` gravado.
- **`attempts`**: o `number` é o `attempt_count` da Delivery depois do incremento. O `started_at` é o início da chamada ao Provider: a primeira transação grava provisoriamente a hora dela, e a segunda o corrige para a hora tomada logo antes do `Send`, depois das esperas do rate limit do Channel e do semáforo. O `duration_ms` é só o do `Send`, medido a partir desse `started_at`, e a segunda transação o grava junto do desfecho. Uma Attempt cuja segunda transação não aconteceu (SIGTERM antes do `Send`, pane de Postgres, crash) fica com o `started_at` provisório, e a que ficou em `sending` por crash fica assim para sempre.
- **`rejected_publications`**: só nas rejeições decididas pelo worker e só quando o `project` existe. Leva o `id` se ele veio, o `reason` e, em `invalid`, os erros `{field, rule}` em `detail`, sem o corpo. O `field` ecoa as chaves do corpo, e o adapter tira dele o NUL, que o `jsonb` recusa: sem isso, o `Reject` falharia e a Publication voltaria à fila para sempre. O poison, decidido pelo broker, fica fora.

### Port do histórico

Em `internal/ports`, implementado em `internal/providers/postgres/`, com o fake em memória dos testes unitários como segunda implementação:

```go
type History interface {
	Deliveries(ctx context.Context, project string, occurredAt time.Time, ids []uuid.UUID) (map[uuid.UUID]domain.DeliveryState, error)
	Record(ctx context.Context, batch domain.HistoryBatch) error
	Reject(ctx context.Context, rejection domain.RejectedPublication) error
}
```

- `Deliveries` é a leitura do passo 4. `Record` grava numa transação a Publication (se vier), as Deliveries e as Attempts do lote, e serve às duas transações do handler. `Reject` grava a linha de `rejected_publications`.
- **Estado final nunca muda**: o `Record` só altera uma Delivery que ainda não está em `sent`, `failed` ou `skipped`, e só altera uma Attempt ainda em `sending`. Assim, duas réplicas com a mesma Publication não trocam um `sent` por `failed`. A linha que a guarda descarta não conta nas métricas.
- **UUIDs**: o `uuid.UUID` do pacote `uuid` da stdlib (Go 1.27), o mesmo `[16]byte` no core, nos ports e no adapter, sem dependência nova e sem tipo próprio. O v4 vem de `uuid.New()`. O v5 do [Id da Delivery](#identidade-da-delivery) não existe na stdlib (ela traz só v4 e v7): é uma função de `internal/domain` de poucas linhas sobre `crypto/sha1`, que devolve um `uuid.UUID` com os bits de versão e variante da RFC 9562. O adapter o converte para o `uuid` do Postgres, e nenhum tipo do `pgx` atravessa o port.
- O `Record` grava as linhas de cada tabela numa instrução só, `INSERT … SELECT FROM unnest(…)` com `ON CONFLICT`, porque o `COPY` não aceita `ON CONFLICT`. O que o sqlc não expressa fica em `pgx` à mão no mesmo adapter, como `foundation` prevê.
- A leitura da API usa um port à parte, só de leitura, com uma função por rota de [Consulta](#consulta-pela-api).
- O adapter também é o lugar das métricas de histórico, contadas depois do commit: ver [Histórico](telemetry.md#histórico) em `telemetry`.

### Job de partições e retenção

Roda dentro de todo `work`, no boot e a cada hora, sob advisory lock ([Topologia](https://github.com/felipemaejima/message-dispatcher/issues/11)), menos o `DELETE` das `Idempotency-Key`s vencidas, que o tick roda depois de soltá-lo:

- **No boot**, antes de consumir, com `pg_advisory_lock` (bloqueante): a réplica que chega depois espera a primeira terminar. Se a criação de partições falhar no boot, inclusive por desistir no `lock_timeout`, o `work` não sobe.
- **A cada hora**, com `pg_try_advisory_lock`: se outra réplica tem o lock, pula o tick.
- **Cria** as partições de cada tabela do dia UTC `hoje − HISTORY_RETENTION_DAYS` até `hoje + 8`, com `CREATE TABLE IF NOT EXISTS … PARTITION OF`. Numa instância nova, isso cobre toda a janela aceita. O dia além dos 7 da janela existe porque o tick é horário: logo depois da meia-noite UTC, `agora + 7 dias` já cai no dia `hoje + 7` do dia novo, e sem o dia a mais ele ficaria até uma hora sem partição, com o `Record` falhando em laço.
- **Apaga** com `DROP TABLE` as partições de dias anteriores a `hoje − HISTORY_RETENTION_DAYS`. A partição do dia que contém o limite inferior da janela fica.
- **Cria antes de apagar**, no boot e no tick: o mesmo job, que só muda na forma de pegar o lock e em que só o tick apaga, em lotes e depois de soltar o lock, as `Idempotency-Key`s vencidas ([`delivery-guarantees`](delivery-guarantees.md#port-e-limpeza)).
- O `CREATE` e o `DROP` rodam com `lock_timeout` de 5 s, cada partição na sua transação. Uma consulta longa que segure a tabela pai faz o job desistir, sem travar os inserts atrás dele: ele para naquela rodada (sem apagar, se desistiu de criar), loga `warn`, e o tick seguinte tenta de novo. Outra falha do tick vira log `error`, e o `work` segue.
- **Desvio**: "se o job falhar no boot, o `work` não sobe" vale só para a criação. A desistência do `DROP` no `lock_timeout` não derruba o `work`, nem no boot: as partições da janela já existem, o que sobra é disco, e o tick seguinte apaga. Sem partição o insert falharia, por isso a criação continua barrando o boot.
- Uma linha de log `info` por tick que criou ou apagou algo, com as contagens.
- Sem `ANALYZE` das tabelas pai: as consultas desta spec podam por `project` e período. `// ponytail: sem ANALYZE do pai; rodar ANALYZE ONLY no job se um plano ruim aparecer.`

### `HISTORY_RETENTION_DAYS`

- Inteiro ≥ 1, padrão **30** quando ausente. Um valor inválido faz o `work` não subir. É da instância, não do Project, porque o `DROP` diário corta todos os Projects de uma vez.
- Vale para as quatro tabelas desta spec e para as que `flows` acrescentar. O `audit_log` fica fora.
- O README traz a conta do disco: ~35–50 GB/dia a 1.000 Deliveries/s, ~1–1,5 TB no padrão de 30 dias.

## Consulta pela API

Todas sob `/v1`, com o cursor e o formato de página de [`foundation`](foundation.md#paginação), sempre no Project da chave. Os escopos são os do [Modelo do histórico](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380): `publish` lê pelo id, mas não varre o histórico.

| Rota | Escopo | Resposta |
|---|---|---|
| `GET /publications/{id}` | `publish`, `manage` | a Publication e as contagens de Deliveries |
| `GET /publications/{id}/deliveries` | `publish`, `manage` | página das Deliveries da Publication, por `id` asc |
| `GET /deliveries/{id}` | `publish`, `manage` | a Delivery, com as Attempts inline |
| `GET /deliveries` | `manage` | página de Deliveries, por (`occurred_at`, `id`) desc |
| `GET /rejected-publications` | `publish`, `manage` | página de rejeições, por (`received_at`, `id`) desc |

- **`occurred_at` opcional** nas três rotas por id. Com ele, a busca poda as partições. Sem ele, se o `id` existe com mais de um `occurred_at` no Project, a resposta é 409 `ambiguous-id`, com a extensão `candidates` (a lista dos `occurred_at`, em ordem crescente). Um `occurred_at` fora do RFC 3339 responde 400 `validation`. O mesmo vale para `GET /deliveries/{id}`, porque o id da Delivery deriva do `id` da Publication.
- **404**: inexistente, em outro Project, ou ainda não consumida pelo worker, e também um `id` que não é UUID, que não nomeia nada. Em `GET /publications/{id}/deliveries`, o 404 e o 409 são os da Publication: uma Publication que não existe não dá página vazia. A doc avisa que o histórico é eventual.
- **Publication**: `{id, type, occurred_at, received_at, recipient_count, delivery_counts: [{status, reason, count}]}`. As contagens são calculadas sob demanda. `// ponytail: contagem sob demanda; contadores agregados se o S9 pesar.` O [S9](benchmark.md#s8-e-s9) mede: numa Publication de 2M Deliveries, o `GET` leva 141,2 ms de p50 e 171,9 ms de p99, num seq scan paralelo da partição do dia que cresce com as Deliveries da Publication. É relatório, sem regra própria, e o atalho fica ([registro do S9](../benchmarks/2026-12-30-s9.md)).
- **Delivery**: `{id, publication_id, occurred_at, channel, recipient: {external_id}, address, status, reason, created_at, updated_at}`, mais o objeto `reports` de [`delivery-reports`](delivery-reports.md#consulta). Em `GET /deliveries/{id}`, mais `attempts: [{number, started_at, duration_ms, result, provider, provider_message_id, http_status, provider_code, error}]`, por `number`, `[]` numa Delivery sem Attempt.
- **`null`**: o que a coluna guarda como nulo vem `null` no JSON, nunca omitido: `reason` (inclusive na contagem), `recipient.external_id`, `address` e, na Attempt, `provider_message_id`, `http_status`, `provider_code` e `error`. O `duration_ms` é `null` enquanto a Attempt está `sending`.
- **`address` e o escopo**: em `GET /publications/{id}/deliveries` e `GET /deliveries/{id}`, o `address` vem `null` para uma chave que não cobre `manage` (a `publish`), mesmo quando a coluna tem valor: a Delivery pode guardar o Address do cadastro, que a `publish` não lê ([`recipients-groups`](recipients-groups.md#worker-a-direct-message-com-o-cadastro)). Vale também para o Address inline. A `manage` e a `admin` veem o valor. O `reason` continua visível, e com ele a diferença entre `recipient_not_found` e `missing_address`, aceita na mesma spec. O `error` da Attempt também continua visível, com o texto do Provider, que pode repetir o Address: [aceito na mesma spec](recipients-groups.md#worker-a-direct-message-com-o-cadastro).
- **`GET /deliveries`**: `from` obrigatório, `to` com padrão "agora", ambos sobre `occurred_at` (`from` ≤ `occurred_at` < `to`, em RFC 3339, como em `GET /audit-log`), e os filtros `status`, `reason`, `channel`, `recipient` (`external_id`) e `publication` (id). Os filtros filtram dentro de (`project`, período), por igualdade, e um valor que nada guarda dá página vazia. Um `publication` que não é UUID, ou um filtro com o caractere NUL ou UTF-8 inválido, que o `text` do Postgres nem aceita, responde 400 `validation`. O item é o da Delivery, sem as Attempts. Não há busca pelo valor do Address. O filtro `flow` (a `key` do Flow) é o de [`flows`](flows.md#consulta).
- **`GET /rejected-publications`**: `from` obrigatório e `to`, sobre `received_at` (`from` ≤ `received_at` < `to`, em RFC 3339, como em `GET /audit-log`), sem outros filtros. Item: `{id, received_at, publication_id, reason, errors}`. `publication_id` é `null` quando o `id` não veio, e `errors` é `null` fora de `invalid`. O port só de leitura é o `ports.HistoryReader`, e "`publish`, `manage`" vale para qualquer Project key (o `admin` cobre os dois).
- Sem `from` onde ele é obrigatório: 400.

## Remoção do v1

Corte seco, no primeiro ticket:
- saem `domain.Notification`, `domain.Message`, o `Dispatcher` e o caminho `{"channel":"resend"}`. Uma mensagem v1 na fila não tem `version` e cai na dead-letter com `unsupported_version`;
- o `work` deixa de ler `RESEND_API_KEY` e `EMAIL_FROM`, que saem do `cmd/main.go` e do `.env.example`;
- `payload.json` passa a ser uma Direct message v2 na forma da fila, para quem publica direto;
- a publicação de dev pelo management dá lugar à API (`curl` no README).

O teste de integração do Resend continua enviando um e-mail real e passa a montar a `ChannelConfig` a partir de `RESEND_API_KEY`, `RESEND_TEST_FROM` e `RESEND_TEST_TO`, lidas do ambiente só por ele. Sem `RESEND_API_KEY`, ele pula, e o CI nunca o roda. O destinatário deixa de estar fixo no código.

## Compose e CI

- **`compose.yml`**: o `worker` recebe `DATABASE_URL`, `CREDENTIALS_KEY: ${CREDENTIALS_KEY:?}`, `CREDENTIALS_KEY_PREVIOUS: ${CREDENTIALS_KEY_PREVIOUS:-}` e `HISTORY_RETENTION_DAYS: ${HISTORY_RETENTION_DAYS:-}` (vazia vale o padrão), e perde `RESEND_API_KEY` e `EMAIL_FROM`. `api` e `worker` recebem `MESSAGES_QUEUE`, e o `api` também `RABBITMQ_BROKER_URL`, com a mesma URL montada do `worker`, porque o `serve` passa a exigi-la. Os dois esperam o `rabbitmq` `healthy`, com `required: false` para que o RabbitMQ gerenciado (`--scale rabbitmq=0`) siga funcionando. Desde [`redis-broker`](redis-broker.md#compose), o serviço, a URL e esse `depends_on` moram no `compose.rabbitmq.yml`, sem `required: false`: o broker gerenciado não lê arquivo de broker. O `rotate-credentials` não lê o broker.
- **`Makefile`**: o `make test-integration` passa `API_URL=http://api:8080` ao teste ponta a ponta, a `api` do `make up` na rede do Compose.
- **Job `integration`**: ganha o teste ponta a ponta. Ele cria uma Instance key pela mesma função do `instance-key create`, contra o `DATABASE_URL`, e segue pela API real: Project, Project key `admin`, Channel `fake`, `POST /v1/direct-messages` com dois Recipients (um com Address no rótulo do Channel, outro só com Address em outro rótulo) e espera até as Deliveries ficarem `sent` e `skipped`. Ganha também os testes do adapter Postgres do histórico e do adapter RabbitMQ (confirm, `mandatory`, dead-letter com o header).

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: os paths de `POST /direct-messages` e das cinco rotas de consulta, com `security` `bearer`.
- **`docs/api/problems.md`** ganha `ambiguous-id` (409): o `id` existe com mais de um `occurred_at`, e a extensão `candidates` lista os valores para repetir a consulta com `?occurred_at=`.

## Log

Os campos, os níveis e o que nunca entra em log são de [`telemetry`](telemetry.md#log). Nesta spec:
- nunca entram em log: Address, `external_id`, `attributes`, `content`, o corpo da Publication e o texto do erro do Provider;
- a dead-letter loga `warn` com o `reason` e, quando existem, `project` e `publication_id`, salvo a `postgres_error`, cujo log é o `error` `postgres failed`, com o erro;
- a pane de Postgres e a conexão do broker perdida logam `error`.

## `.env.example`

| Variável | Uso |
|---|---|
| `HISTORY_RETENTION_DAYS` | dias de histórico (padrão `30`). O comentário traz a conta de disco |

Saem `RESEND_API_KEY` e `EMAIL_FROM`. As variáveis do teste do Resend (`RESEND_API_KEY`, `RESEND_TEST_FROM`, `RESEND_TEST_TO`) aparecem comentadas num bloco "só `make test-integration`".

## Docs que mudam junto

- **`README.md`**: "Como funciona" passa a ser o pipeline v2 (API ou fila → worker → Provider → histórico); como publicar uma Direct message por `curl` e direto na fila (`payload.json`); o envelope e os motivos de dead-letter; a consulta do histórico e o 404 enquanto o worker não consumiu; a retenção e a conta de disco; o aviso de que, sem `Idempotency-Key`, repetir um POST pode duplicar; a estrutura de pastas com `brokers/`; saem o v1 e o management como meio de publicar.
- **`AGENTS.md`**: a regra **Hexagonal** troca `internal/providers/consumers/` por `internal/providers/brokers/`.
- **`docs/specs/channels.md`**:
  - a seção `Send` passa a ter a assinatura nova, e a nota "Nesta spec, o segundo parâmetro continua sendo a `domain.Message`" vira referência a esta spec;
  - a seção "Fluxo v1 até `direct-message`" vira uma linha dizendo que o v1 saiu aqui;
  - em `.env.example`, sai a linha "`RESEND_API_KEY` e `EMAIL_FROM` continuam até `direct-message`".
- **`docs/specs/foundation.md`**:
  - a seção "Fluxo v1 até `direct-message`" vira uma linha dizendo que o v1 saiu aqui, e a dead-letter e o SIGTERM do `work` apontam para cá;
  - o item "Publicar em dev" passa a apontar para a API;
  - na tabela do `.env.example`, sai a linha de `RESEND_API_KEY`/`EMAIL_FROM`.
- **`payload.json`**, **`.env.example`**, **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.

## Fora desta spec

Fora do v2: guardar o conteúdo ou o payload, busca pelo valor do Address, retenção por Project, reprocessar a dead-letter pela API e tracing.

## Critérios de aceite

- No `make up`, com Project, Project key `publish` e um Channel `fake`, `POST /v1/direct-messages` responde 202 com `id`, `occurred_at` e `Location`, e em poucos segundos o `GET` do `Location` mostra as Deliveries `sent`.
- Com um Channel `resend` e uma `api_key` válida, a mesma Direct message chega por e-mail, e a Attempt guarda o id da mensagem no Resend.
- Um `content` com um Channel `nao-existe` e outro `fake` termina com uma Delivery `failed`/`channel_not_configured` e outra `sent`.
- Uma mensagem v1 publicada direto na fila cai em `<MESSAGES_QUEUE>.dead` com `x-dispatcher-reason: unsupported_version`, e o worker segue consumindo.
- Republicar na fila uma Direct message já entregue (mesmo `project`, `id` e `occurred_at`) não chama o Provider de novo.
- Os testes unitários provam, com os fakes em memória:
  - a validação estrutural: `version`, `type`, a regra `type` para o tipo JSON errado de cada campo, `to` vazio ou acima de 1.000, `external_id` repetido, acima de 255 ou com caractere de controle, `save` sem `external_id`, chave de `content` fora da regra de Channel, rótulo de Address fora da regra, array ou objeto de `attributes` acima de 1.000 elementos ou chaves (`too_many_items`, com o caminho);
  - na API: 400 com `id`, `occurred_at` ou `project` divergente no body, `to: []` com a regra `min` e `to` ausente com `required`, 403 para `manage`, 413 do objeto carimbado acima de 1 MiB, e o objeto publicado igual ao validado;
  - o id da Delivery: igual para a mesma entrada, diferente entre `external_id` `"3"` e a posição 3, e diferente entre Channels;
  - os desfechos do handler: `dead_letter` para cada motivo, `ack` sem escrita quando tudo é final, `retry(postgres)` numa pane de Postgres e numa pane no `Reject`, `dead_letter(postgres_error)` num erro de dados, e a linha de `rejected_publications` só quando o Project existe;
  - o primeiro toque: `channel_not_configured`, `invalid_content` (campo desconhecido, obrigatório ausente, valor não string), `missing_address`, `recipient_not_found` para o Recipient só com `external_id` (não cadastrado, desde [`recipients-groups`](recipients-groups.md#worker-a-direct-message-com-o-cadastro)), e CR/LF removidos de um campo `line`;
  - a classificação: `permanent` vira `provider_rejected`, `transient` e `rate_limited` viram `retrying` com Attempts restantes e `attempts_exhausted` na última, e um erro qualquer conta como `transient`; no Resend, 409 é `transient` e um 2xx sem `id` é sucesso;
  - a reentrega: Delivery final pulada, `sending` ou `retrying` abaixo do máximo de Attempts reenviada com a Attempt seguinte, `sending` ou `retrying` com o máximo de Attempts do Provider atual do Channel (8 por padrão) vira `attempts_exhausted`;
  - a janela de `occurred_at` nos dois limites;
  - a consulta: 409 com `candidates` para `id` com dois `occurred_at`, 404 de outro Project, 403 para `publish` em `GET /v1/deliveries`, 400 sem `from`.
- O teste de integração do adapter Postgres prova que a reentrega com a mesma chave não duplica linha, que um `Record` com `failed` não sobrescreve uma Delivery já `sent`, que as duas transações gravam a árvore inteira ou nada, que o job cria as partições da janela e o dia seguinte a ela e apaga só as anteriores, que ele desiste de criar e de apagar no `lock_timeout` e o tick seguinte conclui, e que um `occurred_at` sem partição faz o `Record` falhar sem gravar nada.
- O teste de integração do adapter RabbitMQ prova que publicar com `mandatory` numa fila inexistente volta erro, e que o `dead_letter` chega à `.dead` com o header.
- `make ci` passa, inclusive o `sqlc generate` sem diff e o drift do OpenAPI com as rotas novas.
