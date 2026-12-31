# Spec: delivery-reports

Status: implementada

Décima primeira das 12 specs do v2, depois de [`flows`](flows.md). Ela traz para o histórico o que o Provider informa depois de aceitar uma Delivery:
- a referência opaca da Delivery, enviada no `Send` e ecoada pelo Provider;
- o método `ParseReports` do port `Notifier`, com a verificação de assinatura do Resend, e o segredo de webhook em `credentials`;
- a rota `POST /v1/webhooks/{project}/{channel}`, fora do Bearer, que publica um `delivery_report` na fila `bulk`;
- o handler do `delivery_report` no worker e as colunas `delivered_at`, `bounced_at`, `complained_at` e `rejected_at` da Delivery;
- o objeto `reports` na consulta do histórico e a métrica `dispatcher_delivery_reports_total`.

Quem usa: o Provider, que chama a rota assinando cada pedido; quem gere o Project com `manage`, que grava o segredo de webhook no Channel e lê a entregabilidade no histórico; o sistema integrado com `publish`, que acompanha pelo `id` o que publicou. Quem opera a instância cadastra a URL no painel do Provider e expõe a API atrás do proxy reverso com TLS.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Delivery report**, **Delivery**, **Attempt**, **Channel**, **Provider**, **Project**, **Publication**). Nenhum termo novo. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Status de entrega vindo dos Providers (webhooks)](https://github.com/felipemaejima/message-dispatcher/issues/22#issuecomment-8126285074), com o adendo da codificação da referência e a emenda no [ADR 0005](../adr/0005-outcome-history.md);
- [Channels e credenciais de Provider por Project](https://github.com/felipemaejima/message-dispatcher/issues/19#issuecomment-8124735519), com o [ADR 0006](../adr/0006-channel-credentials-encryption.md);
- [Novos Providers concretos no v2](https://github.com/felipemaejima/message-dispatcher/issues/24#issuecomment-8127169129), para o `fake` sem reports;
- [Agendamento e prioridade de envios](https://github.com/felipemaejima/message-dispatcher/issues/23#issuecomment-8126897641) e [Garantias de entrega: retry, DLQ, idempotência e falha parcial](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529), com o [ADR 0004](../adr/0004-application-owned-retry.md);
- [Modelo do histórico e auditoria](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380);
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [Contrato de telemetria: logs, métricas, tracing e health de API e worker](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539);
- [Plano de benchmark e metas de escala](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791), para o S10;
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e a [resolução de `flows`](https://github.com/felipemaejima/message-dispatcher/issues/37#issuecomment-8133910556).

## Fatias

O épico começa depois do épico de `flows`, porque o `delivery_report` anda na fila `bulk`. São dois tickets:

1. **Referência e gravação**: a referência opaca em `internal/domain`, o `Send` levando-a (a tag do Resend), a migration `011_delivery_reports.sql`, o envelope `delivery_report` e o seu handler no worker, o `RecordReport` do port `History`, a métrica, o objeto `reports` na consulta e a parte do OpenAPI e do README que cabe a eles. Testável publicando um `delivery_report` direto na fila.
2. **Rota de webhook**, bloqueado pelo 1: o `ParseReports` no `Notifier` (Resend e `fake`), o `webhook_secret` do Resend, a rota, o `type` `unavailable`, a parte do OpenAPI, do `problems.md` e do README que cabe a eles, e o teste ponta a ponta.

Cada ticket atualiza as docs que muda (ver [Docs que mudam junto](#docs-que-mudam-junto)).

## Referência opaca da Delivery

O core passa ao Provider, no `Send`, uma referência que identifica a Delivery. O Provider a leva junto com a mensagem e a devolve no webhook. Ela é opaca para o Provider e é do core: quem codifica e decodifica é `internal/domain`.

- **Conteúdo**: o `occurred_at` da Publication em microssegundos Unix (int64 big-endian, 8 bytes) seguido dos 16 bytes do id da Delivery, 24 bytes ao todo.
- **Codificação**: base64url sem padding, sempre 32 caracteres em `[A-Za-z0-9_-]`. Cabe no charset e nos 256 caracteres da tag do Resend.
- **Funções**: `domain.EncodeDeliveryRef(id, occurredAt) string` e `domain.DecodeDeliveryRef(string) (id, occurredAt, error)`. A decodificação recusa outro tamanho, caractere fora do alfabeto e um `occurred_at` fora de [`1970-01-01T00:00:00Z`, `9999-12-31T23:59:59.999999Z`].
- **Por que o intervalo**: a referência vem de fora. Um Project com conta própria no Resend assina o webhook e escolhe a tag, então os 8 bytes podem ser qualquer int64. Fora do intervalo do `timestamptz`, o `UPDATE` falharia no Postgres, e o worker trataria a falha como pane: `retry(postgres)` pausaria as duas filas, e a mensagem voltaria para sempre sem gastar `delivery-limit`. Com o intervalo na decodificação, a API descarta o report e o worker o manda para a dead-letter `invalid`. Um valor dentro do intervalo e sem partição só toca 0 linhas.
- **Desvio**: a [resolução](https://github.com/felipemaejima/message-dispatcher/issues/22#issuecomment-8126285074) dava o `occurred_at` em milissegundos, e o adendo deixava o formato do id em aberto. Depois, [`direct-message`](direct-message.md#identidade-da-delivery) fixou o id como UUID e a chave (`id`, `occurred_at`) em microssegundos. Com milissegundos, o `WHERE` por igualdade na chave nunca acharia a linha. Por isso a referência leva microssegundos, e com o UUID ela tem tamanho fixo.
- **Sem assinatura própria**: quem forja uma referência só alcança Deliveries do Project e do Channel da URL, que já autenticou o pedido pela assinatura (ver [Gravação](#worker-o-delivery_report)).

### No `Send`

- `domain.OutboundDelivery` de [`direct-message`](direct-message.md#classificação-do-send) ganha `Ref string`, preenchido pelo core para toda Delivery, de Direct message e de `flow_batch`. A assinatura do `Send` não muda.
- **Resend**: manda `tags: [{"name": "dispatcher_ref", "value": <Ref>}]` em todo e-mail, ao lado do `Idempotency-Key`.
- **`fake`** e **[`discord`](discord.md#send)**: ignoram o `Ref`. Nenhum dos dois tem campo onde ecoá-lo, e nenhum emite reports.

## O port `Notifier`: `ParseReports`

O port de [`channels`](channels.md#o-port-notifier) ganha um método, sem interface nova:

```go
type Notifier interface {
	Fields() domain.ProviderFields
	ValidateChannel(settings, credentials map[string]any) error
	Send(ctx context.Context, channel domain.ChannelConfig, delivery domain.OutboundDelivery) (providerMessageID string, err error)
	ParseReports(channel domain.ChannelConfig, header http.Header, body []byte) ([]domain.DeliveryReport, error)
}
```

- **`domain.DeliveryReport`**: `{Ref string, Type domain.ReportType, ReportedAt time.Time}`. `domain.ReportType` é o enum fechado `delivered`, `bounced`, `complained` e `rejected`.
- **O que o método faz**: verifica a assinatura do pedido com o segredo do Channel e traduz o corpo para o enum. Não chama a rede nem faz I/O.
- **Erros**, dois sentinelas em `internal/domain`, que a rota traduz:

| Retorno | Significado | Rota |
|---|---|---|
| `domain.ErrNoReports` | o Channel não recebe reports: o Provider não os emite, ou falta o segredo | 404 |
| `domain.ErrInvalidSignature` | assinatura ausente, inválida ou com o timestamp fora de 5 min | 401 |
| outro erro | assinatura válida, corpo que o adapter não entende | 204, nada publicado, log `warn` |
| lista, talvez vazia | os reports que o adapter entende; os eventos fora do enum ficam de fora | 204 depois de publicar |

- **Só o Provider sabe qual credencial é o segredo**, por isso a falta do segredo é decidida dentro do método, e não pela rota.
- **O `Ref` vem cru**, como o Provider o recebeu. Quem o decodifica é o core.
- O `http.Header` é da stdlib: nenhum tipo de SDK atravessa o port.

### Resend

| Lista | Campo novo |
|---|---|
| `credentials` | `webhook_secret` (`string`, opcional) |

- **`ValidateChannel`**: com `webhook_secret` presente, exige o prefixo `whsec_` e o resto em base64 padrão decodificável e não vazio. Sem rede, e a mensagem de erro nunca ecoa o valor.
  - **Não vazio**: `whsec_` sozinho decodifica para uma chave vazia, e com ela qualquer um assina. O mesmo vale no `ParseReports`: um segredo que não dá chave é `ErrNoReports`.
- **Sem `webhook_secret`**: `ParseReports` devolve `domain.ErrNoReports`.
- **Assinatura** ([Svix](https://docs.svix.com/receiving/verifying-payloads/how-manual), que o Resend usa), com a stdlib, sem SDK:
  - lê os headers `svix-id`, `svix-timestamp` e `svix-signature`. Algum ausente: `ErrInvalidSignature`;
  - o `svix-timestamp` (segundos Unix) precisa estar a até 5 min do relógio, nos dois sentidos;
  - a chave é o base64 decodificado depois de `whsec_`, e a assinatura esperada é o HMAC-SHA256 de `<svix-id>.<svix-timestamp>.<body>`, em base64 padrão;
  - o `svix-signature` é uma lista separada por espaço de `v1,<base64>`. Vale se alguma entrada `v1` bate, comparada com `hmac.Equal`. Entradas de outra versão são ignoradas.
- **Tradução**, depois da assinatura: o corpo é `{type, created_at, data}`, e `data.tags` é um objeto `{nome: valor}`.

| `type` do Resend | `domain.ReportType` |
|---|---|
| `email.delivered` | `delivered` |
| `email.bounced` | `bounced` (qualquer bounce; o tipo não é guardado) |
| `email.complained` | `complained` |
| `email.failed`, `email.suppressed` | `rejected` |
| os demais (`email.sent`, `email.delivery_delayed`, `email.opened`, `email.clicked`, `email.scheduled`, `email.received`, eventos que não são de e-mail) | lista vazia |

  - `Ref` = `data.tags.dispatcher_ref`, vazio se ausente, inclusive com `data` ausente ou `null`.
  - `ReportedAt` = o `created_at` do nível de cima, o horário do evento. O `data.created_at` é o da criação do e-mail.
  - **Corpo não entendido** (o "outro erro" da tabela acima: 204 e log `warn`): corpo que não é um objeto JSON e, num evento do enum, `created_at` ausente, fora do RFC 3339 ou antes do ano 0000 em UTC, `data` que não é objeto nem `null`, ou `data.tags` que não é objeto nem `null`. Sem `created_at` não há o horário do evento para gravar, e um `data` de outro formato é o formato do Resend que mudou.
- **Um webhook é da conta do Resend, não do Channel.** Dois Channels na mesma conta recebem os reports um do outro, e cada um grava só os seus (ver [Gravação](#worker-o-delivery_report)). O operador pode filtrar por evento no painel do Resend, mas não por Channel.

### `fake`

`ParseReports` devolve sempre `domain.ErrNoReports`. A rota responde 404 para um Channel dele, e esse é o caminho "Provider sem reports" que o `fake` prova — e pelo qual o [`discord`](discord.md#sem-delivery-reports) também passa, como decidido em [Novos Providers concretos no v2](https://github.com/felipemaejima/message-dispatcher/issues/24#issuecomment-8127169129).

## Rota de webhook

`POST /v1/webhooks/{project}/{channel}`, com as regras gerais de [`foundation`](foundation.md#api-regras-gerais), exceto o Bearer e o `DisallowUnknownFields`.

- **Fora do Bearer**: fica fora do grupo de rotas do middleware de [`tenancy`](tenancy.md#middleware-de-autenticação). Um header `Authorization` é ignorado. A única autenticação é a assinatura do Provider.
- **Corpo cru**: o handler lê os bytes (o teto de 1 MiB de [`foundation`](foundation.md#api-regras-gerais) já vale, com 413 acima disso) e os passa ao `ParseReports` como vieram. Não há binding nem decodificação JSON antes da assinatura.

### Ordem

1. **Formato da URL**: `{project}` na regra de slug de Project e `{channel}` na regra de nome de Channel, pelas funções de `internal/domain`. Fora da regra: 404, sem consulta.
2. **Channel**: lido do banco a cada pedido, pelo port de Channels de [`channels`](channels.md#postgres), sem cache. Project ou Channel inexistente: 404. Credencial ilegível: 404, com o log `error` de `channels`.
3. **Provider**: o `Notifier` do Provider do Channel, do registro do processo. Fora do registro: 404.
4. **Corpo**: lido até 1 MiB.
5. **`ParseReports`**, com a tabela de erros [acima](#o-port-notifier-parsereports).
6. **Referência**: cada `Ref` passa por `domain.DecodeDeliveryRef`. Um report com `Ref` vazio ou que não decodifica (um e-mail enviado por fora do serviço, ou uma tag forjada) é descartado, com log `debug`.
7. **Publicação**: um `delivery_report` por report que sobrou, na ordem, em `domain.QueueBulk`, pelo port `Publisher` de [`flows`](flows.md#port-publisher) (`mandatory` + confirms, timeout de 5 s no confirm).
8. **Resposta**: 204 sem corpo, depois do último confirm.

- **Nada que nunca será aceito recebe erro**: evento fora do enum, `Ref` ausente ou ilegível e corpo assinado que o adapter não entende respondem 204. O Resend refaz por cerca de 27,5 h e depois desativa o endpoint, então um erro permanente desligaria os reports de toda a conta.
- **Falha ao publicar** (broker fora, confirm negativo, sem rota, timeout): 503 `unavailable`. Os reports já publicados no mesmo pedido voltam na repetição do Provider, e o "primeiro vence" os torna inofensivos.
- **Falha de Postgres** ao ler o Channel: 500 `internal`. O Provider refaz.

| Caso | Status | `type` |
|---|---|---|
| aceito, inclusive o descartado | 204 | |
| assinatura ausente ou inválida, timestamp fora de 5 min | 401 | `unauthorized`, **sem** `WWW-Authenticate` |
| `{project}` ou `{channel}` fora da regra, Project ou Channel inexistente, credencial ilegível, Provider fora do registro, Provider sem reports, Channel sem segredo | 404 | `not-found` |
| corpo acima de 1 MiB | 413 | `payload-too-large` |
| falha de Postgres | 500 | `internal` |
| falha ao publicar | 503 | `unavailable` |

- **O 401 não leva `WWW-Authenticate: Bearer`**, porque a rota não aceita Bearer. O `type` `unauthorized` de [`tenancy`](tenancy.md#openapi-e-erros) passa a cobrir também a assinatura inválida.
- **404 × 401 revela que o par existe** para quem não assina. Isso foi aceito: os slugs não são segredo, e a URL fica no painel do Provider. O conteúdo do Project continua inalcançável sem o segredo.
- **Repontar um Channel para outro Provider** invalida os reports do Provider antigo: o 401 aparece, e o Resend acaba desistindo. Isso foi aceito.
- **Credencial ilegível** gera o log `error` de [`channels`](channels.md#cifragem-das-credenciais) a cada pedido, sem o cache de 30 s do worker. O volume é o do Provider refazendo. Quem chama sem assinar também dispara o log, mas só num Channel que já está quebrado e precisa de `credentials` novas. `// ponytail: log de credencial ilegível por pedido na rota; amostrar se um Channel quebrado inundar o log.`
- **Cadastro do webhook**: à mão, no painel do Resend, apontando para a URL pública. Não há registro automático pela API do Resend.

## `delivery_report` na fila

Objeto interno da fila, fora do contrato público, como o `flow_batch`. Não é Publication: não gera Delivery nem Attempt ([ADR 0004](../adr/0004-application-owned-retry.md)). Quem pode forjá-lo já está dentro da fronteira de confiança ([ADR 0001](../adr/0001-multi-project-tenancy.md)).

```json
{"version": 2, "type": "delivery_report", "project": "acme", "channel": "resend",
 "provider": "resend", "ref": "AAYbF2xJvQC1n3Dt0m2yQ1a9K8w7e6Rt",
 "report_type": "delivered", "reported_at": "2026-12-27T14:03:05.123Z"}
```

| Campo | Regra |
|---|---|
| `version` | `2`, como na Publication |
| `type` | `delivery_report` |
| `project` | slug, na regra de Project, o da URL |
| `channel` | nome, na regra de Channel, o da URL |
| `provider` | o Provider do Channel no momento do pedido, não vazio |
| `ref` | decodificável por `domain.DecodeDeliveryRef` |
| `report_type` | `delivered`, `bounced`, `complained` ou `rejected` |
| `reported_at` | RFC 3339, o horário do Provider |

- **`provider`** vai junto para o rótulo da métrica, que só o worker conta. Ele não está na lista da resolução e é o único campo a mais.
- **Um report por mensagem**. O Resend manda um evento por pedido, e um Provider que mandasse vários geraria várias mensagens.
- **Sem teto de 1 MiB**: o [`too_large` por tipo](flows.md#too_large-por-tipo) vale só para `direct_message` e `event`.
- **Anda na fila `bulk`**, como decidido em [Agendamento e prioridade de envios](https://github.com/felipemaejima/message-dispatcher/issues/23#issuecomment-8126897641), e volta para ela no `retry`.

## Worker: o `delivery_report`

### Ordem

1. **Validação** com a função de `internal/domain`, inclusive o `DecodeDeliveryRef` com o intervalo do `occurred_at`. Falhou: `dead_letter(invalid)`, ou `unsupported_version`, com os motivos de [`direct-message`](direct-message.md#motivos-de-dead-letter). Não há linha em `rejected_publications`: não é Publication, e quem o publicou foi a própria API. O log `warn` é `delivery report dead-lettered`, com o `reason`, e não o da Publication. A dead-letter conta em `dispatcher_rejected_publications_total`, como toda dead-letter do worker ([`telemetry`](telemetry.md#consumer)). Como a API já valida, só um `delivery_report` publicado direto na fila chega aqui inválido.
2. **Gravação**: `RecordReport` do port `History`.
3. **Desfecho**: `ack`. Uma pane de Postgres devolve `retry(postgres)`, que pausa o consumo, e qualquer outra falha dele, `dead_letter(postgres_error)`, sem linha em `rejected_publications`, como em [`delivery-guarantees`](delivery-guarantees.md#pausa-por-pane-de-postgres).

- **Sem checagem de Project nem de janela**: um Project inexistente, um Channel de outro Project ou um `occurred_at` sem partição só fazem o `UPDATE` tocar 0 linhas. Um `UPDATE` que poda todas as partições não falha, ao contrário do `INSERT`.

### Gravação

Uma instrução, sem transação explícita, com a coluna escolhida pelo enum (uma query do sqlc por coluna, sem SQL montado com texto):

```sql
UPDATE deliveries SET delivered_at = $reported_at
WHERE project = $project AND channel = $channel AND id = $id AND occurred_at = $occurred_at
  AND delivered_at IS NULL
```

- **Acerto pela PK** (`id`, `occurred_at`), com poda de partição pelo `occurred_at`.
- **Project e Channel da URL** no `WHERE`. Sem eles, um Project com conta própria no Resend forjaria a tag para escrever na Delivery de outro. Um report de outro Channel da mesma conta do Resend toca 0 linhas.
- **O primeiro vence** pelo `IS NULL`: uma duplicata, um report fora de ordem ou um replay toca 0 linhas. Não há deduplicação por `svix-id`.
- **O `status` nunca muda**, nem com a Delivery ainda em `sending` ou `retrying`, como na emenda do [ADR 0005](../adr/0005-outcome-history.md). O `updated_at` também não muda: ele marca a última mudança de estado, e cada report tem o seu timestamp.
- **1 linha** é `recorded`; **0 linhas** (Delivery inexistente, de outro Project ou Channel, além da retenção ou com a coluna já preenchida) é `ignored`, sem leitura extra.
- **Desvio**: a [resolução](https://github.com/felipemaejima/message-dispatcher/issues/22#issuecomment-8126285074) diz que o worker grava em lote. O handler do `Consumer` é por mensagem, e cada `delivery_report` leva um report, então o lote é a mensagem, como em [`direct-message`](direct-message.md#ordem). O worker continua sendo o único escritor do histórico. `// ponytail: um UPDATE por report; juntar reports em UPDATE … FROM unnest se o S10 acusar o Postgres.`

## Histórico

### Migration `011_delivery_reports.sql`

Aditiva, com o próximo número livre na `main` quando o ticket 1 foi implementado:
- `deliveries` ganha `delivered_at`, `bounced_at`, `complained_at` e `rejected_at`, `timestamptz` nulos, sem padrão e sem índice. Na tabela pai particionada, o `ADD COLUMN` nulo sem padrão só mexe no catálogo e chega a todas as partições.
- **Sem índice**, para que o `UPDATE` seja HOT, como o de `status`.
- A retenção é a das partições de `deliveries`.

### Port `History`

O port de [`direct-message`](direct-message.md#port-do-histórico) ganha:

```go
RecordReport(ctx context.Context, report domain.ReportRecord) (recorded bool, err error)
```

- `domain.ReportRecord` leva `project`, `channel`, `provider`, o id e o `occurred_at` decodificados da referência, o `domain.ReportType` e o `reported_at`.
- O adapter Postgres conta a métrica depois da instrução, e o fake em memória dos testes unitários faz as vezes da segunda implementação.
- O `RecordReport` não passa pelo `Record`, então o report não conta em `dispatcher_deliveries_total`.

### Consulta

A Delivery de [`direct-message`](direct-message.md#consulta-pela-api) ganha, em `GET /deliveries/{id}`, `GET /deliveries` e `GET /publications/{id}/deliveries`, o objeto só de leitura:

```json
"reports": {"delivered_at": "2026-12-27T14:03:05.123Z", "bounced_at": null,
            "complained_at": null, "rejected_at": null}
```

Sem filtro novo em `GET /deliveries`. Os escopos não mudam.

## Telemetria

- **`dispatcher_delivery_reports_total`** (counter, `project`, `channel`, `provider`, `type`, `result`): no adapter do histórico, uma unidade por `RecordReport` que não falhou, com o `report_type` em `type` e `recorded` ou `ignored` em `result`. Os valores de `type` e `result` vêm de enums de `internal/domain`.
- **Rótulo `type`** entra na lista de rótulos fechados de [`telemetry`](telemetry.md#cardinalidade).
- **O descarte na API** (evento fora do enum, `Ref` ilegível) não conta nesta métrica: o volume de pedidos aparece em `dispatcher_http_requests_total` pela `route` do webhook. `// ponytail: descarte na API só no log debug; contador próprio se um Channel mal configurado precisar de alerta.`
- **Log**:
  - a linha do request leva `project` e `channel` da URL só depois que o Channel foi achado. Um segmento fora da regra ou inexistente não vai para o log, porque a rota não é autenticada;
  - descarte de report: `debug`, com `project`, `channel` e `provider`;
  - corpo assinado que o adapter não entende: `warn`, com `project`, `channel` e `provider`, sinal de que o formato do Provider mudou;
  - no worker, `recorded` e `ignored` em `debug`, com `project`, `channel`, `delivery_id` e `type`;
  - **nunca entram em log**, além da lista de [`telemetry`](telemetry.md#nunca-entram-em-log): o corpo do webhook, os headers de assinatura, o `webhook_secret` e o Address que o corpo do Provider traz.

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: o path `POST /webhooks/{project}/{channel}` com `security: []`, corpo `application/json` livre e as respostas da tabela; o objeto `reports` no schema da Delivery; o `webhook_secret` no exemplo de `credentials` do Resend.
- **`docs/api/problems.md`**:
  - `unauthorized` passa a citar a assinatura inválida da rota de webhook, sem `WWW-Authenticate`;
  - `unavailable` (503), novo: uma dependência de que o pedido precisa está fora, e repetir depois resolve. `POST /v1/direct-messages` e `POST /v1/events` passam a usá-lo também na falha ao publicar ([`direct-message`](direct-message.md#api-post-v1direct-messages)).

## `.env.example`

Nenhuma variável nova: o segredo de webhook é do Channel, gerido pela API ([ADR 0002](../adr/0002-api-managed-configuration.md)).

## Para o S10

O [S10 de `benchmark`](benchmark.md#s10-ticket-7) deixa para esta spec a assinatura, o Channel que recebe os reports e a ligação com Deliveries existentes. O `fake` não recebe reports, e um report só é `recorded` no Channel da Delivery. O caminho que não muda o `fake`:

- **Channel**: um Channel criado como `fake` recebe a pré-carga de Deliveries e depois é repontado por `PATCH` para `resend`, com `from` e `api_key` de mentira e um `webhook_secret` gerado pelo harness. A rota de webhook não chama o Resend, e a API lê o Channel a cada pedido, então o repontar vale na hora.
- **Ligação**: o gerador lê `id` e `occurred_at` dessas Deliveries no Postgres e monta a referência como `domain.EncodeDeliveryRef`. Com os quatro tipos em rodízio, cada Delivery serve a quatro reports `recorded`.
- **Assinatura**: o gerador assina como o Svix, com o `webhook_secret` do harness.
- O envio do S2 segue por outro Channel `fake`, ao mesmo tempo. Os detalhes da pré-carga são do ticket do S10.

## Docs que mudam junto

- **`README.md`**:
  - ticket 1: os timestamps de `reports` na Delivery, o que cada um significa, o "primeiro vence" e o `status` que não muda (`sent` é "aceito pelo Provider");
  - ticket 2: como receber reports do Resend: a URL `https://<host>/v1/webhooks/{project}/{channel}` atrás do proxy reverso com TLS; os eventos a marcar no painel (`email.delivered`, `email.bounced`, `email.complained`, `email.failed`, `email.suppressed`); o `PATCH` que grava o `webhook_secret`, que substitui o objeto `credentials` inteiro e por isso leva também a `api_key`; o webhook da conta servindo a todos os Channels dela; o 404 de um Channel sem segredo ou `fake`; o 401 depois de repontar; o retry de ~27,5 h e a desativação do endpoint pelo Resend.
- **`docs/specs/direct-message.md`** (ticket 1): "Classificação do `Send`" cita o `Ref` de `domain.OutboundDelivery`; "Colunas de outras specs" e a forma da Delivery em "Consulta pela API" apontam para cá; sai a linha de `delivery-reports` de "Fora desta spec".
- **`docs/specs/channels.md`**:
  - ticket 1: "`Send`" troca "a referência opaca dos Delivery reports entra em `delivery-reports`" pelo link para a [referência](#referência-opaca-da-delivery);
  - ticket 2: o port ganha `ParseReports`; a tabela do Resend ganha `webhook_secret`, e a frase "o segredo de webhook entra em `credentials` com `delivery-reports`" aponta para cá; a linha do `fake` sobre o 404 aponta para cá; sai a linha de `delivery-reports` de "Fora desta spec".
- **`docs/specs/flows.md`** (ticket 2): "Quem vai para ela" na fila `bulk` aponta para o [`delivery_report`](#delivery_report-na-fila), e sai a linha de `delivery-reports` de "Fora desta spec".
- **`docs/adr/0004-application-owned-retry.md`** (ticket 1): a consequência do `delivery_report` passa a dizer que o handler grava o report e dá `ack`, `retry` por pane de Postgres, ou dead-letter quando a mensagem é inválida.
- **`docs/specs/delivery-guarantees.md`** (ticket 1): sai a linha de `delivery-reports` de "Fora desta spec".
- **`docs/specs/telemetry.md`** (tickets 1 e 2): `dispatcher_delivery_reports_total` entra na lista, o rótulo `type` na cardinalidade, o log da rota de webhook nos campos e níveis, e sai a linha de `delivery-reports` de "Fora desta spec".
- **`docs/specs/tenancy.md`** (ticket 2): o middleware cita a rota daqui, o `unauthorized` cita a assinatura sem `WWW-Authenticate`, e sai a linha de `delivery-reports` de "Fora desta spec".
- **`docs/specs/foundation.md`** (ticket 2): o mapa de status ganha 503 (uma dependência fora, com `unavailable`), e a linha do 401 cita a assinatura da rota de webhook.
- **`docs/specs/benchmark.md`** (ticket 2): o S10 aponta para [Para o S10](#para-o-s10).
- **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.

Sem mudança no `GLOSSARY.md`, no [ADR 0005](../adr/0005-outcome-history.md), no `.env.example` nem no `payload.json`: o **Delivery report** já está no glossário, a emenda já está no ADR 0005, e o `payload.json` continua sendo a Direct message.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| O gerador, a pré-carga e a medida do S10 | `benchmark` |

Fora do v2: abertura e clique, supressão automática de Address, webhook de saída para o integrador, registro automático do webhook na API do Provider, deduplicação por `svix-id`, filtro de histórico por report, guardar o tipo de bounce e reports de outro Provider. Cada um volta só se o uso pedir.

## Critérios de aceite

- No `make up`, com uma chave `admin`, uma Direct message por um Channel `fake` termina `sent`. Depois de repontar o Channel para `resend` com um `webhook_secret`, um `POST /v1/webhooks/{project}/{channel}` com um `email.delivered` assinado e a referência da Delivery responde 204, e em poucos segundos o `GET /v1/deliveries/{id}` mostra `reports.delivered_at` preenchido com o `created_at` do evento e o `status` ainda `sent`. Um segundo `email.delivered` não muda o valor, e um `email.bounced` preenche `bounced_at`.
- O mesmo `POST` com a assinatura errada responde 401 sem `WWW-Authenticate`, e para um Channel `fake` responde 404.
- Os testes unitários provam, com os fakes em memória:
  - a referência: ida e volta com o `occurred_at` em microssegundos, 32 caracteres no alfabeto da tag, e recusa de outro tamanho, de caractere fora do alfabeto e de um `occurred_at` negativo ou acima de 9999-12-31;
  - o Resend: o pedido de envio leva a tag e o `Idempotency-Key` (um `RoundTripper` falso no `http.Client` do adapter); `ParseReports` aceita a assinatura certa e uma lista com uma entrada `v1` certa entre outras, e recusa a assinatura errada, o header ausente e o timestamp a 5 min e 1 s nos dois sentidos; `ErrNoReports` sem `webhook_secret`; cada linha da tabela de tradução, com o `created_at` do nível de cima; `Ref` vazio sem a tag; e o `ValidateChannel` recusando um `webhook_secret` sem `whsec_`;
  - o `fake`: `ParseReports` devolve `ErrNoReports`;
  - a rota: 404 sem consulta para `{project}` ou `{channel}` fora da regra; 404 para Project, Channel e Provider inexistentes, credencial ilegível, `fake` e Channel sem segredo; 401 sem `WWW-Authenticate`; o Bearer não exigido; 413 acima de 1 MiB; 204 sem publicar para evento fora do enum, `Ref` ilegível, `Ref` com `occurred_at` fora do intervalo e corpo assinado que não é JSON; um `delivery_report` por report em `QueueBulk`, com o `provider` do Channel; e 503 numa falha de publicar;
  - o handler: `recorded` e `ignored` com a métrica, `dead_letter(invalid)` sem linha em `rejected_publications` para `report_type` fora do enum, `ref` ilegível e `ref` com `occurred_at` fora do intervalo, `retry(postgres)` numa pane de Postgres e `dead_letter(postgres_error)` num erro de dados.
- O teste de integração do adapter Postgres prova que o primeiro report vence e o segundo toca 0 linhas, que um report com outro `project` ou `channel` toca 0 linhas, que um `occurred_at` sem partição toca 0 linhas sem erro, e que o `status` e o `updated_at` da Delivery não mudam.
- O job `integration` ganha o teste ponta a ponta do primeiro critério, sem rede externa.
- `make ci` passa, inclusive o `sqlc generate` sem diff e o drift do OpenAPI com a rota nova.
