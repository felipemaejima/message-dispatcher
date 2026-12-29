# message-dispatcher

Um **processador de filas extensível** escrito em Go para despachar mensagens por múltiplos serviços de comunicação.

A ideia central do projeto é a **plugabilidade**: tanto o broker de filas quanto os serviços de disparo são implementações intercambiáveis. Novos brokers (Kafka, SQS, etc.) e novos serviços de disparo (WhatsApp, SMS, Slack, etc.) podem ser adicionados sem alterar o núcleo da aplicação.

Atualmente implementados:
- **Consumer (broker):** RabbitMQ
- **Notifier (disparo):** Resend (e-mail)

---

## Como funciona

```
[ Provider: Consumer ]  →  [ Application ]  →  [ Provider: Notifier ]
   (ex: RabbitMQ)            dispatcher.go        (ex: Resend, WhatsApp,
                             roteia pelo            SMS, Slack...)
                             campo "channel"
```

1. O consumer (provider) se conecta ao broker e fica aguardando mensagens
2. Ao receber uma mensagem, repassa para o `dispatcher` na camada de aplicação
3. O dispatcher lê o campo `channel` do payload e roteia para o notifier correspondente
4. O notifier (provider) executa a entrega pelo serviço configurado

---

## Estrutura do projeto

O projeto segue a **Arquitetura Hexagonal (Ports & Adapters)**: o domínio e a lógica de aplicação são completamente isolados das implementações externas. Novos brokers ou serviços de disparo são adicionados apenas criando um novo provider — sem alterar nada no núcleo.

```
message-dispatcher/
├── compose.yml                             # Prod: infra, migrate, api e worker pela imagem publicada
├── compose.dev.yml                         # Overlay de dev: build do fonte, portas no localhost, Provider fake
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
│   │   ├── channel_cache.go                # Cache de Channels do worker: 30 s por réplica, uma query por miss
│   │   ├── channels.go                     # Cria, altera e apaga (com a linha de auditoria), lê e lista os Channels
│   │   ├── dispatcher.go                   # Orquestra o roteamento das mensagens
│   │   ├── instance_keys.go                # Cria, lista e revoga Instance keys
│   │   ├── project_keys.go                 # Emite, lista e revoga Project keys (com a linha de auditoria)
│   │   └── projects.go                     # Cria (com a linha de auditoria) e lista os Projects
│   ├── domain/
│   │   ├── audit.go                        # Entrada e item da auditoria, e o ator de uma escrita
│   │   ├── channel.go                      # Channel e as regras de name e address_label
│   │   ├── field_errors.go                 # Erros de entrada por campo e a configuração que o Provider recusa
│   │   ├── key.go                          # Formato, hash, prefix e escopo das chaves
│   │   ├── notification.go                 # Entidade central do domínio
│   │   ├── project.go                      # Project e a regra do slug
│   │   └── provider.go                     # Campos que um Provider declara e a checagem declarativa
│   ├── ports/
│   │   ├── audit_log.go                    # Interface: leitura da auditoria
│   │   ├── channels.go                     # Interface: persistência dos Channels
│   │   ├── consumer.go                     # Interface: broker de filas
│   │   ├── keys.go                         # Interface: persistência das chaves
│   │   ├── notifier.go                     # Interface: serviço de disparo
│   │   ├── projects.go                     # Interface: persistência dos Projects
│   │   └── portstest/                      # Fakes em memória dos ports, para os testes unitários
│   └── providers/
│       ├── http/                           # A API (Gin), subcomando serve
│       ├── consumers/
│       │   └── rabbitmq/
│       │       ├── consumer.go             # Implementação: RabbitMQ
│       │       └── consumer_integration_test.go
│       ├── notifiers/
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
│           ├── keys.go                     # Pool (pgxpool) e implementação do port de chaves
│           ├── projects.go                 # Implementação do port de Projects
│           ├── migrations/                 # Migrations SQL embutidas no binário
│           ├── queries/                    # Queries SQL que o sqlc lê
│           └── db/                         # Código gerado pelo sqlc (commitado, não edite)
├── .env.example
├── payload.json                            # Exemplo de payload para testes
├── go.mod
└── go.sum
```

### Camadas

| Camada | Responsabilidade |
|---|---|
| `domain` | Entidades e regras de negócio puras, sem dependências externas |
| `ports` | Interfaces (contratos) que definem o que consumers e notifiers devem implementar |
| `application` | Orquestra o fluxo: recebe a notificação e despacha para o notifier correto |
| `providers` | Implementações concretas dos ports (RabbitMQ, Resend, etc.) e a API HTTP |

---

## Tecnologias

| Tecnologia | Uso |
|---|---|
| [Go](https://golang.org) | Linguagem principal |
| [RabbitMQ (amqp091-go)](https://github.com/rabbitmq/amqp091-go) | Consumer provider (implementação atual) |
| [Resend](https://github.com/resend/resend-go) | Notifier provider de e-mail (implementação atual) |
| [pgx](https://github.com/jackc/pgx), [goose](https://github.com/pressly/goose) e [sqlc](https://sqlc.dev) | Driver e pool do Postgres, migrations e queries tipadas |
| [Gin](https://github.com/gin-gonic/gin) | API HTTP |

---

## Como executar

### Pré-requisitos

- [Docker](https://docs.docker.com/get-docker/) com Compose
- `make` (`sudo apt install make`)
- Conta no [Resend](https://resend.com) com domínio verificado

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

Para entregar de verdade, preencha `RESEND_API_KEY` e `EMAIL_FROM`, sem aspas: o
`--env-file` do Docker as manteria no valor. O resto já serve para o dev: o `make up`
usa as senhas `app` e a imagem `dev` quando o `.env` as deixa vazias.

### 3. Suba o ambiente

```bash
make up
```

O `make up` empilha `compose.yml` e `compose.dev.yml`, constrói a imagem do fonte e
espera o Postgres e o RabbitMQ `healthy`, o `migrate` concluído e a `api` e o `worker` de pé.
Mudou código, rode de novo: não há hot reload.

O `work` declara a fila (quorum queue) ao subir e fica aguardando mensagens. Para
publicar uma mensagem v1, use o management em http://localhost:15672 (`app` / `app`):
**Queues and Streams** → `messages` → **Publish message**, com o conteúdo do
`payload.json` (troque o `channel` por `resend`). `make logs` mostra o `worker`
recebendo e entregando.

O binário tem um subcomando por papel (`dispatcher serve`, `dispatcher work`,
`dispatcher migrate`, `dispatcher instance-key`, `dispatcher rotate-credentials`); sem subcomando, imprime o uso e sai com 2. A config vem só do ambiente: faltando variável
obrigatória, o boot falha listando todas. O log sai em JSON no stdout (`slog`), sem o corpo da mensagem.
No SIGTERM, o `work` termina a mensagem em andamento e sai.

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

Toda rota, menos o `openapi.yaml`, exige `Authorization: Bearer <chave>`. Sem chave,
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
credentials, content}], next_cursor: null}`. Cada lista traz os campos `{name, kind,
required}` na ordem da declaração, e uma lista sem campos vem `[]`. A rota não pagina:
`limit` e `cursor` são ignorados. Os Providers são o `resend` e, só com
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
(`address_label`), os `settings` (o que não é segredo, no Resend o `from`), as
`credentials` (os segredos, no Resend a `api_key`) e o `rate_limit` opcional, em req/s por
réplica. Com uma Project key `manage` ou `admin`:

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
registro, campo que o Provider não declara, obrigatório ausente ou de tipo errado, 422
`invalid-configuration` com `errors`, e a recusa do próprio Provider (um `from` inválido),
422 com a mensagem no `detail`. Channel de outro Project responde 404. O cadastro não
testa a credencial contra o Provider.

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

**Não há fallback**: não existe Channel padrão da instância, e um Project sem Channels não
entrega nada.

**Propagação em até 30 s**: cada réplica do worker guarda em memória, por 30 s contados da
leitura, cada Channel que uma Publication nomeia, inclusive o nome que o Project não tem.
Uma troca de credencial, `rate_limit`, `address_label` ou Provider, ou uma exclusão, chega
ao worker em até 30 s, sem reiniciá-lo. O worker passa a ler Channels com a spec
`direct-message`; até lá, o v1 entrega só pelo Resend das variáveis de ambiente.

As `credentials` ficam cifradas no banco (AES-256-GCM, [ADR 0006](docs/adr/0006-channel-credentials-encryption.md))
com a `CREDENTIALS_KEY`, 32 bytes em base64 que o `serve` exige para subir:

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

Quem contribui escreve o `docs/api/openapi.yaml` à mão, junto com a rota: um teste
unitário falha quando uma rota não tem path no arquivo, ou um path não tem rota.

Toda listagem pagina por cursor opaco: `?limit=` (de 1 a 500, padrão 50) e a resposta
`{"data": [...], "next_cursor": "…" | null}`, cujo `next_cursor` volta em `?cursor=`
até vir `null`. O cursor vale só com os mesmos filtros: trocá-los responde 400.

Os dados ficam em volumes nomeados e sobrevivem ao `make down`. Para zerar o
ambiente (por exemplo, quando uma spec nova muda os argumentos da fila e o `work`
falha com `PRECONDITION_FAILED`):

```bash
docker compose -f compose.yml -f compose.dev.yml down -v
```

### Em produção

O prod usa só o `compose.yml`, com a imagem publicada no GHCR. Ele é seguro por
padrão:

- não há senha padrão: o Compose recusa subir sem `POSTGRES_PASSWORD`,
  `RABBITMQ_PASSWORD`, `CREDENTIALS_KEY` e `DISPATCHER_VERSION`, que fixa a versão e impede que um
  `pull` traga uma migration nova sem querer;
- Postgres e management nunca são publicados no host;
- cada serviço do dispatcher recebe só as variáveis que lê, declaradas no `compose.yml`:
  as senhas da infra ficam no Postgres e no RabbitMQ, a `RESEND_API_KEY` só no `worker` e a
  `CREDENTIALS_KEY` só na `api`;
- a API é publicada só em `API_BIND`, `127.0.0.1` por padrão, para o proxy reverso
  com TLS no mesmo host. Com o proxy em outra máquina, use `API_BIND=0.0.0.0`, por
  decisão de quem opera: a API fica aberta sem TLS para a rede;
- o AMQP (5672) é publicado só em `BROKER_BIND`, `127.0.0.1` por padrão. Com
  `0.0.0.0`, a fila direta fica aberta para a rede, por decisão de quem opera.

```bash
curl -O https://raw.githubusercontent.com/felipemaejima/message-dispatcher/main/compose.yml
curl -o .env https://raw.githubusercontent.com/felipemaejima/message-dispatcher/main/.env.example
# preencha DISPATCHER_VERSION, as senhas (openssl rand -hex 32) e a CREDENTIALS_KEY (openssl rand -base64 32)
docker compose pull && docker compose up -d
```

Para atualizar, troque o `DISPATCHER_VERSION` e repita o último comando: o `migrate`
roda antes da `api` e do `worker` novos subirem, e a API fica alguns segundos fora enquanto
o container troca. As senhas entram nas URLs que o `compose.yml` monta,
sem escape: use as hexadecimais. O Postgres é sempre o serviço `postgres` do
`compose.yml`: Postgres gerenciado não é suportado. Para um RabbitMQ gerenciado, defina
`RABBITMQ_BROKER_URL` no `.env`, o que sobrescreve a URL montada, e não suba o serviço
local: `docker compose up -d --scale rabbitmq=0`. O `RABBITMQ_PASSWORD` continua
obrigatório no `.env`, mas não é usado.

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
O `serve`, o `instance-key` e o `rotate-credentials` abrem um `pgxpool` só por processo, a partir do `DATABASE_URL`.

### Comandos disponíveis

`make help` lista todos. Os principais:

| Comando | Descrição |
|---|---|
| `make up` | Sobe infra, `migrate`, `api` e `worker`, construídos do fonte |
| `make down` | Derruba o ambiente (os volumes ficam) |
| `make logs` | Acompanha os logs dos serviços |
| `make migrate` | Roda o `migrate` |
| `make instance-key ARGS=…` | Roda o `instance-key` (`ARGS=create`, `list` ou `"revoke <id>"`) pelos dois Compose |
| `make rotate-credentials` | Roda o `rotate-credentials` (rotação da `CREDENTIALS_KEY`) pelos dois Compose |
| `make sqlc` | Gera o código do sqlc (imagem `sqlc/sqlc` fixada) |
| `make test` | Testes unitários com o race detector (`-race`, sem rede) |
| `make test-integration` | Testes de integração na rede do Compose (exige `make up`; com `RESEND_API_KEY`, envia e-mail real) |
| `make ci` | Roda localmente o que o job `check` do CI roda |
| `make build` | Compila o binário local |
| `make shell` | Shell no container Go |

O Go do `Makefile` roda em container `golang:1.27`, fora da rede do host. Só o
`make test-integration` entra na rede do Compose, com o `.env` (se existir) e as
URLs que o `compose.yml` monta (ou as do `.env`, se definidas). Ele não usa as
portas publicadas: dois `make up` ao mesmo tempo (worktrees paralelos) só precisam de
`API_PORT`, `BROKER_PORT`, `POSTGRES_PORT` e `RABBITMQ_MANAGEMENT_PORT` diferentes em cada um.

---

## Formato do Payload

As mensagens publicadas na fila devem seguir o seguinte formato JSON:

```json
{
  "channel": "resend",
  "message": {
    "to": [
      "destinatario@exemplo.com"
    ],
    "subject": "Assunto da mensagem",
    "body": "<h1>Conteúdo HTML</h1>"
  }
}
```

### Campos

| Campo | Tipo | Descrição |
|---|---|---|
| `channel` | `string` | Nome do notifier de destino (ex: `resend`, `whatsapp`) |
| `message.to` | `array<string>` | Lista de destinatários |
| `message.subject` | `string` | Assunto (específico por notifier) |
| `message.body` | `string` | Corpo da mensagem (suporta HTML) |

O campo `channel` é o identificador que o dispatcher usa para rotear a mensagem ao notifier correto.

---

## Extensibilidade

Para adicionar uma nova implementação, basta criar um novo provider respeitando o contrato definido nos `ports` e registrá-lo no dispatcher.

### Novo notifier (serviço de disparo)

Crie uma pasta em `internal/providers/notifiers/<nome>/` implementando a interface `ports/notifier.go` (`Fields`, `ValidateChannel` e `Send` com a configuração do Channel) e registre-o na função `notifiers` do `cmd/main.go`, pelo nome do Provider. Exemplos de notifiers que podem ser adicionados:

- WhatsApp
- SMS
- Slack
- Telegram
- Push Notification

### Novo consumer (broker de filas)

Crie uma pasta em `internal/providers/consumers/<nome>/` implementando a interface `ports/consumer.go`. Exemplos de consumers que podem ser adicionados:

- Apache Kafka
- AWS SQS
- Redis Streams
- Google Pub/Sub

---

## Variáveis de Ambiente

| Variável | Descrição |
|---|---|
| `DISPATCHER_VERSION` | Tag da imagem no `compose.yml`, obrigatória. Vazia até a `v2.0.0`, sem imagem publicada: o `make up` usa `dev` |
| `API_PORT` | Porta da API no host (padrão `8080`) |
| `API_BIND` | Interface em que a API é publicada (padrão `127.0.0.1`; `0.0.0.0` abre para a rede, sem TLS) |
| `BROKER_BIND` | Interface em que o AMQP é publicado (padrão `127.0.0.1`) |
| `BROKER_PORT` | Porta do AMQP no host (padrão `5672`) |
| `POSTGRES_PORT`, `RABBITMQ_MANAGEMENT_PORT` | Só no `make up`: portas do Postgres e do management no localhost (padrão `5432` e `15672`) |
| `POSTGRES_PASSWORD`, `RABBITMQ_PASSWORD` | Senhas da infra, obrigatórias no `compose.yml`; o `make up` usa `app` |
| `DATABASE_URL` | Montada pelo `compose.yml` (`postgres://app:<senha>@postgres:5432/app`), sem sobrescrita: o Postgres é sempre o interno. Não vai no `.env`. Obrigatória no `migrate`, no `serve`, no `instance-key` e no `rotate-credentials` fora do Compose |
| `RABBITMQ_BROKER_URL` | Opcional: sobrescreve a URL do RabbitMQ que o `compose.yml` monta (`amqp://app:<senha>@rabbitmq:5672/`). Obrigatória no `work` fora do Compose |
| `MESSAGES_QUEUE` | Nome da fila a ser consumida (padrão `messages`) |
| `LOG_LEVEL` | Nível do log: `debug`, `info`, `warn` ou `error` (padrão `info`) |
| `CREDENTIALS_KEY` | Chave de cifragem das credenciais de Channel, 32 bytes em base64 (`openssl rand -base64 32`). Obrigatória no `serve`, no `rotate-credentials` e no `compose.yml`; o `make up` usa a de dev. Perdê-la invalida as credenciais gravadas |
| `CREDENTIALS_KEY_PREVIOUS` | Opcional, só durante a rotação: a chave anterior, tentada quando a atual não decifra e recifrada pelo `rotate-credentials`. Vazia conta como ausente |
| `FAKE_PROVIDER_ENABLED` | `true` (exatamente) liga o Provider `fake` no `serve` e no `work`; com outro valor ou ausente, ele não existe. Ligado no `compose.dev.yml`; o `compose.yml` não o repassa |
| `RESEND_API_KEY` | Chave de API do Resend. Só do v1; sem ela o `work` sobe e o Resend recusa o envio |
| `EMAIL_FROM` | Domínio verificado para envio de e-mails (ex: `email@seudominio.com`). Só do v1, opcional como a anterior |

---

## Licença

Este projeto está sob a licença MIT.

---

Desenvolvido por [Felipe Maejima](https://github.com/felipemaejima)
