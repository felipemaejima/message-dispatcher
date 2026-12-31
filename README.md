# message-dispatcher

Um **processador de filas extensível** escrito em Go para despachar mensagens por múltiplos serviços de comunicação.

A ideia central do projeto é a **plugabilidade**: tanto o broker de filas quanto os serviços de disparo são implementações intercambiáveis. Novos brokers (Kafka, SQS, etc.) e novos serviços de disparo (WhatsApp, SMS, Slack, etc.) podem ser adicionados sem alterar o núcleo da aplicação.

Atualmente implementados:
- **Broker (Publisher e Consumer):** RabbitMQ e Redis Streams (ver [Escolha do broker](#escolha-do-broker))
- **Notifier (Provider de disparo):** Resend (e-mail), Discord (webhook de canal) e `fake` (sem rede, para dev e benchmark)

---

## Como funciona

```
[ sistema integrado ] --POST /v1/direct-messages--> [ api ] --publish (confirm)--> [ RabbitMQ: messages ]
                      \----------- direto na fila (payload.json) ----------------/          |
                                                                                           v
[ histórico (Postgres) ] <--duas transações-- [ worker ] --Send--> [ Provider do Channel (Resend, Discord, fake) ]
```

1. O sistema integrado publica uma **Direct message**: pela API, com uma Project key
   `publish` ou `admin`, ou direto na fila `MESSAGES_QUEUE`, no envelope v2.
2. O `work` consome a fila, valida a Publication com a mesma função da API e confere o
   Project e a janela de `occurred_at`. O que ele recusa vai para `<MESSAGES_QUEUE>.dead`.
3. Cada Recipient × Channel de `content` é uma **Delivery**. O worker resolve os Channels do
   Project (cache de 30 s), confere o conteúdo contra o Provider e grava as Deliveries e as
   Attempts `sending` numa transação.
4. Uma goroutine por Channel chama o `Send` do Provider, e a segunda transação grava o
   desfecho de cada Attempt e de cada Delivery. Só então a mensagem leva `ack`.

---

## Estrutura do projeto

O projeto segue a **Arquitetura Hexagonal (Ports & Adapters)**: o domínio e a lógica de aplicação são completamente isolados das implementações externas. Novos brokers ou serviços de disparo são adicionados apenas criando um novo provider — sem alterar nada no núcleo.

```
message-dispatcher/
├── compose.yml                             # Prod: Postgres, migrate, api e worker pela imagem publicada, sem broker
├── compose.rabbitmq.yml                    # Broker RabbitMQ (BROKER=rabbitmq): o serviço e o BROKER e a URL de api e worker
├── compose.redis.yml                       # Broker Redis (BROKER=redis): o serviço e o BROKER e a URL de api e worker
├── compose.dev.yml                         # Overlay de dev: build do fonte, portas no localhost, Provider fake
├── compose.rabbitmq.dev.yml                # Overlay de dev do RabbitMQ: o management no localhost
├── Dockerfile                              # Imagem distroless do binário
├── .github/                                # CI (jobs check e integration), release e Dependabot
├── Makefile                                # Comandos de desenvolvimento
├── sqlc.yaml                               # Config do sqlc (queries -> Go em postgres/db/)
├── cmd/
│   ├── main.go                             # Entrypoint: subcomandos, config e fiação
│   └── main_test.go
├── docs/
│   └── api/
│       ├── openapi.yaml                    # Contrato da API, escrito à mão e embutido no binário
│       └── problems.md                     # Os type dos erros (Problem Details)
├── internal/
│   ├── application/
│   │   ├── channel_cache.go                # Cache de Channels do worker: 30 s por réplica, uma query por miss, bucket e semáforo
│   │   ├── channels.go                     # Cria, altera e apaga (com a linha de auditoria), lê e lista os Channels
│   │   ├── delivery_reports.go             # Handler do delivery_report no worker: grava o report na Delivery
│   │   ├── direct_messages.go              # Handler da Direct message no worker: Deliveries, envio e histórico; despacho por type
│   │   ├── events.go                       # Handler do Event no worker: save, Publication, Flows, lotes e Flow runs
│   │   ├── flow_batches.go                 # Handler do lote de um Flow no worker: Flow, versão, Recipients, renderização e envio
│   │   ├── flows.go                        # Cria, altera e apaga (com a linha de auditoria), lê e lista os Flows
│   │   ├── groups.go                       # Cria e apaga Groups, adiciona e remove membros em lote (com a linha de auditoria), lê e lista
│   │   ├── instance_keys.go                # Cria, lista e revoga Instance keys
│   │   ├── project_keys.go                 # Emite, lista e revoga Project keys (com a linha de auditoria)
│   │   ├── projects.go                     # Cria (com a linha de auditoria) e lista os Projects
│   │   ├── recipients.go                   # Cadastra, altera por Merge Patch e apaga (com a linha de auditoria), lê e lista os Recipients
│   │   ├── template_cache.go               # Cache de versões compiladas, por Channel e Provider, que o handler do lote usa
│   │   └── templates.go                    # Cria, versiona e apaga (soft delete) os Templates, compilando cada conteúdo
│   ├── domain/
│   │   ├── audit.go                        # Entrada e item da auditoria, e o ator de uma escrita
│   │   ├── channel.go                      # Channel e as regras de name e address_label
│   │   ├── delivery.go                     # Id da Delivery (UUID v5), status, motivos, Attempt, desfecho e erro do Provider
│   │   ├── field_errors.go                 # Erros de entrada por campo, a configuração recusada e o recurso em uso
│   │   ├── flow.go                         # Flow, o PATCH dele e a regra do nome de um Event
│   │   ├── group.go                        # Group, o teto de membros por chamada e os membros que a auditoria guarda
│   │   ├── history.go                      # Publication com as contagens e Delivery, como a API as lê
│   │   ├── key.go                          # Formato, hash, prefix e escopo das chaves
│   │   ├── project.go                      # Project e a regra do slug
│   │   ├── provider.go                     # Campos que um Provider declara, a checagem declarativa e a do conteúdo
│   │   ├── publication.go                  # Envelope v2, validação da Direct message e motivos de dead-letter
│   │   ├── recipient.go                    # Recipient do cadastro, o MergePatch (RFC 7396) e as regras de external_id e de Address
│   │   ├── report.go                       # Referência opaca da Delivery, tipos de Delivery report e validação do delivery_report
│   │   └── template.go                     # Versão de Template, o schema required, a compilação, os dados e a renderização
│   ├── ports/
│   │   ├── audit_log.go                    # Interface: leitura da auditoria
│   │   ├── channels.go                     # Interface: persistência dos Channels
│   │   ├── consumer.go                     # Interface: consumo da fila, com o desfecho por mensagem
│   │   ├── flows.go                        # Interface: persistência dos Flows, com o Template e os Groups travados
│   │   ├── groups.go                       # Interface: persistência dos Groups e dos membros, e os external_ids sem Recipient
│   │   ├── history.go                      # Interfaces: gravação e leitura do histórico, e o id ambíguo
│   │   ├── keys.go                         # Interface: persistência das chaves
│   │   ├── notifier.go                     # Interface: Provider de disparo
│   │   ├── projects.go                     # Interface: persistência dos Projects
│   │   ├── publisher.go                    # Interface: publicação na fila, com confirm
│   │   ├── recipients.go                   # Interface: persistência dos Recipients, com o merge sob o lock da linha
│   │   ├── templates.go                    # Interface: persistência dos Templates e das versões
│   │   └── portstest/                      # Fakes em memória dos ports, para os testes unitários
│   └── providers/
│       ├── http/                           # A API (Gin), subcomando serve
│       ├── telemetry/                      # Porta interna de serve e work: /metrics e /health
│       ├── brokers/
│       │   ├── metrics/                    # As métricas do Consumer e o rótulo de cada desfecho, os mesmos nos dois brokers
│       │   ├── rabbitmq/
│       │   │   ├── broker.go               # Publisher e Consumer RabbitMQ, e a topologia (fila e .dead)
│       │   │   └── broker_integration_test.go
│       │   └── redis/
│       │       ├── broker.go               # Publisher e Consumer Redis Streams, a topologia (os dois streams e o grupo), o mover do atraso, o reclaim e o poison
│       │       └── broker_integration_test.go
│       ├── notifiers/
│       │   ├── discord/
│       │   │   └── notifier.go             # Implementação: Discord (webhook de canal)
│       │   ├── fake/
│       │   │   └── notifier.go             # Implementação: fake, sem rede (FAKE_PROVIDER_ENABLED)
│       │   └── resend/
│       │       ├── notifier.go             # Implementação: Resend (e-mail)
│       │       └── notifier_integration_test.go
│       └── postgres/
│           ├── migrate.go                  # Subcomando migrate (goose)
│           ├── audit.go                    # Escrita + linha de audit_log numa transação; leitura da auditoria
│           ├── channels.go                 # Implementação do port de Channels e a rotação das credenciais
│           ├── credentials.go              # Cifragem AES-256-GCM das credenciais de Channel
│           ├── flows.go                    # Implementação do port de Flows, com o Template e os Groups sob key share
│           ├── groups.go                   # Implementação do port de Groups, com os membros sob o lock do Group e dos Recipients
│           ├── history.go                  # Implementação do port do histórico e o job de partições e retenção
│           ├── history_reader.go           # Leituras do histórico: por id e a listagem por período
│           ├── keys.go                     # Pool (pgxpool) e implementação do port de chaves
│           ├── projects.go                 # Implementação do port de Projects
│           ├── recipients.go               # Implementação do port de Recipients
│           ├── templates.go                # Implementação do port de Templates: versões numeradas na transação
│           ├── migrations/                 # Migrations SQL embutidas no binário
│           ├── queries/                    # Queries SQL que o sqlc lê
│           └── db/                         # Código gerado pelo sqlc (commitado, não edite)
├── .env.example
├── payload.json                            # Direct message v2 na forma da fila, para publicar direto
├── go.mod
└── go.sum
```

### Camadas

| Camada | Responsabilidade |
|---|---|
| `domain` | Entidades e regras de negócio puras, sem dependências externas |
| `ports` | Interfaces (contratos) que brokers, notifiers e a persistência implementam |
| `application` | Orquestra os casos de uso: a gestão pela API e o handler da Direct message no worker |
| `providers` | Implementações concretas dos ports (RabbitMQ, Resend, etc.) e a API HTTP |

---

## Tecnologias

| Tecnologia | Uso |
|---|---|
| [Go](https://golang.org) | Linguagem principal |
| [RabbitMQ (amqp091-go)](https://github.com/rabbitmq/amqp091-go) | Broker (Publisher e Consumer) |
| [Redis Streams (go-redis)](https://github.com/redis/go-redis) | Broker alternativo (Publisher e Consumer) |
| [Resend](https://resend.com/docs/api-reference/emails/send-email) | Provider de e-mail, pela API HTTP com `net/http` |
| [pgx](https://github.com/jackc/pgx), [goose](https://github.com/pressly/goose) e [sqlc](https://sqlc.dev) | Driver e pool do Postgres, migrations e queries tipadas |
| [Gin](https://github.com/gin-gonic/gin) | API HTTP |
| [x/time/rate](https://pkg.go.dev/golang.org/x/time/rate) | Token bucket do rate limit por Channel no worker |
| [Prometheus (client_golang)](https://github.com/prometheus/client_golang) | `/metrics` da porta de telemetria |

---

## Como executar

**Primeira vez?** O [Getting started](docs/getting-started.md) leva do zero a uma mensagem
entregue em dez minutos, com a imagem publicada e um webhook do Discord. Esta seção é a
referência de quem já conhece o projeto.

### Pré-requisitos

- [Docker](https://docs.docker.com/get-docker/) com Compose, Docker Engine 25 ou mais novo (o `start_interval` dos healthchecks)
- `make` (`sudo apt install make`)
- Para entregar de verdade, um Provider: um webhook de canal do **Discord** (sai em um minuto) ou uma conta no [Resend](https://resend.com) com domínio verificado. O dev funciona com o Provider `fake`, sem nenhum dos dois

Não é necessário ter Go instalado: o toolchain roda em container.

### 1. Clone o repositório

```bash
git clone https://github.com/felipemaejima/message-dispatcher.git
cd message-dispatcher
```

### 2. Configure as variáveis de ambiente

```bash
cp .env.example .env
```

O `.env` do exemplo já serve para o dev: o `make up` usa as senhas `app`, a imagem `dev` e a
`CREDENTIALS_KEY` de dev quando o `.env` as deixa vazias. Valores vão sem aspas: o
`--env-file` do Docker as manteria no valor. A credencial do Resend não vai no `.env`: cada
Project a cadastra no seu Channel, pela API.

### 3. Suba o ambiente

```bash
make up
```

O `make up` empilha `compose.yml`, `compose.<BROKER>.yml`, `compose.dev.yml` e, se existir,
`compose.<BROKER>.dev.yml`, constrói a imagem do fonte e espera o Postgres, o broker, a `api`
e o `worker` `healthy` e o `migrate` concluído (ver [Telemetria](#telemetria)).
Mudou código, rode de novo: não há hot reload.

#### Escolha do broker

O broker é o `BROKER` do `.env`: `rabbitmq` (padrão) ou `redis`. É a única coisa a mexer.
Cada broker mora num arquivo Compose próprio, e só o do escolhido é lido:

| Arquivo | O quê |
|---|---|
| `compose.yml` | `postgres`, `migrate`, `api` e `worker`, sem broker |
| `compose.rabbitmq.yml` | o serviço `rabbitmq` e, em `api` e `worker`, `BROKER: rabbitmq` e a `RABBITMQ_BROKER_URL` montada com a `RABBITMQ_PASSWORD` |
| `compose.redis.yml` | o serviço `redis` (`redis:8.4`, AOF com `appendfsync always`, `noeviction`, volume `redis-data`) e, em `api` e `worker`, `BROKER: redis` e a `REDIS_URL` montada com a `REDIS_PASSWORD` |
| `compose.rabbitmq.dev.yml` | só no `make up`: o management do RabbitMQ no localhost |

- O `.env.example` traz pronta a linha `COMPOSE_FILE=compose.yml:compose.${BROKER}.yml`: o
  `docker compose` a lê do `.env` e carrega o arquivo do broker escolhido. O `Makefile` passa
  os arquivos com `-f`, que vence o `COMPOSE_FILE`, e `BROKER=redis make up` troca o broker
  pelo shell.
- Só a senha do broker escolhido é cobrada: com `redis`, a `REDIS_PASSWORD`, e nada do
  RabbitMQ; com `rabbitmq`, o inverso. O `make up` usa `app` nas duas.
- O arquivo do broker fixa o `BROKER` de `api` e `worker`: o binário nunca roda com um broker
  diferente do serviço que subiu.
- No Redis, cada fila é um stream: `MESSAGES_QUEUE` e `<MESSAGES_QUEUE>.bulk`, cada um com o
  consumer group `dispatcher`, que `serve` e `work` criam ao subir (a partir do ID `0`, então
  o que foi publicado antes também é lido). O publish é um `XADD … NOMKSTREAM`: com
  `appendfsync always`, o Redis só responde depois do fsync, e um stream que não existe é erro.
- No Redis, o `work` lê os dois streams com `XREADGROUP`, como consumer de nome igual ao
  hostname (no Compose, o id do container), até 400 handlers por stream. O `ack` apaga a
  entrada (`XACKDEL`), então o stream só guarda o que não foi lido ou está em mãos, e quem
  publica direto não precisa de trim. A mensagem devolvida (retry, adiamento, pane de
  Postgres, sobra do SIGTERM) vai para o sorted set `<stream>.delayed`
  (`<MESSAGES_QUEUE>.delayed` ou `<MESSAGES_QUEUE>.bulk.delayed`), com o horário da volta, e
  cada `work` a devolve ao stream de origem a cada 1 s, também durante a pausa; uma volta que
  falha é tentada no segundo seguinte e loga `warn` `delayed messages not moved`, com `queue` e
  `error`. A dead-letter
  é o stream `<MESSAGES_QUEUE>.dead`, com os campos `body` e `reason`. Na saída limpa, o `work`
  sai do grupo (`XGROUP DELCONSUMER`). Um erro do Redis na leitura, no heartbeat ou num
  desfecho faz o `work` sair com 1, e o Compose o sobe de novo.
- **Reclaim** ([spec](docs/specs/redis-broker.md#reclaim-e-poison)): a cada 20 s, o `work`
  renova (`XCLAIM … JUSTID`) as mensagens que tem em mãos, por mais que o handler demore, e a
  leitura leva `CLAIM 60000`: uma mensagem parada há 60 s no PEL de qualquer consumer, porque a
  réplica dela caiu, vai para quem ler primeiro. Uma réplica que cai tem as mensagens entregues
  de novo em cerca de 60 s. Um handler que fica 60 s sem heartbeat (travado ou sem rede) pode
  ter a mensagem tomada e processada duas vezes.
- **Poison**: o claim traz quantas vezes a mensagem já foi entregue, e só uma queda soma (o
  retry e o adiamento voltam como entrada nova). Acima de 20 entregas, o `work` a manda para a
  `.dead` com `reason` `delivery_limit`, sem processá-la, e loga `warn` `publication dead-lettered`
  com `reason` e `queue`.

No RabbitMQ, o `serve` e o `work` declaram a topologia ao subir: a fila `MESSAGES_QUEUE`, a
`<MESSAGES_QUEUE>.bulk`, com os mesmos argumentos, e a `<MESSAGES_QUEUE>.dead`, a dead-letter
das duas, todas quorum queues. O `work` cria antes as partições do histórico e fica aguardando
mensagens nas duas filas. Para publicar, veja [Events](#events) e [Direct messages](#direct-messages). `make logs`
mostra o `worker` consumindo.

**Duas filas, sem prioridade** ([ADR 0004](docs/adr/0004-application-owned-retry.md)): o
volumoso anda na `bulk`, para que uma Direct message urgente não espere atrás dos
lotes de um Group grande. Vão para a `bulk` os lotes de páginas de Group de um Flow (ver
[Events](#events)) e os `delivery_report` da [rota de webhook](#delivery-reports-do-resend); o Event, o lote do `to` dele, a Direct message e quem publica direto no
broker ficam na normal. Ninguém escolhe a fila: não há campo na API nem no payload. O `work` consome as duas
em paralelo, cada uma com o seu `prefetch` (400), então uma réplica segura até 800 mensagens;
com uma fila vazia, a outra fica com toda a capacidade. Retry e adiamento valem por fila: a
mensagem devolvida volta para a fila de onde veio, com o atraso dela, e a dead-letter é uma só.
Uma pane de Postgres numa fila pausa as duas. A profundidade de cada uma está em [Backlog e poison](#backlog-e-poison).

O binário tem um subcomando por papel (`dispatcher serve`, `dispatcher work`,
`dispatcher migrate`, `dispatcher instance-key`, `dispatcher rotate-credentials`, `dispatcher healthcheck`); sem subcomando, imprime o uso e sai com 2. A config vem só do ambiente: faltando variável
obrigatória, o boot falha listando todas. O log sai em JSON no stdout (`slog`), sem o corpo da mensagem (ver [Logs](#logs)).
No SIGTERM, o `work` para de consumir, termina as chamadas ao Provider em andamento, grava o
desfecho e sai dentro dos 30 s do Compose (ver [Direct messages](#direct-messages)).

#### O que muda entre os brokers

- **Durabilidade**: com `appendfsync always`, o `XADD` só responde depois do fsync, como o
  confirm da quorum queue. A replicação do Redis é assíncrona e fica fora do v2.
- **Backlog em memória**: o Redis guarda na RAM todo stream e sorted set, e o AOF é uma cópia
  em disco. Com `noeviction` e sem `maxmemory`, o backlog cresce até a memória do host. O
  `data` repetido em cada lote de um Group de 1M, que pode dar cerca de 1 GB, vai inteiro para
  a RAM.
- **Atraso**: todo `nack` espera 2 min nos dois brokers, e o retry de uma Delivery espera
  2, 4, …, 14 min nos dois. No RabbitMQ, um adiamento depois de retries espera pelo
  `delivery-count` da mensagem; no Redis, que não tem esse contador, não espera mais que 2 min.
- **Crash**: o RabbitMQ devolve a mensagem quando a conexão fecha. O Redis a devolve em cerca
  de 60 s, pelo reclaim.
- **Poison**: o RabbitMQ conta retries e quedas no `delivery-count`. O Redis conta só quedas.
  Nos dois, acima de 20 a mensagem vai para a `.dead` com `delivery_limit`: no RabbitMQ pelo
  broker, contada pelo `rabbitmq_prometheus`; no Redis pelo `work`, contada em
  `dispatcher_rejected_publications_total`.

### Instance key

Numa instância nova, o primeiro passo depois de subir é criar a **Instance key**, a
credencial de quem opera (cria Projects e emite Project keys):

```bash
make instance-key ARGS=create                                 # dev
docker compose run --rm migrate instance-key create           # prod
```

A chave (`mdi_` + 43 caracteres) sai sozinha numa linha do stdout e **não volta a
aparecer**: o banco guarda só o SHA-256 dela e os 12 primeiros caracteres (`prefix`).
O aviso vai para o stderr, então `key=$(make -s instance-key ARGS=create 2>/dev/null)`
pega só a chave.

| Uso | Saída |
|---|---|
| `instance-key create` | a chave, sozinha numa linha do stdout; o aviso no stderr |
| `instance-key list` | uma linha por chave, ativas e revogadas: `id`, `prefix`, `created_at` e `revoked_at` (vazio se ativa), separados por tab, datas em RFC 3339 UTC |
| `instance-key revoke <id>` | nada, sai com 0, também para uma chave já revogada (o `revoked_at` original fica). Id inexistente sai com 1 e uma mensagem no stderr |

Uso inválido imprime o uso e sai com 2. Não há expiração: para trocar a chave, crie
a nova e revogue a velha. Revogar a última é permitido: a CLI cria outra. O
`instance-key` só precisa do `DATABASE_URL`, não loga a chave e não entra na auditoria.
Pelo `make`, qualquer falha sai com 2 (é o `make` que sai); os códigos acima são os do
comando direto. O serviço `migrate` é só o veículo: tem a imagem, o `DATABASE_URL` e a
dependência do Postgres, e o comando dado no `run` substitui o `migrate`.

### API

O `serve` escuta em `:8080` no container, publicado no host em `API_BIND:API_PORT`
(padrão `127.0.0.1:8080`). Toda rota fica sob `/v1`, e o contrato sai da própria API:

```bash
curl localhost:8080/v1/openapi.yaml
```

Todo erro responde `application/problem+json` (RFC 9457), com um `type` de
[`docs/api/problems.md`](docs/api/problems.md) e o `request_id`. O header
`X-Request-Id` sempre volta na resposta: o enviado pelo cliente, se casar com
`^[A-Za-z0-9._-]{1,128}$`, senão um UUID gerado. No SIGTERM, a API para de aceitar
conexões e termina os requests em andamento antes dos 10 s do Compose.

Todo corpo vai até 1 MiB (413 `payload-too-large` acima disso). JSON malformado,
campo desconhecido ou regra quebrada respondem 400 `validation`, com a extensão
`errors` trazendo o caminho JSON de cada campo (`to[3].external_id`) e a regra.

Toda rota, menos o `openapi.yaml` e a [rota de webhook](#delivery-reports-do-resend), exige `Authorization: Bearer <chave>`. Sem chave,
com outro esquema, com chave desconhecida ou revogada, a resposta é 401 `unauthorized`,
com `WWW-Authenticate: Bearer` e o mesmo corpo nos quatro casos. A chave errada para a
rota responde 403 `forbidden`: as rotas de `/v1/projects` só aceitam a Instance key, e as
rotas de Project só aceitam a Project key cujo escopo cobre o da rota (`admin` cobre
`publish` e `manage`). Cada request consulta a chave no banco, então a revogação vale no
request seguinte. A linha de log do request leva o `key_id` (e o `project`, na Project
key), nunca a chave nem o header.

```bash
curl -H "Authorization: Bearer $key" localhost:8080/v1/projects   # Projects, por slug
curl -H "Authorization: Bearer $key" -d '{"slug": "acme"}' localhost:8080/v1/projects   # cria
```

`POST /v1/projects` responde 201 com `{slug, created_at}`, sem `Location`; slug fora de
`^[a-z0-9-]{1,64}$` responde 400 `validation` e slug repetido, 409 `already-exists`. Toda
escrita da API de gestão grava, na mesma transação, a sua linha no `audit_log`: quem
escreveu (o tipo e o `id` da chave), a ação, o recurso e o antes e depois, sem segredos.

```bash
curl -H "Authorization: Bearer $project_key" "localhost:8080/v1/audit-log?from=2026-01-01T00:00:00Z"
```

`GET /v1/audit-log`, com uma Project key `manage` ou `admin`, pagina a auditoria do Project
da chave (inclusive o que a Instance key fez nele), da mais nova para a mais antiga. O
Project é sempre o da chave. `from` é obrigatório e, com `to` (padrão agora), dá o
intervalo `from` ≤ `occurred_at` < `to`, em RFC 3339; sem `from`, ou com data fora do
formato, a resposta é 400 `validation`. `resource_type`, `resource_id` e `actor_id`
filtram por igualdade. Cada item é `{id, occurred_at, actor: {type, id}, action,
resource_type, resource_id, before, after}`.

```bash
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/providers
```

`GET /v1/providers`, com uma Project key `manage` ou `admin` (403 para a `publish`), lista o
que cada Provider registrado no processo declara, por `name`: `{data: [{name, settings,
credentials, content, address_optional}], next_cursor: null}`. Cada lista traz os campos `{name, kind,
required}` na ordem da declaração, e uma lista sem campos vem `[]`. O `address_optional` é
`true` no Provider que alcança o Recipient sem Address (o `discord`): nele, um Recipient sem
o `address_label` do Channel recebe a Delivery em vez de ser pulado. A rota não pagina:
`limit` e `cursor` são ignorados. Os Providers são o `resend`, o [`discord`](#discord) e, só com
`FAKE_PROVIDER_ENABLED=true`, o `fake`: ele envia sem rede, esperando `latency_ms` ±
`jitter_ms` (inteiros de 0 a 60000) e falhando com probabilidade `error_rate` (de 0 a 1), todos
`settings` opcionais com padrão 0, sem `credentials` e com o mesmo conteúdo do Resend. O
`make up` o liga (`compose.dev.yml`), e o `compose.yml` de prod não repassa a variável.

### Project keys

O bootstrap continua com a Instance key: criar o Project e emitir a **Project key** que o
sistema integrado vai usar.

```bash
curl -H "Authorization: Bearer $key" -d '{"slug": "acme"}' localhost:8080/v1/projects
curl -H "Authorization: Bearer $key" -d '{"scope": "publish"}' localhost:8080/v1/projects/acme/keys
curl -H "Authorization: Bearer $key" localhost:8080/v1/projects/acme/keys   # lista
curl -H "Authorization: Bearer $key" -X DELETE localhost:8080/v1/projects/acme/keys/<id>   # revoga
```

A emissão responde 201 com `{id, prefix, scope, key, created_at}`, sem `Location`, e o
`key` (`mdk_` + 43 caracteres) **não volta a aparecer**: o banco guarda só o SHA-256 dele.
Escopo fora da lista responde 400 `validation` (`{"field": "scope", "rule": "oneof"}`), e
Project inexistente, 404 `not-found`. A listagem traz `{id, prefix, scope, created_at,
revoked_at}` por (`created_at`, `id`), revogadas incluídas. A revogação responde 204,
também para uma chave já revogada (o `revoked_at` original fica); `id` inexistente ou de
outro Project responde 404. A chave revogada continua listada e responde 401 já no
request seguinte. Emitir e revogar ficam no `audit_log` do Project, com a chave como
`{id, prefix, scope, created_at, revoked_at}`; revogar de novo não grava outra linha.

Cada Project key tem um escopo só, fixo na emissão. Só a Instance key emite chaves.

| Escopo | Pode |
|---|---|
| `publish` | publicar e consultar o que publicou |
| `manage` | gerir o cadastro e consultar o histórico e a auditoria |
| `admin` | `publish` + `manage` |

Não há expiração. Para trocar uma chave, emita a nova, troque-a no sistema integrado e
revogue a velha: um Project pode ter várias chaves ativas ao mesmo tempo.

### Channels

Um **Channel** é uma rota de entrega nomeada do Project, ligada a um dos Providers que
`GET /v1/providers` lista: o `name` que o Project escolhe, o Provider, o rótulo de Address que ele lê
(`address_label`), os `settings` (o que não é segredo, no Resend o `from`; o `discord` não
tem nenhum), as `credentials` (os segredos, no Resend a `api_key` e o `webhook_secret`
opcional dos [Delivery reports](#delivery-reports-do-resend), no `discord` a `webhook_url`)
e o `rate_limit` opcional, em req/s por réplica. Com uma Project key `manage` ou `admin`:

```bash
curl -H "Authorization: Bearer $project_key" -d '{"name": "email", "provider": "resend", "address_label": "email",
  "settings": {"from": "noreply@acme.com"}, "credentials": {"api_key": "re_..."}}' localhost:8080/v1/channels
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/channels          # lista, por name
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/channels/email    # um
curl -X PATCH -H "Authorization: Bearer $project_key" -d '{"credentials": {"api_key": "re_..."}}' \
  localhost:8080/v1/channels/email                                                # troca a credencial
curl -X DELETE -H "Authorization: Bearer $project_key" localhost:8080/v1/channels/email   # apaga
```

A criação responde 201 com `Location: /v1/channels/{name}`. A leitura, a listagem e a
auditoria trazem `{name, provider, address_label, settings, rate_limit,
credentials_updated_at, created_at, updated_at}`: as `credentials` **nunca voltam**, nem
como máscara. `name` fora de `^[a-z0-9-]{1,64}$`, `address_label` fora de
`^[a-z][a-z0-9_]{0,63}$` ou `rate_limit` ≤ 0 respondem 400 `validation`; nome repetido no
Project, 409 `already-exists` (o mesmo nome em outro Project é aceito); Provider fora do
registro, campo que o Provider não declara, obrigatório ausente, de tipo errado ou `string`
com NUL (`\u0000`, regra `nul`), 422 `invalid-configuration` com `errors`, e a recusa do
próprio Provider (um `from` inválido), 422 com a mensagem no `detail`. Channel de outro
Project responde 404. O cadastro não testa a credencial contra o Provider.

O `PATCH` aceita `provider`, `address_label`, `settings`, `credentials` e `rate_limit`, e
responde 200 com o Channel. Um campo enviado substitui o atual inteiro (`settings` e
`credentials` também), um campo omitido mantém o atual e `rate_limit: null` volta a
ilimitado. O `name` não muda: mandá-lo responde 400. Trocar o `provider` exige `settings` e
`credentials` no mesmo pedido, senão 400; um `provider` igual ao atual não é troca, então a UI
pode reenviar o formulário inteiro sem as `credentials`. Quando o pedido troca o `provider` ou
mexe em `settings` ou `credentials`, o Provider confere o resultado como na criação, com as credenciais atuais se
o pedido não as traz; se nenhuma chave as decifra, 422 com `unreadable` em `credentials`, e
mandar `credentials` novas resolve. Um Channel de um Provider que saiu do registro só aceita
`PATCH` de `address_label` e `rate_limit`, e pode ser lido e apagado. Cada envio de
`credentials` muda o `credentials_updated_at`, e um `PATCH` com `{}` não grava nada. O
`DELETE` responde 204 e apaga de vez: o `name` fica livre na hora.

**Channel em uso**: enquanto a versão atual de um Template não apagado declarar o Channel, o
`DELETE` responde 409 `in-use`, e trocar o `provider` também, se essa versão não compila
contra o Provider novo. A extensão `templates` lista as `key`, e nada é gravado. Apagar o
Template, ou editá-lo, resolve.

**Não há fallback**: não existe Channel padrão da instância, e um Project sem Channels não
entrega nada.

**Propagação em até 30 s**: cada réplica do worker guarda em memória, por 30 s contados da
leitura, cada Channel que uma Publication nomeia, inclusive o nome que o Project não tem.
Uma troca de credencial, `rate_limit`, `address_label` ou Provider, ou uma exclusão, chega
ao worker em até 30 s, sem reiniciá-lo.

As `credentials` ficam cifradas no banco (AES-256-GCM, [ADR 0006](docs/adr/0006-channel-credentials-encryption.md))
com a `CREDENTIALS_KEY`, 32 bytes em base64 que o `serve` e o `work` exigem para subir:

```bash
openssl rand -base64 32   # vai no CREDENTIALS_KEY do .env do prod
```

O `make up` usa uma chave fixa de dev, pública no `Makefile`: nunca a use em prod. **Perder
a `CREDENTIALS_KEY`, ou trocá-la sem a rotação abaixo, invalida as credenciais já gravadas**,
sem barrar o boot: cada Channel volta a valer com um `PATCH` de `credentials` novas. Guarde-a
junto com o backup do banco, que sem ela não serve para as credenciais. Nem as credenciais,
nem as chaves, nem os `settings` entram em log.

**Rotação da chave**, opcional:

1. no `.env`, ponha a chave velha em `CREDENTIALS_KEY_PREVIOUS` e uma nova em `CREDENTIALS_KEY`;
2. reinicie `api` e `worker` (`docker compose up -d`): eles decifram com qualquer das duas;
3. rode `docker compose run --rm api rotate-credentials` (dev: `make rotate-credentials`);
4. esvazie `CREDENTIALS_KEY_PREVIOUS` e reinicie de novo.

O `rotate-credentials` recifra com a `CREDENTIALS_KEY` toda credencial que ela ou a
`CREDENTIALS_KEY_PREVIOUS` decifram, cada Channel no seu `UPDATE`, que só grava se o blob
ainda é o lido: um Channel cujas credenciais um `PATCH` trocou no meio é pulado (o `PATCH` já
gravou com a chave nova). Não muda `credentials_updated_at` nem `updated_at` e não entra na
auditoria. Uma credencial que nenhuma das duas decifra fica como está, num log `error`
`credentials unreadable` com `project` e `channel`. No fim, o log `info`
`rotate-credentials finished` traz `rotated` e `unreadable` (o pulado não conta em nenhum), e o
comando sai com 0, ou com 1 se houve ilegível. Uma falha do banco no meio sai com 1 num log
`rotate-credentials failed`: rodar de novo termina o resto, porque repetir não causa dano, só
troca o nonce. Lê as mesmas variáveis do `serve`.

**A credencial do broker equivale a acesso total** ([ADR 0001](docs/adr/0001-multi-project-tenancy.md)):
publicar direto na fila não passa pela API nem por chave, e o payload pode afirmar qualquer
`project`. Guarde-a como a do Postgres.

#### Discord

Um Channel `discord` posta num canal do Discord pelo **webhook do canal**. A única credencial é
a `webhook_url`, e não há `settings`: o nome e o avatar da mensagem são os configurados no
próprio webhook, no painel do Discord.

1. no Discord, em **Editar canal → Integrações → Webhooks**, crie um webhook e copie a URL
   (`https://discord.com/api/webhooks/<id>/<token>`). **Ela é um segredo**: quem a tem posta
   no canal;
2. crie o Channel com ela:

```bash
curl -H "Authorization: Bearer $project_key" -d '{"name": "alertas", "provider": "discord",
  "address_label": "discord_user_id", "credentials": {"webhook_url": "https://discord.com/api/webhooks/..."}}'   localhost:8080/v1/channels
```

A URL é cifrada no banco como toda credencial e nunca volta na leitura. Uma `webhook_url`
que não seja `https://` para `discord.com`, `discordapp.com`, `canary.discord.com` ou
`ptb.discord.com` (só ASCII), no caminho `/api/webhooks/<id>/<token>` e sem `?` nem `#`, responde 422
`invalid-configuration` — a allowlist impede que um Channel aponte para um serviço da rede
interna.

O conteúdo tem um campo só, `content` (até **2000 caracteres**, contando a menção). O
`address_label` aponta para o **user id do Discord** do Recipient: com ele, a mensagem começa
com `<@id> ` e menciona a pessoa; sem ele, a mensagem vai do mesmo jeito, sem menção
(`address_optional`). Um Address que não seja um id do Discord (17 a 20 dígitos) ou um
conteúdo acima de 2000 caracteres falham a Delivery como erro permanente, sem chamar o
Discord. Nenhum `@everyone`, `@here` ou menção de cargo escrito no conteúdo notifica
ninguém: o envio manda `allowed_mentions` com `parse` vazio, que suprime todos os tipos, e o id
do Recipient em `users` como o único que pode ser mencionado.

**Todo Recipient do Channel posta no mesmo webhook**, e o `rate_limit` do Channel é ilimitado
por padrão: num Project que dispara para muitos Recipients de uma vez, defina um `rate_limit`
(req/s por réplica) para não bater no limite do Discord. E, como a rota do Discord não tem nada
como o `Idempotency-Key` do Resend, a janela de duplicata do
[ADR 0004](docs/adr/0004-application-owned-retry.md) (worker derrubado, ou timeout depois de o
Discord já ter gravado) posta a mensagem duas vezes no canal.

Um Channel `discord` **não recebe Delivery reports** (o Discord não avisa nada depois de
aceitar a mensagem): a rota de webhook responde 404 para ele. Todo 4xx do Discord fora o 429 é permanente e nunca é
retentado: um 404 (webhook apagado) retentado faria o Discord restringir o IP. Um 429 e um
5xx são transitórios, e o retry é o de sempre.

#### Delivery reports do Resend

O Resend avisa o que aconteceu com cada e-mail que aceitou chamando a rota de webhook, e o
worker grava o aviso no `reports` da Delivery ([Delivery reports](#consulta-do-histórico)).
Para um Channel `resend` receber os reports:

1. exponha a API atrás do proxy reverso com TLS ([Em produção](#em-produção)): a URL do
   Channel é `https://<host>/v1/webhooks/{project}/{channel}`, com o slug do Project e o
   `name` do Channel;
2. no painel do Resend (Webhooks), cadastre essa URL à mão (a API não registra o webhook no
   Resend) e marque os eventos `email.delivered`, `email.bounced`, `email.complained`,
   `email.failed` e `email.suppressed`. Os outros são aceitos e não gravam nada;
3. grave no Channel o segredo de assinatura que o painel mostra (`whsec_...`). O `PATCH`
   substitui o objeto `credentials` inteiro, então leve também a `api_key`:

```bash
curl -X PATCH -H "Authorization: Bearer $project_key" \
  -d '{"credentials": {"api_key": "re_...", "webhook_secret": "whsec_..."}}' localhost:8080/v1/channels/email
```

Um `webhook_secret` fora de `whsec_` seguido de uma chave não vazia em base64 padrão responde 422
`invalid-configuration`. A rota não leva Bearer (um `Authorization` é ignorado): a única
autenticação é a assinatura Svix que o Resend manda (`svix-id`, `svix-timestamp` a até 5 min do
relógio da API e `svix-signature`), conferida com o `webhook_secret`. A API lê o Channel do
banco a cada pedido, então um `PATCH` vale na hora.

**O webhook é da conta do Resend, não do Channel**: cada URL cadastrada recebe os eventos de
todos os e-mails da conta. Com dois Channels na mesma conta, cadastre uma URL para cada um,
cada qual com o seu segredo; cada Channel grava só os reports das suas Deliveries, e os do
outro contam como `ignored` em `dispatcher_delivery_reports_total`. O painel filtra por evento,
não por Channel.

| Resposta | Quando |
|---|---|
| 204 | aceito: cada report vai para a fila `bulk` como `delivery_report`, e o worker o grava em segundos. Também o que nunca será gravado: evento fora da lista acima, e-mail enviado por fora do serviço (sem a tag `dispatcher_ref`) ou corpo assinado que a API não entende (log `warn`) |
| 401 `unauthorized` | assinatura ausente ou errada, ou `svix-timestamp` fora de 5 min; sem `WWW-Authenticate` |
| 404 `not-found` | `{project}` ou `{channel}` fora da regra (slug do Project, `name` do Channel), Project ou Channel inexistente, Channel sem `webhook_secret`, Channel `fake` ou `discord` (que não emitem reports), credencial que nenhuma chave decifra ou Provider fora do registro |
| 413 `payload-too-large` | corpo acima de 1 MiB |
| 500 `internal` | Postgres fora |
| 503 `unavailable` | o broker não confirmou: o Resend refaz, e o primeiro report de cada tipo vence |

**401 e 404 desligam os reports da conta**: o Resend refaz cada evento recusado por cerca de
27,5 h e depois desativa o endpoint, que só volta reativado no painel. Repontar o Channel para
outro Provider, trocar o segredo no painel sem o `PATCH` ou apagar o Channel leva a isso:
atualize o painel junto.

### Recipients

Um **Recipient** cadastrado é alguém que o Project conhece pelo `external_id`, o identificador
que o sistema integrado escolhe (até 255 caracteres, sem caractere de controle, nem `.` ou `..`, único no
Project e imutável), com os seus Addresses por rótulo (`addresses`, um por rótulo, na regra de
`address_label` dos Channels) e `attributes` livres. Com uma Project key `manage` ou `admin`
(403 para a `publish`, que não lê nem a lista):

```bash
curl -H "Authorization: Bearer $project_key" -d '{"external_id": "u1",
  "addresses": {"email": "a@b.com", "phone": "+5511999999999"}, "attributes": {"plan": "free"}}' localhost:8080/v1/recipients
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/recipients       # lista, por external_id
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/recipients/u1    # um
curl -X PATCH -H "Authorization: Bearer $project_key" -H "Content-Type: application/merge-patch+json" \
  -d '{"addresses": {"phone": null}, "attributes": {"plan": "pro"}}' localhost:8080/v1/recipients/u1   # tira o phone
curl -X DELETE -H "Authorization: Bearer $project_key" localhost:8080/v1/recipients/u1   # apaga
```

O cadastro responde 201 com o Recipient como gravado (um `1e2` em `attributes` volta `100`,
como no `GET`) e `Location: /v1/recipients/{external_id}`, com o `external_id`
escapado (`a/b` vira `/v1/recipients/a%2Fb`, e é assim que ele vai no caminho; `+` é sempre `+`,
nunca espaço, escapado como `%2B` ou não). A leitura, a
listagem (por `external_id`, byte a byte, sem filtro) e a auditoria trazem `{external_id,
addresses, attributes, created_at, updated_at}`, com `addresses` e `attributes` sempre objetos.
`external_id` fora da regra, rótulo fora de `^[a-z][a-z0-9_]{0,63}$`, valor de Address que não é
string, vazio ou com caractere de controle, ou, em `attributes`, um NUL (`\u0000`) em qualquer
chave ou string (regra `nul`) ou um número com mais de 100 dígitos escrito por extenso (`1e99`
passa, `1e100` e `1e-100` não; regra `range`, porque o Postgres devolve o número por extenso em
toda leitura), respondem 400 `validation`; `external_id` repetido no
Project, 409 `already-exists` (o mesmo em outro Project é aceito). Recipient de outro Project, ou
um `external_id` fora da regra no caminho, responde 404.

**Teto de elementos**: nenhum array e nenhum objeto de `attributes`, em qualquer profundidade,
passa de 1.000 elementos ou chaves, porque um `range` de Template itera todos. O `POST` confere os
`attributes` enviados e o `PATCH` confere o **resultado do merge**: 900 chaves gravadas mais 200
novas somam 1.100 e respondem 400 `validation` com `{"field": "attributes", "rule":
"too_many_items"}`, sem escrita. O `field` traz o caminho da primeira violação
(`attributes.tags`, `attributes.list[3]`). No `PATCH`, esse 400 vem depois do 404 do Recipient
inexistente, e um `PATCH` só de `addresses` não confere o teto. O tamanho total de `attributes`
não tem teto próprio além do 1 MiB do body.

O `PATCH` é uma **JSON Merge Patch** ([RFC 7396](https://www.rfc-editor.org/rfc/rfc7396)),
lida como JSON qualquer que seja o `Content-Type`, aplicada separada sobre `addresses` e sobre
`attributes`: uma chave com `null` remove a chave (`"phone": null` tira o Address do rótulo
`phone`, e é o único jeito de remover um Address), um objeto mescla recursivamente e qualquer
outro valor, array inclusive, substitui. Um campo ausente fica como está, e `"addresses": null`
ou `"attributes": null` esvazia o campo. O `external_id` não muda: mandá-lo responde 400. O merge
roda sob o lock da linha, então dois `PATCH` simultâneos não perdem a escrita um do outro. Se o
resultado é igual ao atual (pela igualdade do jsonb: `1e2` é `100`), a resposta é 200 com o
Recipient, sem escrita e sem linha de auditoria. A resposta traz o Recipient como gravado, com
os números na forma do jsonb.

**O `save` de uma Publication** é o caminho em lote para cadastrar Recipients, até 1.000 por
Publication, inclusive com a Project key `publish`: cada Recipient do `to` com `"save": true`
é criado se falta e recebe, pelo mesmo Merge Patch, os seus `addresses` e `attributes`
(`null` em `attributes` remove a chave; em `addresses` a Publication recusa o `null`, então só o
`PATCH` remove um Address). O worker faz isso numa transação só, na primeira volta da
Publication, antes de gravar qualquer Delivery: uma volta de retry não repete o merge, e um
`PATCH` feito entre as voltas continua valendo. Os números de `attributes` chegam com todos os
dígitos. O `save` é escrita do worker e não grava linha de auditoria: por isso, uma Project key
`publish` pode trocar o Address de um Recipient já cadastrado sem deixar rastro, e só deve ir para
sistemas de confiança ([ADR 0007](docs/adr/0007-save-overwrites-registry.md)). Um NUL (`\u0000`) em
qualquer chave ou string de `attributes`, com ou sem `save`, é recusado pela validação do
envelope: 400 `validation` na API, com `{"field": "to[i].attributes", "rule": "nul"}`, e o mesmo
para um número com mais de 100 dígitos por extenso, com `"rule": "range"`, e para um array ou
objeto acima de 1.000 elementos ou chaves, com `"rule": "too_many_items"` e o caminho
(`to[i].attributes.tags`); o worker rejeita a Publication com os mesmos erros (dead-letter
`invalid`). Se o **resultado do merge** de um `save` passa do teto (900 chaves gravadas mais 200
na Publication), o worker desfaz o `save` inteiro e rejeita a Publication toda, não só aquele
Recipient: dead-letter `invalid`, com a linha em `rejected_publications` e o `field`
`to[i].attributes` do primeiro Recipient que estoura, sem Delivery nem Recipient gravados.

O `DELETE` responde 204 e apaga de vez: o `external_id` fica livre na hora, e o Recipient sai de
todos os Groups, sem linha de auditoria para essa saída. **O histórico fica**: as Deliveries
guardam o `external_id` como texto e continuam em `GET /v1/deliveries?recipient=…`. Nem o
`external_id`, nem os Addresses, nem os `attributes` entram em log.

### Groups

Um **Group** é um conjunto de Recipients cadastrados, os membros, listados um a um (não há
segmento por regra), pela `key`, um slug imutável (`^[a-z0-9-]{1,64}$`) único no Project. Um
Recipient pode estar em vários Groups. Com uma Project key `manage` ou `admin` (403 para a
`publish`):

```bash
curl -H "Authorization: Bearer $project_key" -d '{"key": "vip"}' localhost:8080/v1/groups   # cria
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/groups             # lista, por key
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/groups/vip         # um
curl -H "Authorization: Bearer $project_key" -d '{"external_ids": ["u1", "u2"]}' localhost:8080/v1/groups/vip/members   # adiciona
curl -X DELETE -H "Authorization: Bearer $project_key" -d '{"external_ids": ["u2"]}' localhost:8080/v1/groups/vip/members   # remove
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/groups/vip/members # membros, por external_id
curl -X DELETE -H "Authorization: Bearer $project_key" localhost:8080/v1/groups/vip   # apaga, com os membros
```

A criação responde 201 com `Location: /v1/groups/{key}`; a leitura, a listagem e a auditoria
trazem `{key, created_at}`, sem contagem de membros. `key` fora da regra responde 400
`validation`, e `key` repetida no Project, 409 `already-exists` (a mesma em outro Project é
aceita). Group de outro Project, ou `key` fora da regra no caminho, responde 404. O `DELETE`
responde 204, leva os membros junto e deixa a `key` livre na hora; enquanto algum
[Flow](#flows) citar o Group, responde 409 `in-use`, com a extensão `flows` listando as `key`
desses Flows, e nada é apagado.

Os **membros vão em lote**, `{"external_ids": [...]}`, de 1 a 1.000 por chamada, cada um na
regra do `external_id`, sem repetição (senão, 400 `validation`). A chamada é **tudo ou nada**:
se algum `external_id` não tem Recipient cadastrado no Project, a resposta é 422
`unknown-recipients`, com a extensão `missing` listando os que faltam, em ordem, e nada é
gravado nem criado; vale para o `POST` e para o `DELETE`. Cadastre antes os Recipients que
faltam. Adicionar quem já é membro, ou remover um Recipient que não é membro, não muda nada, e
as duas respondem 204. Nas rotas de membros, o Group é conferido primeiro: Group inexistente
responde 404 antes de qualquer 400 da lista. Cada chamada que muda algo grava uma linha de
auditoria só (`add_members` com `after` `{"external_ids": [...]}` dos que entraram,
`remove_members` com `before` dos que saíram); nenhuma quando nada mudou.

### Templates

Um **Template** é o conteúdo cadastrado que um [Flow](#flows) envia. Ele traz um conteúdo para cada Channel do Project que declara,
e cada conteúdo tem os campos que o Provider do Channel lista em `content` no
`GET /v1/providers` (no fake e no Resend, `subject` e `html` obrigatórios e `text`
opcional; no `discord`, só `content`). Cada campo é a fonte de um template Go. Com uma Project key `manage` ou `admin`
(403 para a `publish`):

```bash
curl -H "Authorization: Bearer $project_key" -d '{"key": "welcome", "required": ["data.name"],
  "content": {"email": {"subject": "Oi {{.data.name}}", "html": "<p>Olá, {{.data.name}}</p>"}}}' \
  localhost:8080/v1/templates                                                       # cria a versão 1
curl -X PUT -H "Authorization: Bearer $project_key" -d '{"content": {"email": {"subject": "Oi",
  "html": "<p>Olá</p>"}}}' localhost:8080/v1/templates/welcome                      # cria a versão 2
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/templates            # lista, por key
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/templates/welcome    # a versão atual
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/templates/welcome/versions     # as versões
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/templates/welcome/versions/1   # uma versão
curl -X DELETE -H "Authorization: Bearer $project_key" localhost:8080/v1/templates/welcome    # soft delete
```

- **Versões**: toda edição (`PUT`, com `content` e `required` inteiros) cria uma versão nova,
  numerada e imutável. Um `PUT` igual à versão atual responde 200 com ela, sem versão nova e
  sem auditoria, então repetir um `PUT` não infla a numeração. A leitura traz
  `{key, version, required, content, created_at}`, com as fontes como foram enviadas; a
  listagem de Templates e a de versões trazem só `{key, version, created_at}`.
- **A numeração nunca reinicia**: ela é por `key` no Project. Depois do soft delete de
  `welcome` v3, um `POST` com `welcome` cria um Template novo em v4.
- **Soft delete**: o `DELETE` responde 204, e o Template some da leitura, do `PUT`, da
  listagem e de `/versions`; a `key` fica livre na hora. As versões nunca são apagadas:
  `/versions/{n}` lê qualquer versão que já existiu sob a `key`, inclusive de um Template
  apagado. Enquanto algum [Flow](#flows) citar o Template, o `DELETE` responde 409 `in-use`,
  com a extensão `flows` listando as `key` desses Flows, e nada muda.
- **`required`**: lista opcional de caminhos que a versão exige nos dados (`data.<k>`,
  `data.a.b`, `recipient.external_id`, `recipient.attributes.<k>`,
  `recipient.addresses.<rótulo>`), até 1.000. A API só confere a forma, não os dados (ver
  [Dados e envio](#dados-e-envio)).
- **Erros**: `key` fora de `^[a-z0-9-]{1,64}$`, `content` vazio, nome de Channel fora da regra,
  fonte que não é string (`null` no lugar de uma fonte ou do conteúdo de um Channel vem com a
  regra `type` no caminho dele) ou com NUL, caminho do `required` fora da forma ou repetido,
  `required` acima de 1.000 caminhos (regra `max`), ou a `key` no corpo do `PUT`: 400
  `validation`. `key` de um Template não apagado do Project: 409
  `already-exists` (outro Project pode usá-la). Template de outro Project, apagado ou que nunca
  existiu: 404, também no `PUT` (criar é sempre `POST`).

**Validação no cadastro**: o `POST` e o `PUT` compilam cada conteúdo contra o Provider atual
do Channel e respondem 422 `invalid-configuration` com todos os erros de uma vez, cada um com
o caminho (`content.email.html`) e a regra:

| Regra | Recusa |
|---|---|
| `unknown` | Channel inexistente no Project ou com Provider fora do registro (em `content.<channel>`); campo que o Provider não declara |
| `required` | campo obrigatório ausente ou vazio |
| `too_large` | fonte acima de 64 KiB |
| `syntax` | não compila: `html/template` no campo `html`, `text/template` nos `text` e `line`; uma função fora dos builtins do Go também cai aqui |
| `forbidden` | `define`, `template`, `block` ou `call`; `range` sobre algo que não é uma cadeia de campos (`{{range 10}}`, `{{range $n}}`, `{{range (index .data "x")}}`); `range` além do orçamento: cada `range` itera até 1.000 elementos, e o campo não roda mais que 1.000 × 1.000 corpos (um par aninhado, ou 1.000 `range` lado a lado, cabe; um par mais qualquer outro `range`, não) |
| `escape` | no campo `html`, um erro de escape do `html/template`, como `<a href="{{.data.u}}` sem fechar as aspas |

As mensagens do compilador dos erros `syntax` e `escape` vêm no `detail`, uma por linha, com o
caminho do campo. Todo template roda com `missingkey=error`. Para um valor opcional, use
`{{with index .data "x"}}…{{end}}`.

#### Dados e envio

Um Flow envia o Template no lote do Event (ver [Events](#events)), e um template enxerga só:

```json
{"data": {…},
 "recipient": {"external_id": "u1", "attributes": {…}, "addresses": {"email": "a@b.com"}}}
```

- **`.data`**: o `data` do Event, inteiro.
- **`.recipient.attributes`** e **`.recipient.addresses`** (por rótulo,
  `{{.recipient.addresses.email}}`): sempre presentes, mesmo vazios. Os Addresses são os do
  cadastro com os inline do `to` por cima, no rótulo que trazem. Os `attributes` são os do
  cadastro com os inline do `to` mesclados por cima (Merge Patch: o inline vence na chave que
  traz, e um `null` a remove), só neste envio, sem `save`: o cadastro não muda. Um membro de Group
  vê o cadastro; um Recipient sem `external_id`, ou não cadastrado, vê só o inline.
  **`.recipient.external_id`**: só quando o Recipient tem um.
- **Números**: um inteiro que cabe em `int64` chega como inteiro (`{{.data.id}}` com `1234567`
  sai `1234567`, `{{if .data.zero}}` com `0` é falso, `{{eq .data.n 3}}` funciona), e o resto
  como decimal (`{{printf "%.2f" .data.price}}` com `19.9` sai `19.90`; sobre um inteiro dá
  `%!f(int64=…)`).
- **Valor opcional**: com `missingkey=error`, uma chave ausente falha a renderização. Use
  `{{with index .data "x"}}…{{end}}`: o `index` de uma chave ausente devolve vazio, e o `with`
  pula o bloco.
- **Falha de renderização**: uma chave ausente, mais de 1 MiB de saída num campo, um `range`
  sobre um número (`{{range .data.n}}`) ou outro erro de execução. A Delivery fica `failed`
  com `render_failed`, sem retry e sem Attempt.
- **Campos `line`** (o `subject`): CR e LF saem depois de renderizar, como na Direct message.
- **`required` no envio**: falta um caminho quando um segmento não existe, quando o valor é
  `null` ou quando um segmento do meio não é objeto; uma string vazia conta como presente. Se
  falta um caminho `data.*`, o Flow não envia nada e o seu run fica `blocked`; se falta um
  `recipient.*`, conferido sobre os `attributes` já mesclados, só a Delivery daquele Recipient
  fica `skipped` com `missing_data`.
- O worker compila cada versão uma vez por Channel e Provider e guarda o resultado em
  memória: um Channel repontado para outro Provider recompila e confere o conteúdo de novo.

**Comentários condicionais do Outlook**: o `html/template` remove todo comentário HTML, mas no
campo `html` as tampas `<!--[if …]>` (opcionalmente com `<!-->` ou `<!-- -->` logo depois) e `<![endif]-->`
(opcionalmente com `<!--` logo antes) saem como foram escritas. O que fica entre elas é
template como o resto, com o escape por contexto: no botão VML abaixo, um `link`
`javascript:alert(1)` sai `#ZgotmplZ`. Os outros comentários continuam sendo removidos, e uma
condição com `{{…}}` não é tampa.

```html
<!--[if mso]><v:roundrect href="{{.data.link}}">Pagar</v:roundrect><![endif]-->
```

Cada escrita grava a sua linha de auditoria (`resource_type` `template`, `resource_id` a
`key`) só com `{key, version}`: o conteúdo de qualquer linha se lê em `/versions/{n}`. A fonte
de um template nunca entra em log.

### Flows

Um **Flow** reage a um Event enviando um Template à audiência dos seus Groups: ele liga o
nome de um Event (`event`) a um Template (`template`, a `key` de um Template não apagado do
Project) e a uma lista de Groups (`groups`, opcional). Vários Flows podem reagir ao mesmo
Event, e dois Flows que alcançam o mesmo Recipient geram Deliveries distintas. O que um Event
faz com os Flows está em [Events](#events). Com uma Project key `manage` ou `admin` (403 para a
`publish`):

```bash
curl -H "Authorization: Bearer $project_key" -d '{"key": "receipts", "event": "order.paid",
  "template": "welcome", "groups": ["vip"]}' localhost:8080/v1/flows               # cria
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/flows                # lista, por key
curl -H "Authorization: Bearer $project_key" localhost:8080/v1/flows/receipts       # um
curl -X PATCH -H "Authorization: Bearer $project_key" -d '{"groups": []}' \
  localhost:8080/v1/flows/receipts                                                  # altera
curl -X DELETE -H "Authorization: Bearer $project_key" localhost:8080/v1/flows/receipts       # apaga
```

- **Leitura**: `{key, event, template, groups, created_at, updated_at}`, com `groups` em ordem
  asc (`[]` sem Group). A criação responde 201 com `Location: /v1/flows/{key}`.
- **`key`**: slug `^[a-z0-9-]{1,64}$`, único no Project e imutável. **`event`**: o nome do
  Event, `^[a-z0-9][a-z0-9._-]{0,127}$`.
- **`PATCH`**: `{event, template, groups}`, todos opcionais; o omitido (ou `null`) fica, e `groups`
  substitui a lista inteira. Se nada muda, responde 200 com o Flow, sem escrita e sem
  auditoria. A `key` no corpo responde 400.
- **Erros**: `key` ou `event` fora da regra, `template` ausente na criação, `key` de Group fora
  da regra ou repetida, campo desconhecido: 400 `validation`. Template inexistente ou apagado
  (`field` `template`) e Group inexistente (`field` `groups[i]`): 422
  `invalid-configuration`, juntos. `key` repetida no Project: 409 `already-exists` (outro
  Project pode usá-la). Flow de outro Project ou `key` fora da regra no caminho: 404.
- **Apagar é o freio de emergência**: não há flag de ativo, então para desligar um Flow apague
  o Flow. O `DELETE` é físico, responde 204 e deixa a `key` livre na hora.
- **Template e Group em uso**: um Template ou um Group citado por algum Flow não se apaga. O
  `DELETE /v1/templates/{key}` e o `DELETE /v1/groups/{key}` respondem 409 `in-use`, com a
  extensão `flows` listando as `key` dos Flows, em ordem asc, e nada é gravado. Apague ou altere
  esses Flows antes. Não há corrida: um Flow nunca cita um Template ou um Group apagado.

Cada escrita grava a sua linha de auditoria (`resource_type` `flow`, `resource_id` a `key`,
`before`/`after` na forma de leitura); os 409 não gravam nada.

### Events

Um **Event** é um fato do sistema integrado (`order.paid`), com os seus dados (`data`) e,
opcionalmente, Recipients (`to`). Cada Flow com aquele `event` reage enviando o seu Template à
audiência: o `to` mais os membros dos Groups do Flow. Um Event sem Flow é aceito e não envia
nada; não há catálogo de nomes. Com uma Project key `publish` ou `admin` (403 para a `manage`):

```bash
curl -H "Authorization: Bearer $project_key" -d '{"name": "order.paid", "data": {"order_id": 123},
  "to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}, "save": true}]}' localhost:8080/v1/events
```

- **Body**: `{name, data, to, project}`. `name` segue `^[a-z0-9][a-z0-9._-]{0,127}$`; `data` é um
  objeto opcional (padrão `{}`); `to` vai de 0 a 1.000 Recipients, com as regras da Direct message
  (inclusive o `external_id` único e o `save`). Arrays e objetos de `data` e de `to[i].attributes`
  vão até 1.000 elementos ou chaves (`too_many_items`, com o caminho: `data.items`).
- **Como a Direct message**: a API carimba `version`, `type` (`event`), o `project` da chave, `id` e
  `occurred_at`, valida com a função do worker e publica na fila normal; responde 202 com
  `{id, occurred_at}` e o `Location` da consulta. `id`, `occurred_at`, `version` e `type` no body,
  ou outro `project`, respondem 400; acima de 1 MiB depois do carimbo, 413. A resposta não diz
  nada sobre os Flows: a API não os resolve nem confere o `required`, porque a fila direta não
  passa por ela.
- **`Idempotency-Key`**: o mesmo mecanismo da Direct message (24 h, replay com
  `Idempotent-Replayed: true`, 422 para outro body, 409 em andamento). O replay republica o mesmo
  Event, e o worker o reexpande contra o estado daquele momento: quem entrou num Group ou num Flow
  depois recebe, e quem já recebeu não recebe de novo.
- **Direto na fila**: o envelope de [Formato do Payload](#formato-do-payload) com `"type": "event"`,
  `name`, `data` e `to` em `MESSAGES_QUEUE`.

O worker **expande** o Event, sem chamar Provider:

1. valida o envelope, o Project e a janela, como na Direct message;
2. faz o **`save`** dos Recipients do `to` com `save`, mesmo que nenhum Flow reaja. Um merge que
   passaria de 1.000 chaves desfaz o `save` e manda o Event para a dead-letter `invalid`, com
   `to[i].attributes` em `rejected_publications`;
3. grava a Publication (`type` `event`, `name`, `recipient_count` = tamanho do `to`);
4. lê os Flows do `name`, cada um com a versão atual do Template e os seus Groups. Sem Flow, acaba aí;
5. para cada Flow, confere os caminhos `data.*` do `required` do Template sobre o `data`: se falta
   algum, o Flow não envia nada e fica `blocked` (log `warn` `flow blocked`, com `flow_run_id` e
   os caminhos em `missing`), e os outros seguem. Senão, publica os **lotes** do Flow: o `to`
   inteiro, na ordem, num lote na fila normal, e os membros dos Groups, menos quem já está no
   `to`, em páginas de 1.000 por `external_id`, na `bulk`;
6. grava um **Flow run** por Flow e dá `ack`.

- **Audiência**: `to` ∪ Groups, sem repetir `external_id`, e a entrada do `to` vence (com o
  Address e os `attributes` inline). Um Recipient só com Addresses nunca é deduplicado.
- **O `save` roda em toda expansão**, inclusive na reentrega e no replay: um `PATCH` no Recipient
  feito entre duas expansões pode ser sobrescrito. Ele também não tem auditoria, e uma chave
  `publish` vazada pode trocar o Address de um Recipient com `save`, desviando para o atacante os
  envios aos Groups dele até um `PATCH` corrigir ([ADR 0007](docs/adr/0007-save-overwrites-registry.md)):
  dê a `publish` só a sistemas de confiança.
- **Congelado na expansão**: o conjunto de Flows, os membros dos Groups (as páginas saem de um
  snapshot só: quem entra num Group durante a paginação não recebe, quem sai recebe) e a versão do
  Template. **Lido no envio de cada lote**: os Addresses e os `attributes` do cadastro e o Channel.
  Um `PATCH` no Flow vale para as expansões seguintes.
- **Head-of-line**: um Group de 1M gera cerca de 1.000 lotes, uns 16 min na `bulk` a 1.000
  Deliveries/s por réplica. A normal não espera por eles; dois volumosos seguem em FIFO entre si.
- **Disco do broker**: o `data` vai repetido em cada lote. Um `data` de 1 MiB com um Group de 1M dá
  cerca de 1 GB na `bulk`; mantenha o `data` pequeno e dimensione o disco do RabbitMQ (no Redis,
  a memória: ver [O que muda entre os brokers](#o-que-muda-entre-os-brokers)).
- **Falha ao publicar um lote** (broker recusa, sem rota, sem confirm em 5 s): o Event volta à
  fila, espera pelo menos 2 min sem gastar `delivery-limit` e é expandido de novo, inteiro. Um
  crash entre os lotes e o `ack` reemite os lotes; a Delivery tem o mesmo id, e o Provider
  deduplica pela chave de idempotência.

Os Flow runs aparecem no `GET` do `Location` (ver [Consulta do histórico](#consulta-do-histórico)):
um `expanded` com o número de Recipients emitidos, ou um `blocked` com `missing_data` e os
caminhos que faltaram. Numa reexpansão, um `blocked` passa a `expanded` (por exemplo, depois de
um `PUT` no Template sem o caminho), e um `expanded` não muda.

Cada lote passa pelo mesmo caminho de uma Direct message (Attempts, retry, rate limit,
adiamento e desfecho) e volta para a fila de onde veio. Para cada Recipient × Channel da versão
do Template congelada, o worker confere o Flow pelo id interno, lê o Channel e os Recipients
do lote (Addresses e `attributes`) e renderiza só a Delivery que vai sair agora: uma adiada
pelo rate limit não é renderizada. A Delivery guarda o Flow e a versão do Template (`flow` e
`template` na [Consulta do histórico](#consulta-do-histórico)), e o seu id inclui o id interno
do Flow, então uma reexpansão com páginas deslocadas não envia de novo a quem já recebeu.
**Apagar o Flow** termina as Deliveries que os lotes na fila ainda não enviaram em `skipped`
com `flow_deleted`, sem ler Channel nem Recipient; um Flow recriado com a mesma `key` tem
outro id e não ressuscita os lotes do antigo. Um lote não tem o teto de 1 MiB (até cerca de
1,3 MiB, com 1.000 Recipients e um `data` de 1 MiB).

### Direct messages

Uma **Direct message** é o mesmo conteúdo para uma lista de Recipients, por um ou mais
Channels do Project. Com uma Project key `publish` ou `admin` (403 para a `manage`):

```bash
curl -H "Authorization: Bearer $project_key" -d '{
  "content": {"email": {"subject": "Oi", "html": "<p>Olá</p>"}},
  "to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}}]}' localhost:8080/v1/direct-messages
```

A API carimba `version`, `type`, o `project` da chave, um `id` (UUID v4) e o `occurred_at`
(agora, em microssegundos, sempre com 6 casas de fração na fila), valida com a mesma função do worker e publica na fila com
publisher confirms. Responde 202 com `{id, occurred_at}` e
`Location: /v1/publications/{id}?occurred_at=…`, a rota de consulta (veja
[Consulta do histórico](#consulta-do-histórico)). O `project` no body é opcional, e outro que não o
da chave responde 400 (`{"field": "project", "rule": "eq"}`); `id`, `occurred_at`, `version`
e `type` no body respondem 400, como campo desconhecido. A validação lista todos os erros de
uma vez, com o caminho JSON (`to[3].external_id`) e a regra (`required`, `type`, `pattern`,
`min`, `max`, `control`, `unique`, `nul` para um NUL em `to[i].attributes`, `external_id` para um
`save` sem `external_id`). Um objeto
que passa de 1 MiB depois do carimbo responde 413. A API não confere os Channels nem o
conteúdo: isso é do worker, porque a configuração pode mudar até a entrega. Se o broker cair,
recusar ou não confirmar em 5 s, a resposta é 503 `unavailable`, e o resto da API segue de pé; a
conexão reabre no publish seguinte.

**`Idempotency-Key`**: repita um POST só depois de um 5xx ou de um timeout, e sempre com o
header `Idempotency-Key`. Sem ele, a repetição pode duplicar a Direct message.

```sh
curl -H "Authorization: Bearer $KEY" -H 'Idempotency-Key: "pedido-42"' -d '{…}' localhost:8080/v1/direct-messages
```

- A chave tem de 1 a 255 caracteres ASCII imprimíveis, sem `"` nem `\`, na forma do draft
  IETF (String entre aspas) ou crua; fora disso, vazia ou repetida, 400 com
  `{"field": "Idempotency-Key", "rule": "pattern"}`. Ela vale 24 h a partir da primeira
  requisição, no Project da chave: a mesma chave em outro Project é outra chave.
- **Replay**: a mesma chave com o mesmo body (byte a byte: os mesmos campos em outra ordem são
  outro body) responde 202 com o mesmo `{id, occurred_at}` e `Location`, mais
  `Idempotent-Replayed: true`, e republica a Publication com esse `id`. O worker deduplica: as
  Deliveries finais não saem de novo. Assim, um publish que falhou ou ficou sem confirm é
  refeito pelo replay.
- **422** `idempotency-key-reused`: a mesma chave com outro body. **409**
  `idempotency-key-in-flight`: outra requisição com a chave ainda está publicando; repita em
  alguns segundos (a trava sai depois do publish, ou vence sozinha em 30 s).
- **Replay com o original ainda em andamento**: o worker não sabe que é um replay. Uma
  Delivery que a outra cópia ainda envia (`sending`) ganha uma Attempt nova e pode sair duas
  vezes; uma Delivery em `retrying` é tentada na hora, sem esperar o atraso. Por isso, repita
  só depois de um 5xx ou de um timeout, não para "garantir".
- A chave e a impressão digital do body nunca entram em log nem no `audit_log`, e o body não
  é guardado. O job de partições do `work` apaga, a cada hora, as chaves com mais de 24 h.

**Direto na fila**: quem tem a credencial do broker publica o envelope do
[`payload.json`](payload.json) em `MESSAGES_QUEUE` (troque `project`, o `id`, um UUID que não seja o nulo, e o `occurred_at`,
que precisa estar na janela). Ninguém confere chave nem escopo ali. No Redis, a entrada tem um
campo só, `body`, com o JSON; os outros campos são ignorados. Com o `redis-cli` do container,
a senha vai em `REDISCLI_AUTH`, fora da linha de comando:

```bash
docker compose exec -T redis redis-cli -x XADD messages '*' body < payload.json
```

O worker trata cada Publication assim:

1. valida o envelope; depois confere o Project (o encontrado fica em memória, porque Project
   não é apagado) e a janela de `occurred_at`. Recusada, a mensagem vai para
   `<MESSAGES_QUEUE>.dead` com o header `x-dispatcher-reason` (no Redis, o campo `reason`), num log `warn` com o `reason` e,
   quando vieram, `project` e `publication_id`;
2. para cada Recipient × Channel de `content`, uma **Delivery**, com id derivado (UUID v5) de
   `project`, `id`, Recipient e Channel: republicar a mesma Publication (mesmo `project`, `id`
   e `occurred_at`) acha as mesmas Deliveries, e as finais não são enviadas de novo;
3. grava as Deliveries e as Attempts `sending` numa transação, chama o Provider (uma
   goroutine por Channel, as Deliveries de cada Channel em sequência, com o id da Delivery
   como `Idempotency-Key` do Resend) e grava o desfecho numa segunda transação.

| `x-dispatcher-reason` | Quando |
|---|---|
| `malformed` | o corpo não é um objeto JSON |
| `too_large` | acima de 1 MiB, numa Direct message ou num Event (o lote interno de um Flow não tem teto) |
| `unsupported_version` | `version` ausente ou diferente de 2 (uma mensagem v1, por exemplo) |
| `unknown_type` | `type` ausente ou fora dos tratados |
| `invalid` | a validação do envelope falhou |
| `unknown_project` | o `project` não existe |
| `out_of_window` | `occurred_at` fora de `agora − HISTORY_RETENTION_DAYS` até `agora + 7 dias` |
| `delivery_limit` | só no Redis: entregue mais de 20 vezes por quedas do worker (o poison); nunca grava linha em `rejected_publications`, mas conta na métrica |
| `postgres_error` | o Postgres recusou os dados (uma constraint violada, uma partição ausente), um erro que toda reentrega encontraria de novo; nunca grava linha em `rejected_publications`, mas conta na métrica |

Com `postgres_error`, o log `error` `postgres failed` do worker traz o erro do Postgres: corrija a
causa (crie a partição que falta, por exemplo) e republique a mensagem da `.dead` na fila. O
histórico parcial fica como estava, e a reentrega retoma dele, sem reenviar as Deliveries finais.
Um worker que roda antes do `migrate` manda as mensagens para a `.dead` assim (`42P01`, tabela inexistente): rode o `migrate` e republique-as.

Antes da dead-letter, o worker grava a recusa em `rejected_publications` se o `project` do
corpo existe, para quem publicou ver por quê: o `id` (se veio), o `reason` e, em `invalid`, os
erros `{field, rule}`, nunca o corpo. `malformed`, `too_large`, `unknown_project`, `delivery_limit` e
`postgres_error` não gravam nada, nem um `delivery_report` inválido (`invalid` ou `unsupported_version`), que não é
Publication. Uma reentrega da mesma mensagem pode gravar uma segunda linha, e uma falha do Postgres
ao gravar devolve a mensagem à fila e pausa o worker se for uma pane (ver abaixo), ou a manda para
a `.dead` como `postgres_error` se o Postgres recusou os dados. A listagem, com uma Project key `publish`, `manage` ou
`admin`, sempre no Project da chave:

```bash
curl -H "Authorization: Bearer $project_key" "localhost:8080/v1/rejected-publications?from=2026-01-01T00:00:00Z"
```

`from` é obrigatório (sem ele, 400) e `to` vale agora por padrão, os dois sobre `received_at`
(`from` ≤ `received_at` < `to`, em RFC 3339). A página traz `{id, received_at, publication_id,
reason, errors}`, da mais nova para a mais antiga; `publication_id` é `null` quando o `id` não
veio, e `errors` é `null` fora de `invalid`. Como todo o histórico, ela é eventual: a linha
aparece depois que o worker consome a mensagem.

| Delivery | Quando |
|---|---|
| `sent` | o Provider aceitou; a Attempt guarda o id da mensagem nele, quando ele dá um |
| `failed` `channel_not_configured` | o Project não tem o Channel, ou as credenciais dele estão ilegíveis, ou o Provider saiu do registro |
| `failed` `invalid_content` | o conteúdo do Channel tem campo que o Provider não declara, obrigatório ausente ou vazio, ou valor que não é string |
| `skipped` `recipient_not_found` | o `external_id` não está cadastrado e o Recipient não traz Address inline |
| `skipped` `missing_address` | o Recipient não tem Address no rótulo do Channel (`address_label`): nem inline, nem no cadastro. Só em Provider que exige o Address: no `discord` a Delivery segue sem menção |
| `failed` `provider_rejected` | erro permanente do Provider (no Resend, um 4xx fora o 409 e o 429, inclusive chave errada; no `discord`, um 4xx fora o 429, um Address que não é id do Discord ou conteúdo acima de 2000 caracteres) |
| `retrying` | erro transitório ou rate limit (no Resend, 409 de outra chamada em andamento com o mesmo `Idempotency-Key`, 429, 5xx, rede, timeout) com Attempts restantes: a Publication volta pela fila e a Delivery é tentada de novo |
| `failed` `attempts_exhausted` | o mesmo erro na última Attempt, ou uma Delivery achada na volta com as Attempts já gastas |
| `skipped` `flow_deleted` | só num Flow: o Flow foi apagado antes de o lote enviar a Delivery |
| `skipped` `missing_data` | só num Flow: falta um caminho `recipient.*` do `required` do Template |
| `failed` `render_failed` | só num Flow: o Template não renderiza com os dados do Recipient (chave ausente, mais de 1 MiB num campo); sem Attempt |

**Retry.** Cada Delivery tem até 8 Attempts, ou menos se o Provider declarar um máximo menor
(o Resend, o `discord` e o `fake` ficam nas 8). Uma Delivery que foi para `retrying` (log `info`
`delivery retrying`) faz a Publication voltar à fila com atraso crescente: 2, 4, …, 14 min
entre as Attempts, cerca de 1 h até o `failed` (log `warn` `delivery failed`). Na volta, as
Deliveries finais não são tocadas e as `retrying` ganham uma Attempt nova. Vale o máximo do
Provider atual do Channel: um Channel repontado para um Provider de máximo menor termina na
volta seguinte as Deliveries que já passaram dele. Uma Delivery que esgota as Attempts não
manda a Publication para a `.dead`: ela leva `ack` quando todas ficam finais, e quem quiser
reenviar publica de novo. A `.dead` recebe, além das recusas acima, a mensagem devolvida com o
`delivery-count` acima de 20 (o `delivery-limit`, com `x-death` `delivery_limit`): o retry
conta no máximo 7, e o resto vem de quedas do worker com a mensagem em mãos, ou seja, um
poison que derruba o worker repetidamente. No Redis, o poison chega à `.dead` com o campo
`reason` `delivery_limit`, pelo [reclaim](#escolha-do-broker), contando só as quedas.

**Rate limit.** O `rate_limit` de um Channel espaça os envios dele por igual (burst 1), **por
réplica** do worker: N réplicas mandam até N × a taxa, então cadastre a taxa do Provider
dividida pelo número de réplicas. Sem `rate_limit`, não há espera. Antes de gravar as Attempts,
cada Delivery do Channel reserva a sua vez, na ordem do `to`; a que esperaria mais de 5 s e as
seguintes do Channel ficam **adiadas**: não gastam Attempt, não ganham linha no histórico (a que
já existia fica como estava) e a Publication volta à fila (log `warn` `deliveries deferred`, com
`project` e `channel`). Como toda mensagem devolvida, ela espera pelo menos 2 min, então cada
volta envia cerca de 5 s de taxa. A conta de uma Publication grande num Channel lento: a 2
envios/s, 1.000 Recipients levam umas 90 voltas, mais de 3 h, contra uns 8 min no ritmo do
bucket; numa fila com outras Publications, as voltas se intercalam e o bucket não fica ocioso.
Cada réplica faz no máximo 400 chamadas simultâneas ao Provider de um mesmo Channel. A taxa
nova de um `PATCH` chega ao bucket em até 30 s, sem zerá-lo.

Um campo de uma linha (`subject`) chega ao Provider sem CR nem LF. Uma pane do Postgres (conexão,
rede, pool fechado, prazo vencido, falta de recursos, desligamento, deadlock ou conflito de
serialização) **pausa o worker**; qualquer outra falha dele vai para a `.dead` como
`postgres_error`, porque passaria no teste de conexão e pausaria o worker de novo a cada reentrega. Na pausa, a mensagem volta à fila sem gastar Attempt, o `work` para de consumir,
deixa os handlers em andamento terminarem como no SIGTERM (sem chamada nova ao Provider,
para não arriscar uma duplicata no Recipient), espera 1 s antes de fechar o channel e loga
`error` (`consumer paused`) uma vez. Ele sonda o Postgres a cada 5 s e, quando responde, loga `info` (`consumer resumed`)
e volta a consumir sozinho. Um SIGTERM durante a pausa sai na hora. O que voltou à fila na pane,
como toda mensagem devolvida, espera pelo menos 2 min. O histórico guarda desfechos,
nunca conteúdo: `publications`, `deliveries` (com o Address usado no envio), `attempts` (com o
status HTTP, o código e a mensagem do Provider, até 1 KiB), `rejected_publications` e
`flow_runs` (um por Flow que um Event acionou), cada uma particionada por dia UTC.

**Retenção.** O histórico guarda `HISTORY_RETENTION_DAYS` dias (padrão 30), para todos os
Projects. O job de partições roda em todo `work`, sob um advisory lock (menos a limpeza das
`Idempotency-Key`s, que roda depois de soltá-lo, abaixo): ao subir, antes de
consumir, esperando a réplica que já o roda (se a criação de partições falhar, o `work` não
sobe), e depois a cada hora, pulando a hora em que outra réplica o tem. Ele cria as partições
de `hoje − HISTORY_RETENTION_DAYS` até `hoje + 8` (um dia além da janela aceita, para a hora
depois da meia-noite UTC) e apaga (`DROP TABLE`) as de dias anteriores a
`hoje − HISTORY_RETENTION_DAYS`; a do dia do limite fica. Cada `CREATE` e cada `DROP` espera um
lock no máximo 5 s: uma consulta longa sobre o histórico faz o job desistir, com um log `warn`
`partition job gave up`, e a hora seguinte tenta de novo, sem derrubar o `work` (no boot, só a
desistência do `DROP` deixa o `work` subir). Outra falha da hora vira log `error`, e o `work` segue.
Depois das partições, a rodada da hora (não a do boot) solta o lock e apaga as `Idempotency-Key`s
com mais de 24 h, em lotes de 10.000 linhas, um commit por lote; uma falha no meio deixa o que já
saiu, e a hora seguinte continua.
A rodada que criou ou apagou algo loga `info` `partitions maintained`, com `created`, `dropped` e
`idempotency_keys_deleted`.

Dimensione o disco pela retenção: a 1.000 Deliveries/s, o histórico ocupa ~35–50 GB por dia,
~1–1,5 TB nos 30 dias do padrão. Baixar `HISTORY_RETENTION_DAYS` libera o disco quando o
`work` sobe de novo com o valor novo.

#### Consulta do histórico

Com uma Project key `publish`, `manage` ou `admin`, sempre no Project da chave, quem publicou
segue o `Location` do 202:

```bash
curl -H "Authorization: Bearer $project_key" "localhost:8080$location"   # a Publication
curl -H "Authorization: Bearer $project_key" "localhost:8080/v1/publications/$id/deliveries?occurred_at=$occurred_at"
curl -H "Authorization: Bearer $project_key" "localhost:8080/v1/deliveries/$delivery_id?occurred_at=$occurred_at"
```

- `GET /v1/publications/{id}`: `{id, type, name, occurred_at, received_at, recipient_count,
  delivery_counts: [{status, reason, count}], flow_runs: [{flow, template: {key, version}, status,
  reason, missing, recipient_count}]}`, com as contagens calculadas a cada chamada. `name` é o do
  Event (`null` na Direct message), e os `flow_runs` vêm por `flow` asc (`[]` na Direct message e
  no Event sem Flow); `reason` e `missing` só no `blocked`, `recipient_count` só no `expanded`;
- `GET /v1/publications/{id}/deliveries`: a página das Deliveries, por `id`, cada uma `{id,
  publication_id, occurred_at, channel, recipient: {external_id}, address, status, reason, flow,
  template: {key, version}, created_at, updated_at, reports: {delivered_at, bounced_at,
  complained_at, rejected_at}}`. `flow` (a `key`) e `template` (a versão congelada na expansão)
  vêm `null` na Direct message;
- `GET /v1/deliveries/{id}`: a Delivery, com `attempts: [{number, started_at, duration_ms,
  result, provider, provider_message_id, http_status, provider_code, error}]` por `number`
  (`[]` numa Delivery pulada). Um campo sem valor vem `null`, e o `duration_ms` de uma
  Attempt ainda `sending` também.

O `address` vem `null` para a chave `publish`, mesmo quando a Delivery teve um: ele pode ser o
Address do cadastro de Recipients, que a `publish` não lê. A `manage` e a `admin` veem o valor.
O `error` da Attempt, com o texto do Provider, aparece para todas as chaves, e o Provider pode
repetir nele o destinatário.

**Delivery reports.** O `reports` traz o que o Provider informou depois de aceitar a Delivery,
cada campo com o horário do evento no Provider, ou `null` enquanto ele não informou:

| Campo | O Provider informou que |
|---|---|
| `delivered_at` | entregou ao servidor do destinatário |
| `bounced_at` | o servidor do destinatário recusou (qualquer bounce) |
| `complained_at` | o destinatário marcou como spam |
| `rejected_at` | desistiu de enviar depois de aceitar (no Resend, `email.failed` e `email.suppressed`) |

Vale o primeiro report de cada tipo: uma repetição, um report fora de ordem ou um replay não
muda o valor. O `status` nunca muda por um report: `sent` quer dizer "aceito pelo Provider", e
uma Delivery `sent` pode ter `bounced_at`. A [rota de webhook](#delivery-reports-do-resend)
recebe os reports do Provider e os publica na fila `bulk` como `delivery_report` (um objeto
interno, como o `flow_batch`), e o worker grava cada um só na Delivery do Project e do Channel
da URL ([spec](docs/specs/delivery-reports.md)). O `Send` leva a referência que o Provider
ecoa: no Resend, a tag `dispatcher_ref` de cada e-mail.

**O histórico é eventual**: o `GET` responde 404 até o worker consumir a Publication, e
também para um `id` inexistente, que não é UUID ou de outro Project. O `occurred_at` é
opcional (o `occurred_at` da Publication, em RFC 3339 e URL-escaped, truncado para
microssegundos) e leva a busca direto à partição do dia. Sem ele, um `id` publicado de novo na fila com outro `occurred_at` responde
409 `ambiguous-id`, com os `occurred_at` em `candidates`, para repetir com um deles. O id da
Delivery deriva do `id` da Publication, então vale o mesmo para `GET /v1/deliveries/{id}`.

Quem gere o Project (chave `manage` ou `admin`; a `publish` recebe 403) varre o histórico
por período, sobre o `occurred_at` da Publication:

```bash
curl -H "Authorization: Bearer $project_key" "localhost:8080/v1/deliveries?from=2026-12-27T00:00:00Z&status=failed&channel=email"
```

`GET /v1/deliveries` devolve a página das Deliveries, por (`occurred_at`, `id`) desc, com o
item de `GET /v1/publications/{id}/deliveries`. `from` é obrigatório e `to` vale agora por
padrão (`from` ≤ `occurred_at` < `to`, em RFC 3339). Os filtros `status`, `reason`,
`channel`, `recipient` (o `external_id`), `publication` (o id) e `flow` (a `key` do Flow) se
combinam por igualdade;
não há busca pelo valor do Address. Sem `from`, com `from`/`to` fora do RFC 3339, um
`publication` que não é UUID ou um filtro com NUL ou UTF-8 inválido: 400 `validation`.

No SIGTERM, ou se a conexão com o broker cair, o `work` para de consumir e não começa
chamada nova ao Provider; as em andamento terminam (até os 15 s do Resend) e a segunda
transação grava o que houve. No SIGTERM, depois do último desfecho, ele espera 1 s antes de
fechar o channel, para o broker aplicar os últimos `nack` sem contá-los no `delivery-count`.
A Publication com tudo final leva `ack`, e o resto volta à fila,
espera pelo menos 2 min e é reenviado na reentrega, gastando uma Attempt. Num deploy ou numa
pane de Postgres, o que cada `work` tinha em mãos atrasa assim pelo menos 2 min. Com o broker perdido, o `work` sai com 1
num log `error`, e o Compose o sobe de novo. Nem o Address, nem o `external_id`, nem o
conteúdo, nem o erro do Provider entram em log.

Quem contribui escreve o `docs/api/openapi.yaml` à mão, junto com a rota: um teste
unitário falha quando uma rota não tem path no arquivo, ou um path não tem rota.

Toda listagem pagina por cursor opaco: `?limit=` (de 1 a 500, padrão 50) e a resposta
`{"data": [...], "next_cursor": "…" | null}`, cujo `next_cursor` volta em `?cursor=`
até vir `null`. O cursor vale só com os mesmos filtros: trocá-los responde 400.

Os dados ficam em volumes nomeados e sobrevivem ao `make down`. Para zerar o
ambiente (por exemplo, quando uma spec nova muda os argumentos da fila e o `work`
falha com `PRECONDITION_FAILED`, como num volume de antes do delayed retry e do
`delivery-limit` de `delivery-guarantees`, ou da dead-letter da Direct message):

```bash
make down-v
```

### Telemetria

O `serve` e o `work` abrem, além da API, uma porta interna em `TELEMETRY_ADDR` (padrão
`127.0.0.1:9090` no binário, que fora do Compose não a expõe à rede; o `compose.yml` passa
`:9090`), sem autenticação, com só duas rotas: `GET /metrics` e `GET /health`. Ela abre antes
de tudo no boot e fecha por último, e um endereço que o `net.Listen` recusa faz o processo não
subir. Os subcomandos one-shot (`migrate`, `instance-key`, `rotate-credentials` e `healthcheck`)
não a abrem. Não é rota da API: na porta 8080, `/metrics` e `/health` respondem 404.

- **`/metrics`**: formato Prometheus (pull), com os collectors de runtime Go e de processo e
  `dispatcher_build_info{version="<versão do binário>"} 1`.
- **`/health`**: readiness, com as checagens abaixo, em sequência, cada uma com 1 s de
  timeout. Responde `200 {"status":"ok"}` ou `503 {"status":"unavailable","failing":["postgres"]}`,
  com os nomes das que falham nessa ordem e sem o texto do erro. A causa de `postgres` e `broker`
  vai numa linha `health check failed` (ver [Logs](#logs)); a do `consumer`, no `consumer paused`.

| Processo | Checagem | Nome em `failing` |
|---|---|---|
| `serve` | ping no Postgres | `postgres` |
| `serve` | conexão de publish com o broker; caída, o health tenta reabri-la (no Redis, um `PING`, e o pool do go-redis reabre sozinho) | `broker` |
| `work` | ping no Postgres | `postgres` |
| `work` | consumer ativo, com as duas filas (a normal e a `bulk`) consumindo: desligado no job de partições do boot, na pausa por pane de Postgres e depois do SIGTERM | `consumer` |

O `dispatcher healthcheck` faz `GET http://127.0.0.1:<porta do TELEMETRY_ADDR>/health`, com 3 s
de timeout, e sai com 0 no 200 e com 1 em qualquer outro caso, sem imprimir nada. Só lê o
`TELEMETRY_ADDR`. É o `healthcheck` de `api` e `worker` no `compose.yml`, em forma exec
(`interval` 10 s, `timeout` 5 s, `retries` 3, `start_period` 30 s, `start_interval` 2 s), e o
`up --wait` espera os dois `healthy`. O `start_interval` exige **Docker Engine 25** ou mais novo.
O Compose não reinicia um container `unhealthy`: o estado só informa.

O `compose.yml` nunca publica a porta: um Prometheus entra na rede do Compose e raspa
`api:9090` e cada `worker`. Em dev, o `compose.dev.yml` publica a do `api` em
`127.0.0.1:9090` (`TELEMETRY_PORT` muda a porta do host) e a do `worker` numa porta efêmera do localhost, para não quebrar o
`--scale worker=N`:

```bash
curl localhost:9090/metrics
curl localhost:9090/health
curl "$(docker compose -f compose.yml -f compose.dev.yml port worker 9090)/health"   # a porta do worker
```

#### Métricas do histórico

O adapter Postgres do histórico as conta depois do commit de cada gravação, e só o que mudou
de fato: uma reentrega não conta duas vezes, um `failed` sobre uma Delivery já `sent` não conta
e uma gravação que falha não conta nada. Assim elas batem com o histórico. Saem no `/metrics`
do `worker`.

| Métrica | Tipo | Rótulos | O quê |
|---|---|---|---|
| `dispatcher_deliveries_total` | counter | `project`, `channel`, `status`, `reason` | Deliveries que entraram em cada `status` (`retrying` → `sending` conta um `sending`; o reenvio de uma `sending` depois de um crash não conta). `reason` vazio quando não há |
| `dispatcher_attempts_total` | counter | `project`, `channel`, `provider`, `result` | Attempts que saíram de `sending` para `succeeded`, `transient`, `rate_limited` ou `permanent` |
| `dispatcher_attempt_duration_seconds` | histogram | `project`, `channel`, `provider` | duração dessas Attempts (buckets 0,05 s a 30 s) |
| `dispatcher_delivery_latency_seconds` | histogram | `project`, `channel` | latência ponta a ponta na transição para `sent`: `started_at` + `duration_ms` da Attempt `succeeded` − `occurred_at` da Publication (buckets 0,1 s a 2 h). Negativa (`occurred_at` à frente do relógio do worker) não é observada |
| `dispatcher_history_batch_size` | histogram | (nenhum) | Deliveries por gravação (buckets 1 a 10000) |
| `dispatcher_history_write_seconds` | histogram | (nenhum) | duração da transação de cada gravação |
| `dispatcher_flow_runs_total` | counter | `project`, `status` | Flow runs que nasceram ou passaram de `blocked` a `expanded`, com o `status` novo |
| `dispatcher_delivery_reports_total` | counter | `project`, `channel`, `provider`, `type`, `result` | Delivery reports gravados, com o tipo (`delivered`, `bounced`, `complained`, `rejected`) em `type` e `recorded` (preencheu o campo) ou `ignored` (repetido, ou sem Delivery do Project e do Channel) em `result`. Não contam em `dispatcher_deliveries_total` |

Os valores de `status`, `reason`, `result` e `type` são os do histórico, nunca o texto do Provider.

#### Métricas do `Consumer` e do HTTP

| Métrica | Tipo | Rótulos | Processo |
|---|---|---|---|
| `dispatcher_consumer_outcomes_total` | counter | `outcome`, `queue` | `work` |
| `dispatcher_rejected_publications_total` | counter | `reason`, `queue` | `work` |
| `dispatcher_http_requests_total` | counter | `route`, `method`, `code` | `serve` |
| `dispatcher_http_request_duration_seconds` | histogram (buckets padrão do `client_golang`) | `route`, `method` | `serve` |

- **`outcome`**: o desfecho que o worker aplicou ao broker. `ack`; `retry` (uma Delivery foi
  para `retrying`); `deferred` (adiada pelo rate limit do Channel, sem linha no histórico);
  `requeued` (pane de Postgres, sobra do SIGTERM, ou dead-letter cujo publish na `.dead` falhou
  e voltou para a fila); `dead_letter`. O settle que o canal já fechado recusa não conta; no
  Redis, conta depois do `EXEC`, e um desfecho cujo `EXEC` falha não conta (o `work` sai).
- **`reason`**: uma unidade por dead-letter aplicada (publish na `.dead` confirmado e `ack` na
  original; no Redis, o `XADD` na `.dead` e o `XACKDEL` num `EXEC`), com o
  `x-dispatcher-reason` de [Direct messages](#direct-messages) (no Redis, o campo `reason`), inclusive
  `malformed`, `too_large` e `postgres_error`, que não ganham linha em `GET /v1/rejected-publications`. Conta
  toda dead-letter que o worker decide, inclusive a de um lote de Flow ou de um
  `delivery_report` inválido, que não são Publications: assim, no RabbitMQ, a profundidade da
  `.dead` menos a soma da métrica continua sendo o poison. No Redis, conta também o poison,
  `delivery_limit`, que também não ganha linha. O log separa o report (`delivery report
  dead-lettered`).
- **`queue`**: a fila de onde a mensagem veio, `default` (`MESSAGES_QUEUE`) ou `bulk`.
- **`route`**: o template da rota (`/v1/publications/:id`), nunca o caminho com os valores; uma
  rota inexistente é `unmatched`. **`method`**: um dos nove métodos padrão, ou `other`.
  **`code`**: o status da resposta. Uma vez por request, depois do handler.

#### Backlog e poison

No Redis, ver [abaixo](#backlog-no-redis). A profundidade das filas e o poison vêm do próprio RabbitMQ, pelo plugin `rabbitmq_prometheus`
da imagem oficial, na porta 15692 (não publicada: o Prometheus a alcança pela rede do Compose,
em `rabbitmq:15692`). Conferido no RabbitMQ 4.3:

- **Backlog**: `GET /metrics` traz `rabbitmq_queue_messages`, a soma de todas as filas. A
  profundidade por fila, a normal, a `bulk` e a `.dead`, sai de
  `GET /metrics/detailed?family=queue_coarse_metrics`, em
  `rabbitmq_detailed_queue_messages{vhost="/",queue="messages.bulk"}` (e `_ready`/`_unacked`).
- **Poison**: a mensagem que estoura o `x-delivery-limit` (20) vai para a `.dead` pelo broker,
  sem passar pelo worker, e não conta em `dispatcher_rejected_publications_total`. Ela aparece em
  `rabbitmq_global_messages_dead_lettered_delivery_limit_total{queue_type="rabbit_quorum_queue",dead_letter_strategy="at_most_once"}`,
  no `/metrics` padrão. A `.dead` recebe o poison das duas filas e não tem dead-letter própria,
  então todo incremento é poison da normal ou da `bulk`: o contador soma as duas. A profundidade
  da `.dead` soma as duas origens, a dead-letter do worker e o poison: enquanto ninguém a drena, ela
  menos a soma de `dispatcher_rejected_publications_total` dos workers é o poison.

```bash
docker run --rm --network <projeto>_default curlimages/curl -s rabbitmq:15692/metrics
docker run --rm --network <projeto>_default curlimages/curl -s "rabbitmq:15692/metrics/detailed?family=queue_coarse_metrics"
```

##### Backlog no Redis

O Redis não tem exporter no Compose (o Prometheus implantado está fora do v2). O
[`redis_exporter`](https://github.com/oliver006/redis_exporter), com
`--check-streams=messages,messages.bulk`, expõe o tamanho e o `lag` de cada stream. À mão:

- **Backlog**: `XINFO GROUPS <stream>`, com o `lag` (ainda não lido) e o `pending` (em mãos),
  e `ZCARD <stream>.delayed`, as mensagens esperando o atraso;
- **Dead-letter**: `XLEN messages.dead`, inspecionada com `XRANGE` (cada entrada traz `body` e
  `reason`) e apagada com `XDEL`. A dead-letter feita pelo worker conta em
  `dispatcher_rejected_publications_total`;
- **Poison**: sem exporter, é o `dispatcher_rejected_publications_total{reason="delivery_limit"}`,
  que o `work` conta ao mandar para a `.dead` a mensagem entregue mais de 20 vezes.

```bash
docker compose exec redis redis-cli XINFO GROUPS messages
docker compose exec redis redis-cli ZCARD messages.delayed
docker compose exec redis redis-cli XRANGE messages.dead - + COUNT 10
docker compose exec redis redis-cli XDEL messages.dead <id>
```

### Em produção

O prod usa o `compose.yml` e o arquivo do broker (`compose.rabbitmq.yml` ou
`compose.redis.yml`), pelo `COMPOSE_FILE` do `.env`, com a imagem publicada no GHCR. Ele é
seguro por padrão:

- não há senha padrão: o Compose recusa subir sem `POSTGRES_PASSWORD`, a senha do broker
  escolhido (`RABBITMQ_PASSWORD` ou `REDIS_PASSWORD`), `CREDENTIALS_KEY` e `DISPATCHER_VERSION`,
  que fixa a versão e impede que um `pull` traga uma migration nova sem querer;
- Postgres, management e a porta de telemetria nunca são publicados no host;
- cada serviço do dispatcher recebe só as variáveis que lê, declaradas no `compose.yml`:
  as senhas da infra ficam no Postgres e no broker, e a `CREDENTIALS_KEY` só na `api` e no
  `worker`;
- a API é publicada só em `API_BIND`, `127.0.0.1` por padrão, para o proxy reverso
  com TLS no mesmo host. Com o proxy em outra máquina, use `API_BIND=0.0.0.0`, por
  decisão de quem opera: a API fica aberta sem TLS para a rede;
- o broker, AMQP (5672) ou Redis (6379), é publicado só em `BROKER_BIND`, `127.0.0.1` por
  padrão, na porta `BROKER_PORT` do host (vazia, a do broker). Com `0.0.0.0`, a fila direta fica aberta para a rede, por decisão de quem opera.

```bash
for f in compose.yml compose.rabbitmq.yml compose.redis.yml; do
  curl -O https://raw.githubusercontent.com/felipemaejima/message-dispatcher/main/$f
done
curl -o .env https://raw.githubusercontent.com/felipemaejima/message-dispatcher/main/.env.example
# escolha o BROKER e preencha DISPATCHER_VERSION, as senhas (openssl rand -hex 32) e a CREDENTIALS_KEY (openssl rand -base64 32)
docker compose pull && docker compose up -d
```

Para atualizar, troque o `DISPATCHER_VERSION` e repita o último comando: o `migrate`
roda antes da `api` e do `worker` novos subirem, e a API fica alguns segundos fora enquanto
o container troca. As senhas entram nas URLs que o `compose.yml` monta,
sem escape: use as hexadecimais. O Postgres é sempre o serviço `postgres` do
`compose.yml`: Postgres gerenciado não é suportado. A imagem dele precisa ser **Postgres 18**
ou mais novo (as métricas do histórico usam o `RETURNING old.…, new.…` do 18).

**Broker gerenciado**: para um RabbitMQ ou um Redis de fora, troque a linha do `.env` para
`COMPOSE_FILE=compose.yml` e defina nele o `BROKER` e a URL (`RABBITMQ_BROKER_URL`, ou
`REDIS_URL` em `redis://` ou `rediss://`). Nenhum arquivo de broker é lido, então nenhum
serviço de broker sobe e nenhuma senha de broker é cobrada.

O TLS fica fora do Compose: ponha um proxy reverso (Caddy, nginx, Traefik) na frente
da API, apontando para `127.0.0.1:8080` (o `API_PORT`). Um proxy em outra máquina
precisa de `API_BIND=0.0.0.0`. O TLS do broker é de quem opera.

**Backup** do Postgres, com a instância no ar:

```bash
docker compose exec -T postgres pg_dump -U app app > backup.sql
```

Ou, com a instância parada, um snapshot do volume `postgres`.

### Migrations

`dispatcher migrate` aplica as migrations pendentes no `DATABASE_URL` e sai: rode-o
antes de subir a versão nova. Nenhum outro subcomando migra no boot. Dois `migrate`
ao mesmo tempo se revezam por um lock de sessão no Postgres. A versão aplicada fica na
tabela `goose_db_version`.

Para quem contribui, as migrations ficam em `internal/providers/postgres/migrations/`,
em SQL, só para frente (`-- +goose Up`), com prefixo de zeros à esquerda
(`001_tenancy.sql`). Valem as regras de **expand/contract**:

- toda migration é compatível com o binário anterior, porque o `migrate` roda com a
  versão antiga ainda de pé;
- o que é destrutivo (apagar ou renomear coluna, tabela, restrição nova sobre dado
  antigo) só entra no release seguinte, depois que nenhum binário em uso depende do
  que sai.

O teste de integração do `migrate` cria e apaga um banco próprio no servidor do
`DATABASE_URL`, o Postgres do `make up`.

As queries ficam em `internal/providers/postgres/queries/`, e o sqlc gera o Go delas em
`internal/providers/postgres/db/`, lendo o schema das migrations. Mudou query ou
migration, rode `make sqlc` e commite o gerado: o `make ci` falha se ele estiver velho.
O `serve`, o `work`, o `instance-key` e o `rotate-credentials` abrem um `pgxpool` só por processo, a partir do `DATABASE_URL`.

### Logs

`slog` JSON no stdout, uma linha por evento, chaves em snake_case, nível mínimo por `LOG_LEVEL`
(padrão `info`). Toda linha leva `time`, `level`, `msg`, `cmd` (o subcomando: `serve`, `work`,
`migrate` ou `rotate-credentials`) e `version` (a do binário). O `instance-key` e o
`healthcheck` não logam.

- **Worker**: as linhas de uma Publication levam `project` e `publication_id`, a chave que liga a
  API ao worker, e as de uma Delivery acrescentam `delivery_id`, `channel`, `provider`, `attempt`
  (o número) e `reason`, quando há. Na expansão de um Event, as linhas de um Flow acrescentam
  `flow_run_id` e `flow` (a `key`). Um erro do Provider aparece só por `http_status` e
  `provider_code`, nunca pelo texto, que fica no histórico. O campo `error` é só de erro de
  infraestrutura (Postgres, broker, decifragem).
- **Boot**: `topology declared`, com `queue`, depois que o broker declara as filas; `api started`
  com `addr` (a da API) e `telemetry_addr`, e `worker started` com `queue` e `telemetry_addr`.
- **`/health`**: uma checagem de `postgres` ou `broker` que passa a falhar escreve uma linha
  `health check failed`, nível `error`, com `check` e `error`, uma vez por pane: as sondagens
  seguintes não repetem, e só depois de uma sondagem ok a próxima falha loga de novo. A falha do
  boot, antes de o processo abrir o pool ou o broker, não loga.
- **API**: uma linha `request` por request, com `request_id` (o `X-Request-Id`), `method`,
  `route` (o template, como `/v1/publications/:id`, ou `unmatched`), `status`, `duration_ms` e,
  com a chave autenticada, `key_id` e `project`. Na rota de webhook, que não tem chave, leva
  `project` e `channel` só depois que o Channel foi achado: um segmento fora da regra ou
  inexistente não entra no log. Um 500 ou um 503 leva o erro interno em `error`. Um panic
  escreve, ao lado, uma linha `panic` com `request_id`, `panic` e `stack`.

| Nível | O quê |
|---|---|
| `debug` | request 2xx; Delivery `sent` ou `skipped`; cada Attempt (`attempt`, com o `result`); Flow expandido, com `recipient_count`; Delivery report `recorded` ou `ignored` (`delivery report recorded`/`delivery report ignored`, com `project`, `channel`, `delivery_id` e `type`); report descartado na rota de webhook, sem referência legível (`delivery report discarded`, com `project`, `channel` e `provider`) |
| `info` | boot (`api started`, `worker started`, com as portas), `topology declared`, desligamento; rodada do job de partições que criou ou apagou algo; `rotate-credentials` com as contagens; `consumer resumed`; request 4xx; Delivery que vai para `retrying` |
| `warn` | Delivery `failed`; dead-letter, com `reason` (a de um `delivery_report` é `delivery report dead-lettered`); adiamento por rate limit, com `project` e `channel`; Flow `blocked` (`flow blocked`, com `flow_run_id` e `missing`); lote que o broker não aceitou; corpo de webhook assinado que a API não entende (`webhook body not understood`, com `project`, `channel` e `provider`: o formato do Provider mudou); volta do atraso do Redis que falhou (`delayed messages not moved`, com `queue` e `error`) |
| `error` | Postgres ou broker fora (`health check failed` uma vez por pane, `consumer paused` uma vez por pausa, a conexão do broker perdida); credencial que nenhuma chave decifra, com `project` e `channel`; request 5xx e panic |

No padrão (`info`), o sucesso por unidade não aparece. Nunca entram em log, em nenhum nível: o
Address, o `external_id` e os `attributes` do Recipient; `content`, `data` e o corpo da
Publication; as chaves e o header `Authorization` (o `key_id` entra); `credentials`, `settings`,
`CREDENTIALS_KEY` e `CREDENTIALS_KEY_PREVIOUS`; os bodies de request e response, o caminho cru e
a query string; o valor do `Idempotency-Key` e a impressão digital; o texto do erro do Provider;
o corpo do webhook, os headers de assinatura e o `webhook_secret`.

### Comandos disponíveis

`make help` lista todos. Os principais:

| Comando | Descrição |
|---|---|
| `make up` | Sobe infra, `migrate`, `api` e `worker`, construídos do fonte |
| `make down` | Derruba o ambiente (os volumes ficam) |
| `make down-v` | Derruba o ambiente e apaga os volumes |
| `make logs` | Acompanha os logs dos serviços |
| `make migrate` | Roda o `migrate` |
| `make instance-key ARGS=…` | Roda o `instance-key` (`ARGS=create`, `list` ou `"revoke <id>"`) pelos arquivos Compose do `make up` |
| `make rotate-credentials` | Roda o `rotate-credentials` (rotação da `CREDENTIALS_KEY`) pelos arquivos Compose do `make up` |
| `make sqlc` | Gera o código do sqlc (imagem `sqlc/sqlc` fixada) |
| `make test` | Testes unitários com o race detector (`-race`, sem rede) e os testes dos scripts do bench (`bench/*_test.sh`, bash e awk no host) |
| `make test-integration` | Testes de integração na rede do Compose (exige `make up`; com `RESEND_API_KEY`, envia e-mail real) |
| `make bench S=…` | Benchmark num projeto Compose à parte (ver [Benchmark](#benchmark)); leva dezenas de minutos |
| `make ci` | Roda localmente o que o job `check` do CI roda |
| `make build` | Compila o binário local |
| `make shell` | Shell no container Go |

O Go do `Makefile` roda em container `golang:1.27`, fora da rede do host. Só o
`make test-integration` entra na rede do Compose, com o `.env` (se existir), a `DATABASE_URL` e
a URL do broker escolhido como o Compose as monta (ou as do `.env`, se definidas): os testes
do adapter do outro broker pulam. Ele não usa as
portas publicadas: dois `make up` ao mesmo tempo (worktrees paralelos) só precisam de
`API_PORT`, `BROKER_PORT`, `POSTGRES_PORT`, `RABBITMQ_MANAGEMENT_PORT` e `TELEMETRY_PORT`
diferentes em cada um.

### Benchmark

O jeito reproduzível de medir o pipeline e o gate da `v2.0.0` ([spec](docs/specs/benchmark.md)). Nada disso roda no CI, salvo os testes dos scripts (`bench/*_test.sh`), que o `make test` roda.

```bash
make bench S=s1                                  # 3 rodadas do S1 no perfil de referência
make bench S=s1 RUNS=1 PRELOAD=5000              # um smoke curto
make bench S=s2                                  # o gate: 3 rodadas a 1.000/s, 2 min de aquecimento e 10 min de patamar
make bench S=s2 RUNS=1 RATE=150 WARMUP=20 PLATEAU=60   # um smoke curto do S2 (não vale como gate)
make bench S=s5                                  # 3 Channels por Publication, drenagem
make bench S=s6                                  # o S2 com 10% de erro: o custo do retry
make bench S=s7                                  # chegada acima do rate limit, depois a drenagem
make bench S=s1 INDEXES=pk                       # o S1 sem os três índices secundários de deliveries (o custo deles)
make bench S=s8 RATE=900                         # o Postgres sob carga longa, a 90% da taxa do gate (uns 95 min por rodada)
make bench S=s9                                  # as contagens de GET /v1/publications/{id} com 2M Deliveries
```

| Parâmetro | Padrão | O quê |
|---|---|---|
| `S` | obrigatório | o cenário: `s1` (Direct message, drenagem), `s2` (Direct message, chegada pela API: o gate), `s5` (1 Recipient × 3 Channels, drenagem), `s6` (o S2 com `error_rate` 0,1), `s7` (Publications de 100 Recipients num Channel com `rate_limit` 100), `s8` (o Postgres sob carga longa) ou `s9` (as contagens de uma Publication de 2M Deliveries). Sem `S`, ou com um desconhecido, lista os cenários e sai com 2 |
| `WORKERS` | 1 | réplicas do `worker` |
| `WORKER_CPUS` | 2 | vCPUs de cada réplica (`cpus`) |
| `WORKER_MEMORY` | `1g` | memória de cada réplica (`mem_limit`) |
| `RUNS` | 3 | rodadas, cada uma do zero; vale a mediana das válidas |
| `PRELOAD` | 300.000 × `WORKERS`, 100.000 × `WORKERS` no S5 (2.000 × `WORKERS` no `1m`, que o S5 recusa) | Publications pré-carregadas, nos cenários de drenagem |
| `PAYLOAD` | `1k` | o tamanho do `content`: `1k`, `64k` ou `1m` |
| `RATE` | 1.000 no S2 e no S6, 200 no S7; obrigatório no S8 | Deliveries/s, nos cenários de chegada, um inteiro positivo (outro valor sai com 2 antes de subir o projeto) (no S7, `RATE`/100 Publications/s de 100 Recipients). No S8, 90% da taxa do gate (900), e a semente tem `RATE` × 86.400 chaves |
| `WARMUP` / `PLATEAU` | 120 / 600 (480 / 600 no S6, 120 / 3.900 no S8) | segundos de aquecimento e de patamar do S2, do S6 e do S8; no S7, `PLATEAU` é a duração da chegada, sem aquecimento. Outros valores só encurtam um smoke, e o `summary.txt` avisa |
| `INDEXES` | `all` | `pk` apaga os três índices secundários de `deliveries` depois do `migrate`, para medir o custo deles na inserção (no S1) |

- **Projeto à parte**: o bench sobe os arquivos do `make up` (`compose.yml`, `compose.rabbitmq.yml`, `compose.dev.yml` e `compose.rabbitmq.dev.yml`) e, por último, `bench/compose.bench.yml` com `-p dispatcher-bench`, com rede e volumes próprios, e não publica nenhuma porta. Ele roda com ou sem o `make up` no ar e nunca toca os dados dele; ao sair, derruba o próprio projeto com `down -v`. O build regrava a imagem `ghcr.io/felipemaejima/message-dispatcher:dev`, a mesma do `make up`. Exige **Docker Compose 2.24** ou mais novo (o `!reset` do overlay).
- **Só RabbitMQ**: com `BROKER=redis`, o `make bench` sai com 2 antes de subir o projeto; o S1 no Redis chega com o [ticket dele](docs/specs/benchmark.md#s1-no-redis-ticket-8).
- **Carga no host**: o bench ocupa a máquina por dezenas de minutos, e outra carga no host distorce a medida.
- **Uma rodada**: sobe o projeto do zero com o `worker` em 0, cria a Instance key, monta o Project `bench` pela API, pré-carrega a fila pelo k6 (`grafana/k6:2.4.0`, pelo endpoint de publish do management), sobe as réplicas, confere os limites delas (um `cpus` ou `mem_limit` diferente do pedido aborta) e amostra `docker stats` e a fila a cada 10 s até ela esvaziar. A espera pela fila vazia, e a do `DELETE` do S8, têm teto de 2 h: no teto, o script aborta com a mensagem e derruba o projeto. No S2, as réplicas sobem junto com o projeto, o k6 publica Direct messages em `POST /v1/direct-messages` a `RATE`/s (aquecimento e patamar, `constant-arrival-rate`) e o script espera a fila esvaziar; um threshold do k6 violado não interrompe a rodada. O S6 é o S2 com o Channel `fake` em `error_rate` 0,1, e espera só 30 s depois da chegada, sem esperar a cauda do retry: as medidas dele são do patamar. O S7 publica Publications de 100 Recipients num Channel com `rate_limit` 100 e espera a fila esvaziar, contando as mensagens em espera do `nack`. No S8, depois do boot do `worker`, o `bench/sql/s8-seed.sql` semeia `RATE` × 86.400 chaves de idempotência vencidas (um Project `bench-seed` próprio), e o k6 faz o S2 com um `Idempotency-Key` novo em cada `POST` até o primeiro tick do job horário (uma hora depois do boot) cair no patamar; o script espera o `DELETE` das chaves terminar antes do relatório, e aborta se a semente empurrar o patamar para depois do tick. No S9, o `bench/sql/s9-seed.sql` semeia uma Publication do Project `bench` com 2M Deliveries, o script liga o `auto_explain` e o k6 faz 20 `GET /v1/publications/{id}` em sequência. Um `worker` com OOM ou restart marca a rodada como inválida. O `bench/sql/report.sql` calcula a vazão pelo histórico.
- **Brutos** em `bench/results/<aaaammddThhmmssZ>-<cenário>/` (fora do git): o `summary.txt`, com a tabela por rodada e a mediana, e por rodada `params.txt`, `k6-summary.json` (no S2, no S6, no S7, no S8 e no S9, também o `k6.txt`; no S7, o `minutes.txt`), `stats.csv`, `queue.csv`, `limits.txt` e `report.txt` (no S8, com as medidas do `bench/sql/s8-report.sql`). O S8 e o S9 gravam também `seed.txt` (a duração da semente), e o S8 o `worker.log`, o S9 o `postgres.log`, de onde sai o plano. O S1 e o S5 avisam quando a drenagem dura menos de 2 min: aumente o `PRELOAD`.
- **S5, S6 e S7** ([spec](docs/specs/benchmark.md#s5-s6-e-s7)): o `summary.txt` do S5 tem as colunas do S1 (`sent` esperado: 3 × `PRELOAD`). O do S6 traz `sent_per_s` e `attempts_per_s` do patamar e `worker_ms`/`postgres_ms`, os ms de CPU por Delivery `sent` no patamar. O do S7 traz `sent`, `drain_s`, `sent_per_s`, `messages_max`, `worker_ms`/`postgres_ms` da rodada inteira e `accepted` (as Publications aceitas com `202`), e por rodada a tabela por minuto (`sent_per_s` contra o `rate_limit` e a maior `messages`). A base do S2 para comparar a CPU sai de uma rodada do S2 já feita, com o `bench/cpu.awk` ([como](docs/specs/benchmark.md#s5-s6-e-s7)). A calibração do semáforo edita `channelSlots` (`internal/application/channel_cache.go`) numa branch e roda o S1 e o S5 em cada valor.
- **Gate**: 1.000 Deliveries `sent`/s por réplica, medido no S2 (a vazão, a fila estável, o `dropped_iterations` 0, o p99 ponta a ponta < 1 s e o p99 da API < 100 ms; ver o [critério](docs/specs/benchmark.md#critério-do-gate)). O `summary.txt` do S2 traz `sent`, `sent_per_s`, `ready_max`, `dropped`, `p99_ms` e `api_p99_ms` por rodada e na mediana das válidas, um `pass`/`fail` por critério (`throughput`, `queue`, `open_model`, `e2e`, `api`) e a linha `gate: aprovado` ou `gate: reprovado (<critérios>)`; com menos de 3 rodadas válidas, `gate: inconclusivo (<n> rodada(s) valida(s); o gate vale na mediana de 3)`. Valor ausente sai `-` e reprova.
- **S8 e S9**: o `summary.txt` do S8 traz, por rodada e na mediana, a vazão, o p99 da API no patamar, no minuto do tick e no resto (e por minuto nos dez desde o tick), o `DELETE` das chaves vencidas (tempo e linhas), o WAL por Delivery, o tamanho dos índices e as tuplas mortas e a taxa HOT de `deliveries` e `attempts` ([S8](docs/specs/benchmark.md#s8-e-s9)). O do S9 traz os `GET` conferidos, o p50 e o p99, e o plano da contagem que o `auto_explain` registrou.
- **Registros**: a rodada que muda ou confirma uma decisão vira um registro em `docs/benchmarks/<aaaa-mm-dd>-<cenário>.md`, escrito à mão a partir do `summary.txt`, com o hardware, o commit, os parâmetros, os números e a leitura.

---

## Formato do Payload

Uma fila, um objeto JSON: a **Publication** no envelope v2. A Direct message, como ela fica
na fila (o `payload.json`):

```json
{"version": 2, "type": "direct_message", "project": "acme",
 "id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b", "occurred_at": "2026-12-27T14:03:00.123456Z",
 "content": {"email": {"subject": "Hello", "html": "<h1>World!</h1>"}},
 "to": [{"external_id": "u1", "addresses": {"email": "email@domain.com"}}]}
```

| Campo | Regra |
|---|---|
| `version` | `2`. Ausente ou outro valor: dead-letter `unsupported_version` |
| `type` | `direct_message`, ou `event` (abaixo). Outro valor: dead-letter `unknown_type` |
| `project` | slug de um Project existente |
| `id` | UUID |
| `occurred_at` | RFC 3339, truncado para microssegundos, dentro da janela `agora − HISTORY_RETENTION_DAYS` até `agora + 7 dias` |
| `content` | por nome de Channel (`^[a-z0-9-]{1,64}$`), um objeto com o conteúdo que o Provider do Channel declara (`GET /v1/providers`); pelo menos 1 Channel |
| `to` | de 1 a 1.000 Recipients |

Um **Recipient** tem `external_id` (até 255 caracteres, sem caractere de controle, nem `.` ou `..`, único no
`to`), `addresses` (por rótulo de Address, `^[a-z][a-z0-9_]{0,63}$`, uma string não vazia e sem caractere de controle) ou
os dois; `attributes` (objeto) e `save` (booleano, exige `external_id`) vão para o cadastro
pelo `save` (ver [Recipients](#recipients)). Em cada Channel, o Recipient recebe o Address inline
no rótulo do Channel; sem ele, o Address cadastrado do seu `external_id` nesse rótulo. O inline
vence o cadastrado só no rótulo que traz, e a Delivery guarda em `address` o valor usado. O
worker só consulta o cadastro, numa query por Publication, pelos `external_id` sem Address
inline em algum rótulo, e um Recipient sem `external_id` nunca o consulta. A Publication vai até 1 MiB serializada. Na fila, um
campo desconhecido é ignorado; na API, responde 400.

O **Event** troca `content` e `to` por:

```json
{"version": 2, "type": "event", "project": "acme",
 "id": "0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b", "occurred_at": "2026-12-27T14:03:00.123456Z",
 "name": "order.paid", "data": {"order_id": 123},
 "to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}, "save": true}]}
```

| Campo | Regra |
|---|---|
| `name` | `^[a-z0-9][a-z0-9._-]{0,127}$` |
| `data` | objeto opcional, padrão `{}`; arrays e objetos até 1.000 elementos ou chaves |
| `to` | opcional, de 0 a 1.000 Recipients, com as regras acima; os `attributes` inline valem também para o envio |

---

## Extensibilidade

Para adicionar uma nova implementação, basta criar um novo provider respeitando o contrato definido nos `ports` e ligá-lo no `cmd/main.go`.

### Novo notifier (serviço de disparo)

Crie uma pasta em `internal/providers/notifiers/<nome>/` implementando a interface `ports/notifier.go` (`Fields`, `ValidateChannel`, `Send` com a configuração do Channel e `ParseReports`, que verifica e traduz o webhook do Provider, ou devolve `domain.ErrNoReports` se ele não emite reports) e registre-o na função `notifiers` do `cmd/main.go`, pelo nome do Provider. Exemplos de notifiers que podem ser adicionados:

- WhatsApp
- SMS
- Slack
- Telegram
- Push Notification

### Novo broker de filas

Crie uma pasta em `internal/providers/brokers/<nome>/` implementando as interfaces `ports/publisher.go` e `ports/consumer.go`, com as métricas e o `OutcomeLabel` de `brokers/metrics`, e ligue-a nos `switch` do `cmd/main.go`. Exemplos de brokers que podem ser adicionados:

- Apache Kafka
- AWS SQS
- Google Pub/Sub

---

## Variáveis de Ambiente

| Variável | Descrição |
|---|---|
| `DISPATCHER_VERSION` | Tag da imagem no `compose.yml`, obrigatória: a publicada no GHCR (`2.0.0`, `2.0` ou `2`). Vazia, o `make up` usa `dev`, construída do fonte |
| `API_PORT` | Porta da API no host (padrão `8080`) |
| `API_BIND` | Interface em que a API é publicada (padrão `127.0.0.1`; `0.0.0.0` abre para a rede, sem TLS) |
| `BROKER` | `rabbitmq` (padrão) ou `redis`, lida por `serve` e `work`; outro valor faz os dois não subirem. No Compose, vem do arquivo do broker (ver [Escolha do broker](#escolha-do-broker)) |
| `COMPOSE_FILE` | `compose.yml:compose.${BROKER}.yml`, pronta no `.env.example`: o Compose carrega só o arquivo do broker escolhido. Não mexa, salvo com broker gerenciado (`compose.yml`) |
| `BROKER_BIND` | Interface em que o broker é publicado, AMQP (5672) ou Redis (6379) (padrão `127.0.0.1`) |
| `BROKER_PORT` | Porta do broker no host (padrão `5672` no RabbitMQ, `6379` no Redis) |
| `POSTGRES_PORT`, `RABBITMQ_MANAGEMENT_PORT`, `TELEMETRY_PORT` | Só no `make up`: portas do Postgres, do management e da telemetria do `api` no localhost (padrão `5432`, `15672` e `9090`) |
| `POSTGRES_PASSWORD`, `RABBITMQ_PASSWORD`, `REDIS_PASSWORD` | Senhas da infra: a do Postgres sempre, a do broker só com ele escolhido (`compose.rabbitmq.yml` ou `compose.redis.yml`); o `make up` usa `app` |
| `DATABASE_URL` | Montada pelo `compose.yml` (`postgres://app:<senha>@postgres:5432/app`), sem sobrescrita: o Postgres é sempre o interno. Não vai no `.env`. Obrigatória no `migrate`, no `serve`, no `work`, no `instance-key` e no `rotate-credentials` fora do Compose |
| `RABBITMQ_BROKER_URL` | Opcional: sobrescreve a URL do RabbitMQ que o `compose.rabbitmq.yml` monta (`amqp://app:<senha>@rabbitmq:5672/`). Obrigatória no `serve` e no `work` com `BROKER=rabbitmq` fora do Compose |
| `REDIS_URL` | Opcional: sobrescreve a URL do Redis que o `compose.redis.yml` monta (`redis://:<senha>@redis:6379/0`), em `redis://` ou `rediss://`. Obrigatória no `serve` e no `work` com `BROKER=redis` fora do Compose |
| `MESSAGES_QUEUE` | Nome da fila em que o `serve` publica e que o `work` consome (padrão `messages`); dele derivam a `<MESSAGES_QUEUE>.bulk`, que o `work` também consome, e a dead-letter das duas, `<MESSAGES_QUEUE>.dead`; no Redis, também os sorted sets do atraso, `<MESSAGES_QUEUE>.delayed` e `<MESSAGES_QUEUE>.bulk.delayed` |
| `HISTORY_RETENTION_DAYS` | Dias de histórico, só no `work`: inteiro ≥ 1, padrão `30`; vazia vale o padrão, e um valor inválido faz o `work` não subir. O `work` apaga a cada hora o que passou dela; disco em [Direct messages](#direct-messages) |
| `TELEMETRY_ADDR` | Endereço da porta interna de `/metrics` e `/health` no `serve` e no `work` (padrão `127.0.0.1:9090` no binário, `:9090` no `compose.yml`). O `compose.yml` nunca a publica; o `healthcheck` lê só ela |
| `LOG_LEVEL` | Nível do log: `debug`, `info`, `warn` ou `error` (padrão `info`) |
| `CREDENTIALS_KEY` | Chave de cifragem das credenciais de Channel, 32 bytes em base64 (`openssl rand -base64 32`). Obrigatória no `serve`, no `work`, no `rotate-credentials` e no `compose.yml`; o `make up` usa a de dev. Perdê-la invalida as credenciais gravadas |
| `CREDENTIALS_KEY_PREVIOUS` | Opcional, só durante a rotação: a chave anterior, tentada quando a atual não decifra e recifrada pelo `rotate-credentials`. Vazia conta como ausente |
| `FAKE_PROVIDER_ENABLED` | `true` (exatamente) liga o Provider `fake` no `serve` e no `work`; com outro valor ou ausente, ele não existe. Ligado no `compose.dev.yml`; o `compose.yml` não o repassa |
| `RESEND_API_KEY`, `RESEND_TEST_FROM`, `RESEND_TEST_TO` | Só do `make test-integration`: com a chave, o teste do Resend envia um e-mail real de `RESEND_TEST_FROM` para `RESEND_TEST_TO`; sem ela, pula. Nenhum subcomando as lê |

---

## Licença

Este projeto está sob a licença MIT.

---

Desenvolvido por [Felipe Maejima](https://github.com/felipemaejima)
