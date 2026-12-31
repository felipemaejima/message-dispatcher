# Getting started

Do zero a uma mensagem entregue, com a imagem publicada no GHCR. O caminho inteiro leva cerca
de 10 minutos e não precisa de Go, de domínio verificado nem de conta em lugar nenhum além do
Discord, onde um webhook de canal sai em um minuto.

Quem já conhece o projeto e quer só operar: o [README](../README.md#como-executar) é a
referência. Este guia é a primeira vez.

## O que você vai ter no fim

```text
[ você ] --curl--> [ api ] --publish--> [ RabbitMQ ] --> [ worker ] --Send--> [ canal do Discord ]
                                                              |
                                                     [ histórico (Postgres) ]
```

Um **Project** (`acme`) com uma **Project key**, um **Channel** (`alertas`) ligado ao Provider
`discord`, e uma **Direct message** entregue a dois **Recipients**: um mencionado pelo Address,
outro sem Address, que recebe a mensagem sem menção. Os termos estão no
[`GLOSSARY.md`](../GLOSSARY.md).

## Basic setup

Cada passo traz o que ele deve responder. Qualquer coisa diferente, veja
[Quando algo falha](#quando-algo-falha).

### Pré-requisitos

- [Docker](https://docs.docker.com/get-docker/) com Compose, **Engine 25 ou mais novo**
  (`docker version --format '{{.Server.Version}}'`), pelo `start_interval` dos healthchecks;
- `curl` e `openssl`;
- um servidor do Discord onde você possa criar um webhook (ou seja, onde você tenha
  **Gerenciar webhooks**).

### 1. Pegue os arquivos do Compose

Num diretório vazio, só os arquivos do Compose: não é preciso clonar o repositório.

```bash
mkdir dispatcher && cd dispatcher
for f in compose.yml compose.rabbitmq.yml compose.redis.yml; do
  curl -fsSLO https://raw.githubusercontent.com/felipemaejima/message-dispatcher/main/$f
done
curl -fsSL -o .env https://raw.githubusercontent.com/felipemaejima/message-dispatcher/main/.env.example
```

### 2. Preencha o `.env`

Quatro valores são obrigatórios; o resto do `.env.example` já serve. As senhas entram nas URLs
que o `compose.yml` monta **sem escape**, então use as hexadecimais que o `openssl` gera.

```bash
cat >> .env <<EOF
DISPATCHER_VERSION=2.0.0
POSTGRES_PASSWORD=$(openssl rand -hex 32)
RABBITMQ_PASSWORD=$(openssl rand -hex 32)
CREDENTIALS_KEY=$(openssl rand -base64 32)
EOF
```

- **`DISPATCHER_VERSION`** fixa a tag da imagem. Fixe uma versão: assim um `pull` não traz uma
  migration nova sem querer.
- **`CREDENTIALS_KEY`** cifra as credenciais de Provider de cada Channel. **Perdê-la invalida
  toda credencial já gravada**: guarde-a como guarda o backup do banco
  ([ADR 0006](adr/0006-channel-credentials-encryption.md)).
- O broker padrão é o RabbitMQ. Para Redis, troque `BROKER=redis` e preencha
  `REDIS_PASSWORD` em vez de `RABBITMQ_PASSWORD` ([Escolha do broker](../README.md#escolha-do-broker)).

### 3. Suba

```bash
docker compose pull && docker compose up -d
```

O `migrate` roda antes e sai; a `api` e o `worker` só sobem depois dele. Em poucos segundos:

```console
$ docker compose ps --format '{{.Service}}\t{{.Status}}'
api       Up 25 seconds (healthy)
postgres  Up 31 seconds (healthy)
rabbitmq  Up 31 seconds (healthy)
worker    Up 25 seconds (healthy)
```

A API fica em `127.0.0.1:8080`, só no localhost — é onde entraria um proxy reverso com TLS
([Em produção](../README.md#em-produção)). O Postgres e a porta de telemetria não são
publicados.

### 4. Crie a Instance key

É a chave de quem opera a instância: ela cria Projects e emite as Project keys, e só existe
pelo CLI, nunca pela API.

```bash
key=$(docker compose run --rm -T migrate instance-key create)
echo "$key"
```

```console
mdi_pUUg6b7tpn-mctpSdPQTG_cUf8_V-_Slp4qUY3rskzE
```

O `-T` evita o `\r` que o terminal interativo acrescentaria. A chave **não volta a aparecer**:
o banco guarda só o SHA-256 dela. Perdeu, crie outra e revogue a antiga
([Instance key](../README.md#instance-key)).

### 5. Crie o Project e a Project key

```bash
curl -sS -H "Authorization: Bearer $key" -d '{"slug": "acme"}' \
  localhost:8080/v1/projects
curl -sS -H "Authorization: Bearer $key" -d '{"scope": "admin"}' \
  localhost:8080/v1/projects/acme/keys
```

```console
{"slug":"acme","created_at":"2026-12-31T16:29:57.762274Z"}
{"created_at":"...","id":"10b55997-...","key":"mdk_jMAnxz3d...","prefix":"mdk_jMAnxz3d","scope":"admin"}
```

Guarde o `key` da segunda resposta: ele também não volta a aparecer.

```bash
pk=mdk_...   # o "key" da resposta acima
```

O escopo `admin` é `publish` + `manage`, prático para o primeiro teste. Em produção, o sistema
que publica recebe uma chave `publish` ([Project keys](../README.md#project-keys)).

### 6. Crie o webhook no Discord e o Channel

No Discord, no canal que vai receber os avisos: **Editar canal → Integrações → Webhooks →
Novo webhook**, e **Copiar URL**. A URL tem a forma
`https://discord.com/api/webhooks/<id>/<token>` e **é um segredo**: quem a tem posta no canal.

```bash
curl -sS -H "Authorization: Bearer $pk" -d '{
  "name": "alertas",
  "provider": "discord",
  "address_label": "discord_user_id",
  "credentials": {"webhook_url": "https://discord.com/api/webhooks/SEU/WEBHOOK"}}' \
  localhost:8080/v1/channels
```

```console
{"name":"alertas","provider":"discord","address_label":"discord_user_id","settings":{},
 "rate_limit":null,"credentials_updated_at":"...","created_at":"...","updated_at":"..."}
```

As `credentials` são cifradas e **nunca voltam**, nem aqui, nem na leitura, nem na auditoria.
O `address_label` é o rótulo sob o qual cada Recipient guarda o **user id do Discord**, usado
para mencionar a pessoa; no `discord` ele é opcional, e quem não tiver recebe a mensagem sem
menção ([`discord`](specs/discord.md#address-opcional)).

Uma URL que não seja do Discord é recusada na hora, e o erro nunca ecoa a URL:

```console
$ curl -sS -H "Authorization: Bearer $pk" -d '{"name":"x","provider":"discord",
   "address_label":"discord_user_id","credentials":{"webhook_url":"https://evil.net/api/webhooks/1/t"}}' \
   localhost:8080/v1/channels
{"type":".../problems.md#invalid-configuration","title":"Unprocessable Entity","status":422,
 "detail":"credentials.webhook_url must be https://<discord.com, discordapp.com, canary.discord.com
 or ptb.discord.com>/api/webhooks/<id>/<token>, with no query or fragment","request_id":"..."}
```

### 7. Cadastre um Recipient sem Discord

Para ver os dois caminhos, cadastre alguém que o Project conhece mas que não tem Discord:

```bash
curl -sS -H "Authorization: Bearer $pk" \
  -d '{"external_id": "u-bob", "addresses": {"email": "bob@acme.com"}}' \
  localhost:8080/v1/recipients
```

```console
{"external_id":"u-bob","addresses":{"email":"bob@acme.com"},"attributes":{},"created_at":"...","updated_at":"..."}
```

### 8. Publique uma Direct message

O `u-ana` traz o Address inline; o `u-bob` não tem nenhum no rótulo do Channel. Troque
`111222333444555666` pelo **seu** user id do Discord (nas configurações do Discord, ative
**Modo de desenvolvedor** e use **Copiar ID do usuário**).

```bash
curl -sS -H "Authorization: Bearer $pk" -d '{
  "content": {"alertas": {"content": "deploy da v2 concluído"}},
  "to": [
    {"external_id": "u-ana", "addresses": {"discord_user_id": "111222333444555666"}},
    {"external_id": "u-bob"}
  ]}' localhost:8080/v1/direct-messages
```

```console
{"id":"ab0b2b8a-5459-4051-b0e0-0e96e8296037","occurred_at":"2026-12-31T16:30:12.26816Z"}
```

O 202 diz que a fila aceitou, não que a mensagem chegou: quem entrega é o `worker`. **Duas
mensagens aparecem no canal em poucos segundos**, uma começando com a sua menção e a outra sem
nenhuma. Um `@everyone` escrito no `content` não notifica ninguém: o envio manda
`allowed_mentions` com `parse` vazio.

### 9. Confira o histórico

```bash
curl -sS -H "Authorization: Bearer $pk" \
  "localhost:8080/v1/publications/ab0b2b8a-5459-4051-b0e0-0e96e8296037/deliveries"
```

Duas Deliveries `sent`, uma com o `address` e outra com `address: null` — a do Recipient sem
Discord, entregue sem menção. Uma Delivery pelo `id`, com as Attempts:

```console
$ curl -sS -H "Authorization: Bearer $pk" localhost:8080/v1/deliveries/<id-da-delivery>
{"status":"sent","reason":null,"address":null,
 "attempts":[{"number":1,"started_at":"...","duration_ms":179,"result":"succeeded",
              "provider":"discord","provider_message_id":"998877665544332211",
              "http_status":200,"provider_code":null,"error":null}]}
```

O `provider_message_id` é o id da mensagem que o Discord gravou. Pronto: o caminho inteiro
funciona.

### 10. Derrube

```bash
docker compose down -v
```

O `-v` apaga o volume do Postgres: o histórico, os Projects e as chaves vão junto. Sem ele,
tudo continua lá no próximo `up`.

## Quando algo falha

| Sintoma | O que é |
|---|---|
| `defina DISPATCHER_VERSION` (ou `POSTGRES_PASSWORD`, `CREDENTIALS_KEY`) no `up` | o `.env` não tem a variável. O `compose.yml` recusa subir sem elas, de propósito: não há senha padrão |
| `api` ou `worker` reiniciando | veja `docker compose logs api worker`. Um `CREDENTIALS_KEY` fora de 32 bytes em base64 derruba os dois no boot |
| 401 em toda rota | a chave no `Authorization: Bearer` está errada, revogada, ou você usou a Instance key numa rota de Project (ou vice-versa) |
| 403 numa rota de cadastro | a Project key é `publish`. Cadastro pede `manage` ou `admin` |
| 422 `invalid-configuration` ao criar o Channel | a `webhook_url` não é uma rota de webhook do Discord. O `detail` diz a forma aceita |
| 503 `unavailable` no publish | o broker não confirmou. Repita **com o header `Idempotency-Key`** ([Direct messages](../README.md#direct-messages)) |
| Delivery `skipped` `recipient_not_found` | o `external_id` não está cadastrado e não veio Address inline nenhum. Cadastre o Recipient (passo 7) ou mande um Address inline |
| Delivery `failed` `provider_rejected`, Attempt com `http_status` 404 e `provider_code` `10015` | a `webhook_url` está errada ou o webhook foi apagado no Discord. `PATCH /v1/channels/alertas` com `credentials` novas |
| Delivery `failed` `provider_rejected` com `content` grande | o `content` passa de 2000 caracteres, contando a menção. O Discord não aceita, e o adapter nem chega a chamar |
| Nada aparece no canal, Deliveries `sent` | confira se o webhook é do canal que você está olhando |

## Sem Discord: o ambiente de dev

Para rodar sem Provider nenhum de verdade, clone o repositório e use o `make up`: ele constrói
a imagem do fonte, usa senhas de dev e liga o Provider `fake`, que entrega sem rede. O passo a
passo é o mesmo, trocando o passo 6 por um Channel `fake` e usando `make instance-key
ARGS=create` no passo 4. Veja [Como executar](../README.md#como-executar) e o
[`fake`](specs/channels.md#fake).

## Próximos passos

| Para | Veja |
|---|---|
| E-mail em vez de Discord | [Channels](../README.md#channels) e os [Delivery reports do Resend](../README.md#delivery-reports-do-resend) |
| Mandar o mesmo conteúdo cadastrado, por evento | [Templates](../README.md#templates), [Flows](../README.md#flows) e [Events](../README.md#events) |
| Listas de destinatários | [Recipients](../README.md#recipients) e [Groups](../README.md#groups) |
| O que acontece quando o Provider falha | [Garantias de entrega](specs/delivery-guarantees.md) |
| Métricas, logs e health | [Telemetria](../README.md#telemetria) |
| Pôr isto em produção de verdade | [Em produção](../README.md#em-produção) |
| O contrato completo da API | `curl localhost:8080/v1/openapi.yaml` e [`docs/api/`](api/) |
