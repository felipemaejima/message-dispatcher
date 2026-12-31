# Spec: flows

Status: implementada

Décima das 12 specs do v2, depois de [`recipients-groups`](recipients-groups.md) e [`templates`](templates.md). Ela liga o Template ao envio:
- o **Event** na fila e em `POST /v1/events`, com `Idempotency-Key`;
- o recurso **Flow**, que reage a um Event enviando um Template à audiência;
- a expansão do Event no worker: o `save`, os Flows acionados, o `required` sobre o `data` e os lotes internos `flow_batch`;
- o handler do `flow_batch`: a leitura dos Recipients, a renderização e o envio pelo pipeline da Publication;
- os **Flow runs** no histórico, e a versão do Template e o Flow em cada Delivery;
- a fila `bulk`, consumida em paralelo com a normal.

Quem usa: o sistema integrado, que publica Events com uma Project key `publish` ou `admin` (pela API ou direto na fila) e acompanha o desfecho pelo `id`, e quem gere o Project com `manage`, que cadastra Flows e consulta o histórico. A UI futura gere os Flows pela mesma API. Quem opera a instância vê as duas filas no broker.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Event**, **Flow**, **Flow run**, **Publication**, **Template**, **Recipient**, **Address**, **Group**, **Channel**, **Delivery**, **Attempt**). Nenhum termo novo: o lote e a fila `bulk` são internos. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Modelo de domínio: receptor, grupo, template e Flow](https://github.com/felipemaejima/message-dispatcher/issues/10#issuecomment-8101426770), com a emenda de [Atributos inline do Recipient no to do Event, sem save](https://github.com/felipemaejima/message-dispatcher/issues/59#issuecomment-8133689983);
- [Contrato da mensagem na fila v2: uma mensagem para n Channels](https://github.com/felipemaejima/message-dispatcher/issues/12#issuecomment-8103531761), com o [ADR 0001](../adr/0001-multi-project-tenancy.md) e o [ADR 0003](../adr/0003-project-configured-channels.md);
- [Execução de Flow e fan-out de grupos grandes](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248), com o adendo do replay, e [Agendamento e prioridade de envios](https://github.com/felipemaejima/message-dispatcher/issues/23#issuecomment-8126897641), com o [ADR 0004](../adr/0004-application-owned-retry.md);
- [Templates: renderização, variáveis e variantes por Channel](https://github.com/felipemaejima/message-dispatcher/issues/15#issuecomment-8121902503) e [Renderização: números nos dados, custo de range aninhado e ações em comentários do Outlook](https://github.com/felipemaejima/message-dispatcher/issues/57#issuecomment-8132509527);
- [Modelo do histórico e auditoria](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380), com o [ADR 0005](../adr/0005-outcome-history.md);
- [Garantias de entrega: retry, DLQ, idempotência e falha parcial](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529);
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [Contrato de telemetria: logs, métricas, tracing e health de API e worker](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e as resoluções de [`recipients-groups`](https://github.com/felipemaejima/message-dispatcher/issues/35#issuecomment-8130876808) e de [`templates`](https://github.com/felipemaejima/message-dispatcher/issues/36#issuecomment-8132555870).

## Fatias

O épico começa depois dos épicos de `recipients-groups` e `templates`. São quatro tickets:

1. **Flows**: a migration `008_flows.sql`, as cinco rotas de Flow, o 409 `in-use` ao apagar um Template ou um Group citado, as linhas de auditoria e a parte do OpenAPI, do `problems.md` e do README que cabe a elas.
2. **Fila `bulk`**: a topologia com duas filas, o `Consumer` nas duas, a fila de destino no `Publisher` e o rótulo `queue` nas métricas.
3. **Event e expansão**, bloqueado pelo 1 e pelo 2: o envelope `event`, `POST /v1/events` com `Idempotency-Key`, o teto no `data`, o handler da expansão, a tabela de Flow runs, a métrica `dispatcher_flow_runs_total` e os Flow runs na consulta.
4. **`flow_batch`**, bloqueado pelo 3: o handler do lote, as colunas de Flow e Template em `deliveries`, o filtro `flow` e o teste ponta a ponta.

O 1 e o 2 eram independentes entre si. Entre o 3 e o 4, o `flow_batch` emitido ia para a dead-letter com `unknown_type`. Isso só aconteceu na branch de integração `spec/flows`, que entra na `main` inteira. Cada ticket atualiza as docs que muda (ver [Docs que mudam junto](#docs-que-mudam-junto)).

## Event

### Na fila

```json
{"version": 2, "type": "event", "project": "acme",
 "id": "0f8e…", "occurred_at": "2026-12-27T14:03:00.123456Z",
 "name": "order.paid", "data": {"order_id": 123},
 "to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}, "save": true}]}
```

| Campo | Regra |
|---|---|
| `version`, `project`, `id`, `occurred_at` | como na Direct message ([`direct-message`](direct-message.md#publication-o-envelope-v2)) |
| `type` | `event` |
| `name` | `^[a-z0-9][a-z0-9._-]{0,127}$` |
| `data` | objeto opcional, com padrão `{}` |
| `to` | opcional, de 0 a 1.000 Recipients, no formato da Direct message |

- **Recipient**: a mesma regra da Direct message, pela mesma função: `external_id` até 255 caracteres e sem caractere de controle, rótulos de Address na regra de `address_label`, `save` exige `external_id`, e o mesmo `external_id` duas vezes no `to` recusa a Publication inteira. O `to` só leva Recipients, nunca Groups. A validação é a mesma, mas o uso dos `attributes` inline muda: a Direct message só os usa no `save`, e no Event eles valem para o envio, mesclados sobre o cadastro (ver [Dados do template](#dados-do-template)).
- **Teto de elementos**: o `data` e os `attributes` de cada Recipient passam por `domain.CheckItemLimit` de [`templates`](templates.md#teto-de-elementos). Fora do teto, a validação falha (dead-letter `invalid`, com o caminho em `detail`).
- **Tamanho**: até 1 MiB, como a Direct message. Acima disso, dead-letter `too_large`.
- Um Event sem Flow é aceito e não gera envio. Não há catálogo de nomes.

### `POST /v1/events`

Só Project key `publish` ou `admin`, com as mesmas regras de [`POST /v1/direct-messages`](direct-message.md#api-post-v1direct-messages):
- **Body**: `{name, data, to, project}`, com `data`, `to` e `project` opcionais. `id`, `occurred_at`, `version` ou `type` no body respondem 400.
- **Carimbo**: `version: 2`, `type: "event"`, o `project` da chave, `id` UUID v4 e `occurred_at` agora, truncado para microssegundos. A validação é a mesma função do worker, e o objeto carimbado acima de 1 MiB responde 413.
- **Sem pré-checagem**: a API não resolve Flows nem confere o `required`, porque a fila direta não passa por ela.
- **Resposta**: `202 {"id", "occurred_at"}` com `Location: /v1/publications/{id}?occurred_at=…`. A resposta não diz nada sobre os Flows.
- **`Idempotency-Key`**: o mecanismo de [`delivery-guarantees`](delivery-guarantees.md#idempotency-key), com a impressão digital sobre o `type` `event`. Um replay republica o mesmo objeto, e o worker reexpande o Event (ver [Replay e reentrega](#replay-e-reentrega)).
- Publica na fila normal.

A tabela de status é a de `POST /v1/direct-messages`, com os casos de `Idempotency-Key`.

## Flow

| Campo | Regra |
|---|---|
| `key` | obrigatória na criação, slug `^[a-z0-9-]{1,64}$`, pela mesma função das outras `key`. Única no Project, e imutável |
| `event` | obrigatório na criação, o nome do Event na regra do envelope, pela mesma função |
| `template` | obrigatório na criação, a `key` de um Template não apagado do Project |
| `groups` | lista opcional de `key` de Groups do Project, sem repetição, com padrão `[]` |

- **Leitura**: `{key, event, template, groups, created_at, updated_at}`, com `groups` em ordem asc.
- **Vários Flows por Event**: um Event aciona todos os Flows com aquele `event`. Dois Flows que alcançam o mesmo Recipient geram Deliveries distintas.
- **Sem flag de ativo**: para desligar, apaga.
- **Envia por todos os Channels** da versão do Template congelada na expansão. Os Channels não são conferidos no cadastro, porque o envio confere contra o Channel atual.
- **Id interno**: separa as encarnações de uma `key`. É ele que o `flow_batch` leva e que entra no id da Delivery. Um Flow recriado com a mesma `key` tem outro id e não ressuscita os lotes do antigo. Ele não aparece na API.
- **O Template é guardado pelo id interno** da encarnação viva. A leitura devolve a `key`.

### `PATCH`

`{event, template, groups}`, todos opcionais. Um campo omitido, ou `null`, mantém o valor, e `groups` enviado substitui a lista inteira. A `key` não é campo do `PATCH`, e mandá-la responde 400 como campo desconhecido. Se nada muda, a resposta é 200 com o Flow, sem escrita e sem linha de auditoria.

O `PATCH` vale para as expansões seguintes. Um lote já emitido segue com a versão do Template congelada nele.

### Exclusão

- **Física**: a `key` fica livre na hora.
- **É o freio de emergência**: os lotes ainda na fila conferem o Flow pelo id e pulam o que não saiu, com `flow_deleted` ([`flow_batch`](#worker-o-flow_batch)). Uma Delivery já `sent` não volta atrás.

### Template e Group em uso

- **`DELETE /templates/{key}`** é recusado com 409 `in-use` enquanto algum Flow citar o Template. Troca o "chega com `flows`" de [`templates`](templates.md#soft-delete).
- **`DELETE /groups/{key}`** é recusado com 409 `in-use` enquanto algum Flow citar o Group. Troca o "chega com `flows`" de [`recipients-groups`](recipients-groups.md#group).
- A extensão **`flows`** lista as `key` desses Flows, em ordem asc. Nada é gravado.
- **Sem corrida**:
  - o `POST` e o `PATCH` de Flow leem o Template com `FOR KEY SHARE`, e o `DELETE` de Template já o lê com `FOR UPDATE`. Os dois se excluem, e um Flow nunca cita um Template apagado;
  - o `POST` e o `PATCH` de Flow leem os Groups com `FOR KEY SHARE`, e o `DELETE` de Group confere os Flows que o citam na própria transação. O Group é protegido pela FK de `flow_groups` com `ON DELETE RESTRICT`: um `DELETE` de Group que perde a corrida para um `POST` de Flow falha na FK, e o adapter refaz a transação, cuja conferência agora vê o Flow e devolve o mesmo 409. A conferência antes do `DELETE` poupa a cascata dos membros, que viria antes da FK.

### Rotas

Todas sob `/v1`, com as regras gerais de [`foundation`](foundation.md#api-regras-gerais) e o middleware de [`tenancy`](tenancy.md#middleware-de-autenticação). Só as chaves `manage` e `admin` alcançam estas rotas.

| Rota | Resposta |
|---|---|
| `POST /flows` | 201 com o Flow e `Location: /v1/flows/{key}`; 409 se a `key` já existe no Project |
| `GET /flows` | página de Flows do Project, por `key` asc, sem filtro |
| `GET /flows/{key}` | o Flow |
| `PATCH /flows/{key}` | 200 com o Flow |
| `DELETE /flows/{key}` | 204 |

- **Ordem das recusas**: no `POST`, os 400, depois o 422, depois o 409 `already-exists`. No `PATCH`, o 400 de forma do corpo, o 404 da `key` do caminho fora da regra, os 400 de regra, o 404 do Flow inexistente, e por último o 422.

| Caso | Status | `type` |
|---|---|---|
| forma; `key` ou `event` fora da regra (`pattern`), `template` ausente na criação (`required`), `key` de Group fora da regra (`groups[i]` `pattern`) ou repetida (`groups[i]` `unique`); campo desconhecido | 400 | `validation` |
| chave `publish` | 403 | `forbidden` |
| Flow inexistente no Project | 404 | `not-found` |
| `key` já existe no Project | 409 | `already-exists` |
| Template ou Group citado por Flow, no `DELETE` deles | 409 | `in-use` |
| body acima de 1 MiB | 413 | `payload-too-large` |
| Template inexistente ou apagado (`field` `template`), inclusive uma `key` fora da regra de slug, que não chega ao Postgres; Group inexistente (`field` `groups[i]`); `rule` `unknown`, os dois juntos | 422 | `invalid-configuration` |

## Fila `bulk`

Como no [ADR 0004](../adr/0004-application-owned-retry.md): o volumoso anda numa segunda fila, consumida em paralelo com a normal, sem prioridade.

- **Nome**: `<MESSAGES_QUEUE>.bulk`, derivado, sem env var nova. A dead-letter continua uma só, `<MESSAGES_QUEUE>.dead`.
- **Quem vai para ela**: os `flow_batch` de páginas de Group e o [`delivery_report`](delivery-reports.md#delivery_report-na-fila) que a rota de webhook publica. Ficam na normal o Event, o `flow_batch` do `to` e a Direct message. Quem publica direto na fila cai na normal. Não há campo na API nem no payload.
- **Um Flow para um Group pequeno também vai para a `bulk`**. `// ponytail: nível inferido pela origem; um Group de 3 admins anda na bulk. Campo de nível se o S4 mostrar atraso que importa.`

### Topologia

A função de topologia de [`direct-message`](direct-message.md#topologia), com os argumentos de [`delivery-guarantees`](delivery-guarantees.md#topologia), declara as duas filas com os mesmos argumentos, inclusive `x-dead-letter-routing-key: <MESSAGES_QUEUE>.dead`. `serve` e `work` a chamam como antes. A fila normal não muda, então um volume de dev não precisa de `down -v`.

### Port `Publisher`

Ganha a fila de destino:

```go
Publish(ctx context.Context, queue domain.Queue, body []byte) error
```

- `domain.Queue` é `QueueDefault` ou `QueueBulk`, e o adapter os traduz para os nomes.
- A API publica Events e Direct messages em `QueueDefault`.

### Port `Consumer`

A assinatura não muda. O adapter RabbitMQ consome as duas filas, cada uma num canal AMQP próprio, com `basic.qos` igual ao `prefetch`, e entrega as duas ao mesmo handler, que despacha pelo `type`.

- **Capacidade**: as duas filas têm o mesmo `prefetch`, então uma réplica segura até o dobro de mensagens. Quando uma fila está vazia, a outra fica com toda a capacidade. `// ponytail: mesmo prefetch nas duas filas; prefetch próprio da bulk se o head-of-line do S4 pedir.`
- **Volta para a fila de onde veio**: `reject` e `nack` com requeue devolvem a mensagem à própria fila, com o delayed retry dela. O `dead_letter` publica na `.dead` única.
- **Pausa e SIGTERM**: `retry(postgres)` em qualquer das filas cancela o consumo das duas. O `Consume` retorna `ports.ErrConsumerPaused` depois que os handlers das duas terminam. O SIGTERM para as duas.
- O `/health` do `work` só considera o consumer ativo com as duas filas consumindo.

### Métricas

`dispatcher_consumer_outcomes_total` e `dispatcher_rejected_publications_total` ganham o rótulo fechado `queue` (`default`/`bulk`). A profundidade por fila vem do `rabbitmq_prometheus` (`/metrics/detailed?family=queue_coarse_metrics`), como em [`telemetry`](telemetry.md#backlog).

## Worker: a expansão do Event

O handler do Event só expande: ele não chama Provider. Ele faz o `save`, resolve os Flows e emite os lotes, e só então dá `ack`.

### Ordem

1. **Validação, Project e janela**, como na Direct message, com o registro em `rejected_publications`.
2. **`save`**: os Recipients do `to` com `save` vão para o cadastro pelo `Save` de [`recipients-groups`](recipients-groups.md#merge-sob-lock), numa transação, mesmo que nenhum Flow reaja. Se o resultado do merge de algum Recipient passa do teto de elementos, a transação é desfeita, e a Publication vai para a dead-letter `invalid`, com a linha em `rejected_publications` e o `field` `to[i].attributes`.
3. **Publication**: a linha de `publications` (`ON CONFLICT DO NOTHING`), com `type` `event`, o `name` e `recipient_count` = tamanho do `to`.
4. **Flows**: uma query lê os Flows do Project com `event` = `name`, cada um com o id interno, a `key`, a versão atual do Template (`key`, `version`, `required`) e as `key` dos Groups. Sem Flow: `ack`.
5. **Por Flow**:
   - **`required` sobre o `data`**: `domain.MissingPaths` de [`templates`](templates.md#missingpaths) com os caminhos `data.*` do `required`. Se falta algum, o Flow não emite nada e fica `blocked`, com `missing_data` e os caminhos. Os outros Flows seguem.
   - **Lote do `to`**: se o `to` não está vazio, um lote com o `to` inteiro, na ordem em que veio, na fila normal.
   - **Páginas de Group**: a audiência dos Groups do Flow, paginada por keyset, um lote por página, na fila `bulk`.
6. **Flow runs**: uma transação grava os Flow runs da expansão (ver [Histórico](#histórico)).
7. **Desfecho**: `ack`.

- **Uma pane de Postgres** em qualquer passo devolve `retry(postgres)`, e qualquer outra falha dele, `dead_letter(postgres_error)`, como em [`delivery-guarantees`](delivery-guarantees.md#pausa-por-pane-de-postgres).
- **Uma falha ao publicar um lote** (confirm negativo, sem rota, timeout de 5 s no confirm) devolve `requeue`, que deixa de servir só à sobra do SIGTERM. Ele espera pelo menos 2 min sob `delayed-retry-type: all` e não gasta `delivery-limit`. A volta reexpande o Event inteiro. A conexão perdida segue o caminho de [`direct-message`](direct-message.md#topologia), e o `work` sai.
- **Desvio**: o [Modelo do histórico](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380) grava a linha de `publications` na mesma transação do `save`. Aqui são duas transações, cada uma pelo seu port: nenhuma transação atravessa um port ([`tenancy`](tenancy.md#audit_log)). O `save` vem antes, para que a Publication recusada pelo teto não deixe linha. A reexpansão refaz as duas, porque o merge é idempotente e a linha usa `ON CONFLICT DO NOTHING`.

### Audiência

- **`to` ∪ Groups**, deduplicada por `external_id`. A entrada do `to` vence. Um Recipient só com Addresses nunca é deduplicado.
- **Lote do `to`**: nunca é dividido, porque o `to` já tem no máximo 1.000 Recipients. Assim a posição de cada Recipient no lote é a posição no `to`, e a identidade `p:` + posição de [`direct-message`](direct-message.md#identidade-da-delivery) não muda com o salto.
- **Páginas de Group**: os membros distintos dos Groups do Flow, menos os `external_id` do `to`, por `external_id` asc, com a constante de tamanho do lote, **1.000**:

  ```sql
  SELECT DISTINCT external_id FROM group_members
  WHERE project = $1 AND group_key = ANY($2) AND external_id > $3 AND external_id <> ALL($4)
  ORDER BY external_id LIMIT $5
  ```

  A memória fica numa página. Um Flow sem Group e com `to` vazio fica `expanded` com 0 Recipients e não emite nada.
- **No port**: o `Audience` do port `Groups` entrega as páginas a um callback, que publica cada lote, e o adapter é dono da transação do snapshot; o erro do callback (o lote não publicado) volta como veio, separado de uma falha de Postgres.
- **Congelado na expansão**: o conjunto de Flows, os membros dos Groups (o lote leva os `external_id`) e a versão do Template. **Lido em cada lote**: os Addresses e os `attributes` do Recipient e o Channel.
- **Um snapshot para as páginas**: as páginas de um Flow são lidas numa transação só leitura `REPEATABLE READ`, aberta durante a emissão dos lotes dele. Assim quem entra num Group durante a paginação não recebe, e quem sai recebe, como decidido. O custo é uma conexão do pool e um snapshot presos enquanto os lotes do Flow são publicados, alguns segundos para um Group de 1M.
- **Head-of-line**: um Group de 1M gera cerca de 16 min de lotes na `bulk` a 1.000 Deliveries/s por réplica. Os Events urgentes andam na fila normal e não esperam por eles. Dois volumosos, de Projects diferentes ou não, continuam em FIFO entre si.

### Replay e reentrega

- **O `save` roda em toda expansão**: na reentrega depois de um crash ou de uma pane, e no replay por `Idempotency-Key` ou por republicação direta. Um `PATCH` no Recipient feito entre a primeira expansão e uma reexpansão pode ser sobrescrito pelo merge. Isso foi aceito com a janela de reexpansão do [Execução de Flow](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248). O risco de sobrescrever o cadastro sem auditoria é o do [ADR 0007](../adr/0007-save-overwrites-registry.md): uma chave `publish` vazada troca o Address de um Recipient, e os envios aos Groups dele seguem para o Address trocado.
- **O replay reexpande contra o estado daquele momento**: quem entrou num Group ou num Flow novo depois recebe, e quem já recebeu não recebe de novo, porque o id da Delivery não depende do lote. O congelamento vale dentro de uma expansão, não entre replays.
- **Duplicata aceita**: um crash entre emitir os lotes e dar `ack` reemite os lotes. Dois lotes com a mesma Delivery processados ao mesmo tempo podem enviar duas vezes, e a chave de idempotência do Provider é a camada extra. `// ponytail: lotes reemitidos podem correr juntos; regra de "em voo" (Attempt sending mais nova que o timeout do Provider adia a Delivery) se aparecerem duplicatas.`

## `flow_batch`

Objeto interno da fila, fora do contrato público. Quem pode forjá-lo já está dentro da fronteira de confiança ([ADR 0001](../adr/0001-multi-project-tenancy.md)).

```json
{"version": 2, "type": "flow_batch", "project": "acme",
 "id": "0f8e…", "occurred_at": "2026-12-27T14:03:00.123456Z",
 "name": "order.paid", "data": {"order_id": 123},
 "flow": {"id": 42, "key": "receipts"}, "template": {"key": "receipt", "version": 3}, "page": 1,
 "recipients": [{"external_id": "u7"}, {"external_id": "u9"}]}
```

| Campo | Regra |
|---|---|
| `version`, `project`, `occurred_at` | como no Event |
| `id` | o `id` do Event |
| `name`, `data` | os do Event |
| `flow` | `id`, o id interno do Flow (inteiro positivo), e `key`, a `key` dele. A `key` vai junto porque o Flow pode ser apagado antes do lote, e a Delivery `flow_deleted` ainda precisa dela no histórico |
| `template` | `key` e `version` da versão congelada. O par é único para sempre no Project ([`templates`](templates.md#versões)) |
| `page` | `0` no lote do `to`, de `1` em diante nas páginas de Group |
| `recipients` | pelo menos 1. No lote do `to`, os Recipients como vieram, sem `save`. Nas páginas de Group, só `{external_id}` |

- **Identidade do lote**: (`id`, `flow.id`, `page`), determinística.
- **O `data` vai repetido em cada lote**. `// ponytail: data repetido por lote; um data de 1 MiB com um Group de 1M dá ~1 GB no broker. Lote apontando para o Event no Postgres se o S4 ou o disco reclamarem.`
- **Sem teto de 1 MiB**: o maior lote é uma página de 1.000 `external_id` de até 255 caracteres mais um `data` de 1 MiB, cerca de 1,3 MiB, abaixo dos 16 MiB do RabbitMQ 4.x.
- **Lote inválido**: dead-letter `invalid`, com a mesma validação estrutural de Recipient.

### `too_large` por tipo

O worker lê o `type` primeiro, e o teto de 1 MiB de [`direct-message`](direct-message.md#motivos-de-dead-letter) vale só para `direct_message` e `event`. Acima de 1 MiB, ele decodifica só o `type`, com as mesmas regras da leitura completa (chave sensível a maiúsculas, escapes resolvidos, a última de chaves repetidas), e o `too_large` sai sem decodificar o resto do corpo. Um corpo que não é objeto JSON continua `malformed`, e o `too_large` continua sem linha em `rejected_publications`, porque o envelope não é lido. Um corpo acima de 1 MiB com outro `type`, ausente ou desconhecido, é lido inteiro e segue as regras de qualquer tamanho: `unknown_type`, com a linha em `rejected_publications` quando o `project` é de um Project que existe. Até o ticket 4, o `too_large` vinha antes de ler o corpo, e na branch de integração um lote acima de 1 MiB ia para a dead-letter com `too_large`.

## Worker: o `flow_batch`

O lote passa pelo pipeline da Publication: as regras de Attempt, o retry, o rate limit, o adiamento e o desfecho de [`direct-message`](direct-message.md#ordem) e [`delivery-guarantees`](delivery-guarantees.md#reserva-antes-da-primeira-transação). Ele volta para a fila de onde veio.

### Ordem

1. **Validação, Project e janela**, como na Publication.
2. **Flow e versão**: uma query confere se o Flow de `flow.id` existe no Project, e o port `Templates` lê a versão por (`project`, `key`, `version`), inclusive de encarnação apagada. As versões nunca são apagadas, então uma versão inexistente só vem de um lote forjado: dead-letter `invalid`, com a linha em `rejected_publications` e o `field` `template`, `rule` `unknown`.
3. **Estado atual**: os ids das Deliveries saem de `recipients` × Channels da versão, e as finais são puladas. Se todas são finais, `ack` sem escrita.
   - **Flow apagado**: toda Delivery não final do lote fica `skipped` com `flow_deleted`, numa transação, e o desfecho é `ack`. Não há leitura de Channel nem de Recipient.
4. **Channels**: o cache de Channels resolve os Channels da versão.
5. **Recipients**: uma query lê os Addresses e os `attributes` de todos os `external_id` do lote, pelo port `Recipients`.
6. **Primeiro toque**, por Recipient × Channel, na ordem da tabela:

| Situação | Delivery | Attempt |
|---|---|---|
| Channel inexistente, com credencial ilegível, ou com Provider fora do registro | `failed`, `channel_not_configured` | nenhuma |
| o conteúdo da versão não passa em `domain.CompileContent` contra o Provider atual do Channel | `failed`, `invalid_content` | nenhuma |
| a tabela de Address de [`recipients-groups`](recipients-groups.md#worker-a-direct-message-com-o-cadastro) dá `recipient_not_found` ou `missing_address` (o `missing_address` só num Provider que exige o Address) | `skipped`, com o mesmo `reason` | nenhuma |
| falta um caminho `recipient.*` do `required` nos dados do template | `skipped`, `missing_data` | nenhuma |
| `sending` ou `retrying` com Attempts no máximo | `failed`, `attempts_exhausted` | nenhuma |
| as demais | `sending` | uma nova, `sending` |

7. **Reserva**, como em [`delivery-guarantees`](delivery-guarantees.md#reserva-antes-da-primeira-transação).
8. **Renderização** (novo), só das Deliveries que não foram adiadas. Uma que falha (`domain.ErrRender`) fica `failed` com `render_failed`, sem Attempt, e a sua reserva é cancelada.
9. **Primeira transação, envio, segunda transação e desfecho**, como em [`delivery-guarantees`](delivery-guarantees.md#reserva-antes-da-primeira-transação). O `Send` recebe o conteúdo renderizado.

- **Uma pane de Postgres** em qualquer passo devolve `retry(postgres)`, e qualquer outra falha dele, `dead_letter(postgres_error)`, como em [`delivery-guarantees`](delivery-guarantees.md#pausa-por-pane-de-postgres).
- **O `save` não roda no lote**: ele já rodou na expansão.

### Dados do template

- **`data`**: decodificado uma vez por lote com `UseNumber`, como pede o `domain.TemplateData` de [`templates`](templates.md#dados-do-template).
- **`.recipient.external_id`**: o do Recipient, quando ele tem.
- **`.recipient.addresses`**: o resultado da regra de Address por rótulo: o inline vence o cadastrado só no rótulo que traz.
- **`.recipient.attributes`**: os do cadastro com os `attributes` inline mesclados por cima, pelo `domain.MergePatch`, só neste envio, como decidido em [Atributos inline do Recipient no to do Event, sem save](https://github.com/felipemaejima/message-dispatcher/issues/59#issuecomment-8133689983). Os dois lados são decodificados com `UseNumber` antes.
  - É a regra do Address: o inline vence o cadastrado só no que traz. Com `save`, o resultado é o mesmo, porque o cadastro já tem o merge da expansão.
  - Um membro de Group não tem inline e vê o cadastro. Um Recipient sem `external_id`, ou com `external_id` não cadastrado e Address inline, vê só o inline.
  - Um `null` no inline remove a chave só neste envio. O cadastro não muda no lote.
  - O `required` `recipient.attributes.*` é conferido sobre o resultado mesclado.
  - O teto de elementos não é conferido de novo sobre o resultado: cada lado já tem no máximo 1.000 chaves por objeto. `// ponytail: a mescla chega a 2.000 chaves por objeto, e o range aninhado a ~4× o pior caso de templates (~64 ms por campo). Conferir no lote se o S4 acusar.`
- Os dados de cada Recipient são montados uma vez e servem a todos os Channels dele.

### Renderização

- **Cache**: o cache de versões compiladas de [`templates`](templates.md#cache-de-versões-compiladas), ligado no `work`, com a chave (`project`, `key`, `version`, Channel, Provider). Um Channel repontado depois da expansão recompila e repete a checagem contra o Provider novo. Uma checagem que falha fica no cache e dá `invalid_content`.
- **Onde**: depois da reserva e antes da primeira transação. Uma renderização que falha não cria Attempt, e uma Delivery adiada não é renderizada, então um Channel lento não re-renderiza a cauda a cada volta.
- **O conteúdo renderizado fica em memória** até o `Send`. `// ponytail: lote renderizado inteiro em memória; teto = 2 filas × prefetch × lote × tamanho renderizado (2 × 400 × 1.000 × 50 KB = 40 GB no pior caso). Renderizar de novo no envio, ou gravar a Attempt por trecho, se o S4 acusar a memória.`

## Histórico

### Migrations

Duas migrations aditivas, com o próximo número livre na `main` quando cada ticket foi implementado, como em [`templates`](templates.md#postgres):

- **Ticket 3, `009_flow_runs.sql`**:
  - `publications` ganha `name` text nulo, preenchido só no Event;
  - tabela `flow_runs`, particionada por `occurred_at` como as outras do histórico:

| Coluna | Tipo |
|---|---|
| `id` | uuid: UUID v5 sobre `project`, `id` da Publication e id do Flow, com o namespace da Delivery |
| `occurred_at` | timestamptz, o da Publication |
| `project`, `publication_id` | texto, uuid |
| `flow_id`, `flow_key` | bigint, texto |
| `template_key`, `template_version` | texto, int: a versão congelada |
| `status` | `expanded` ou `blocked`, com `check` |
| `reason`, `missing` | texto nulo (`missing_data`), text[] nulo (os caminhos que faltaram) |
| `recipient_count` | int nulo: os Recipients emitidos, no `expanded` |
| `created_at`, `updated_at` | timestamptz |

  PK (`id`, `occurred_at`) e índice (`project`, `publication_id`).
- **Ticket 4, `010_delivery_flow.sql`**: `deliveries` ganha `flow_id` bigint nulo, `flow_key` texto nulo, `template_key` texto nulo e `template_version` int nulo, todos nulos na Direct message. A `key` vem do lote, então a Delivery `flow_deleted` também a tem. Sem índice novo: o filtro `flow` filtra dentro de (`project`, período), como os outros.

- **Retenção**: o job de partições de [`direct-message`](direct-message.md#job-de-partições-e-retenção) cria e apaga as partições de `flow_runs` como as das outras tabelas.
- **`reason`** de Delivery ganha `flow_deleted` e `missing_data` (`skipped`) e `render_failed` (`failed`), no enum de `internal/domain`.
- **Id da Delivery**: o de [`direct-message`](direct-message.md#identidade-da-delivery), com o id do Flow em decimal no lugar do vazio.

### Flow runs

- **Um por (Publication, Flow acionado)**, gravado no passo 6 da expansão, depois de emitir os lotes, porque o `recipient_count` só é conhecido no fim da paginação.
- **Na reexpansão**, o `ON CONFLICT` só muda uma linha `blocked` para `expanded`, com a versão e a contagem novas. Uma linha `expanded` fica como está. É o estado avançando no lugar, só para a frente, como no [ADR 0005](../adr/0005-outcome-history.md). Um Flow novo num replay ganha linha nova.
- **Um Event sem Flow** fica com a linha de `publications` e zero Flow runs.
- **Port**: o `Record` do port `History` aceita Flow runs no lote. O adapter os grava com `INSERT … SELECT FROM unnest(…)` como as outras tabelas.

### Consulta

- **`GET /publications/{id}`** ganha `name` (o do Event, `null` na Direct message) e `flow_runs: [{flow, template: {key, version}, status, reason, missing, recipient_count}]`, por `flow` asc (um Flow recriado com a mesma `key` desempata pela ordem de criação), vazio na Direct message. `reason`, `missing` e `recipient_count` são `null` quando não se aplicam.
- **Delivery**: ganha `flow` (a `key`, ou `null`) e `template` (`{key, version}`, ou `null`).
- **`GET /deliveries`** ganha o filtro `flow` (a `key`).

## Ports

Em `internal/ports`, implementados em `internal/providers/postgres/`, com os fakes em memória dos testes unitários como segunda implementação:
- **`Flows`** (novo): criar, ler, listar, alterar e apagar (as escritas com a entrada de auditoria); os Flows de um nome de Event com a versão atual do Template e as `key` dos Groups (passo 4 da expansão); e a existência por id interno (passo 2 do lote).
- **`Groups`** ganha a página da audiência (a query de [Audiência](#audiência)) e a recusa de apagar um Group citado.
- **`Templates`** ganha a recusa de apagar um Template citado. A leitura de versão por (`project`, `key`, `version`) já existe.
- **`Recipients`**: a leitura de vários `external_id` passa a devolver também os `attributes`.
- **`History`**: Flow runs no `Record`, e o `name` na Publication.

### Migration `008_flows.sql` (ticket 1)

- `flows`: `id` bigint identity PK, `project` (FK para `projects`), `key` text `COLLATE "C"` com `check` do formato, `event` text com `check` do formato, `template_id` (FK para `templates`), `created_at` e `updated_at`. Único (`project`, `key`), e índice (`project`, `event`) para o passo 4 da expansão.
- `flow_groups`: `flow_id` (FK para `flows`, `ON DELETE CASCADE`), `project`, `group_key` (`COLLATE "C"`), PK (`flow_id`, `group_key`), FK (`project`, `group_key`) para `groups` com `ON DELETE RESTRICT`, e índice (`project`, `group_key`) para a recusa.

## Auditoria

Cada escrita de Flow pela API grava a sua linha no `audit_log`, pelo mecanismo de [`tenancy`](tenancy.md#audit_log): `resource_type` `flow`, `resource_id` = `key`, `action` `create`, `update` ou `delete`, e `before`/`after` com a forma de leitura do Flow. Os 409 não gravam linha. O `save` do Event continua fora.

## Telemetria

- **`dispatcher_flow_runs_total`** (counter, `project`, `status`): no adapter do histórico, depois do commit, uma unidade por linha de `flow_runs` que nasceu ou passou de `blocked` a `expanded`, pelo `RETURNING`, como as outras métricas do histórico de [`telemetry`](telemetry.md#histórico).
- **Rótulo `queue`** nas métricas do `Consumer` ([Fila `bulk`](#métricas)).
- **Log**: o campo de contexto `flow_run_id`, na expansão por Flow e no lote. Um Flow `blocked` loga `warn` com `project`, `publication_id`, `flow_run_id` e os caminhos que faltaram. O nome do Event e a `key` do Flow não são rótulo de métrica, mas podem ir no log. `data`, `attributes`, `external_id`, Address e conteúdo renderizado nunca vão.

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: `POST /events` (com `Idempotency-Key` e `Idempotent-Replayed`), as cinco rotas de Flow, o filtro `flow` em `GET /deliveries`, os campos novos de Publication e Delivery, e o 409 `in-use` em `DELETE /templates/{key}` e `DELETE /groups/{key}`.
- **`docs/api/problems.md`**: `in-use` passa a citar a extensão `flows`, e `invalid-configuration` passa a citar o Flow com Template ou Group inexistente.

## `.env.example`

Nenhuma variável nova. O comentário de `MESSAGES_QUEUE` cita as filas derivadas `.bulk` e `.dead`.

## Docs que mudam junto

- **`README.md`**:
  - ticket 1: o que é um Flow, como cadastrá-lo, o apagar como freio de emergência e o 409 de Template e Group em uso;
  - ticket 2: as duas filas, o que vai para a `bulk` e por quê, e a profundidade por fila no `rabbitmq_prometheus`;
  - ticket 3: como publicar um Event por `curl` e direto na fila; a audiência (`to` ∪ Groups, o `to` vence); o `save` em toda expansão, inclusive no replay; o `required` sobre o `data` barrando o Flow; o congelado e o lido no envio; o head-of-line de um Group grande; o `data` repetido em cada lote e o disco do broker; os Flow runs na consulta;
  - ticket 4: os `reason` novos, os campos `flow`/`template` da Delivery e o filtro `flow`.
- **`docs/specs/direct-message.md`**:
  - ticket 2: "Port `Publisher`" ganha a fila de destino, e "Topologia" aponta para a [Fila `bulk`](#fila-bulk);
  - ticket 3: na Publication, o `type` `event` aponta para cá, e sai a frase "até `flows`, um `type: event` vai para a dead-letter";
  - ticket 4: os "Motivos de dead-letter" ganham o [`too_large` por tipo](#too_large-por-tipo), "Colunas de outras specs" e o filtro `flow` apontam para cá, e sai a linha de `flows` de "Fora desta spec".
- **`docs/specs/delivery-guarantees.md`** (tickets 2 e 3): o `Idempotency-Key` cita `POST /v1/events`, o `requeue` da tabela do "Port `Consumer`" passa a cobrir também a falha ao publicar um lote na expansão, e sai a linha de `flows` de "Fora desta spec".
- **`docs/specs/telemetry.md`** (tickets 2 e 3): o `consumer` do `/health` do `work` passa a exigir as duas filas consumindo; o rótulo `queue`, `dispatcher_flow_runs_total` e `flow_run_id` entram nas listas; em "Poison", a `.dead` recebe o poison das duas filas, e o contador do `rabbitmq_prometheus` soma as duas; sai a linha de `flows` de "Fora desta spec".
- **`docs/specs/templates.md`** (tickets 1, 3 e 4): o soft delete aponta para o 409 daqui, a linha do `data` do Event em "Teto de elementos" aponta para o [Event](#na-fila), a Renderização cita o [`flow_batch`](#worker-o-flow_batch) como chamador, e saem as linhas de `flows` de "Fora desta spec".
- **`docs/specs/recipients-groups.md`** (tickets 1, 3 e 4): a exclusão do Group aponta para o 409 daqui, o port `Recipients` cita a leitura com `attributes` e o port `Groups` cita a página da audiência, e saem as linhas de `flows` de "Fora desta spec".
- **`docs/specs/foundation.md`** (ticket 2): "quem declara a fila" cita a `bulk` daqui.
- **`docs/specs/tenancy.md`** (ticket 1): a linha de auditoria de Flows sai de "Fora desta spec".
- **`docs/specs/benchmark.md`** (ticket 4): o S3 e o S4 apontam para o [Event](#na-fila), o [Flow](#flow) e o [`flow_batch`](#flow_batch) daqui.
- **`.env.example`**, **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.

Sem mudança no `GLOSSARY.md`, nos ADRs nem no `payload.json`: o lote e a fila `bulk` são internos e já estão no [ADR 0004](../adr/0004-application-owned-retry.md), o Flow run já está no glossário e no [ADR 0005](../adr/0005-outcome-history.md), e o `payload.json` continua sendo a Direct message.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| S3 e S4: o salto extra do lote, o Group de 100k e de 1M, o tamanho do lote, o `data` repetido e o head-of-line da `bulk` | `benchmark` |

Fora do v2: envio agendado, justiça entre Projects, prioridade estrita ou campo de prioridade, flag de ativo no Flow, segmento por regra, motor de workflow com estado (digest, delay), atalho sem o salto do lote para o `to`, lote apontando para o Event no Postgres, regra de "em voo" e outbox na expansão. Cada um volta só se o benchmark ou o uso pedir.

## Critérios de aceite

- No `make up`, com uma chave `admin`, um Channel `fake`, um Template para ele e um Flow `order.paid` → Template, `POST /v1/events` com `name` `order.paid` e um Recipient com Address no `to` responde 202, e em poucos segundos o `GET` do `Location` mostra um Flow run `expanded` com 1 Recipient e a Delivery `sent`, com `flow` e `template` preenchidos.
- Com um Group de 3 membros cadastrados no Flow, um dos quais também está no `to`, o Event gera 3 Deliveries, e a do membro repetido usa o Address do `to`.
- Um Event com `name` sem Flow fica com a Publication e zero Flow runs. Um Event cujo `data` não atende ao `required` do Template fica com o Flow run `blocked`, `missing_data` e os caminhos, sem Delivery.
- `DELETE /v1/templates/{key}` e `DELETE /v1/groups/{key}` de um Template ou Group citado por um Flow respondem 409 `in-use` com a `key` do Flow em `flows`. Depois do `DELETE` do Flow, respondem 204.
- Apagar o Flow com lotes de um Group na fila termina as Deliveries que não saíram em `skipped`/`flow_deleted`.
- Os testes unitários provam, com os fakes em memória:
  - a validação do Event: `name` fora da regra, `to` acima de 1.000, `external_id` repetido, `data` que não é objeto, e `data` com 1.001 elementos num array; e, na API, o 400 com `id` no body, o 403 para `manage` e o replay por `Idempotency-Key`;
  - as rotas de Flow: 403 para `publish`, 400 em `key`/`event` fora da regra e em `groups` repetido, 422 com o `field` para Template apagado e Group inexistente, 409 em `key` repetida, 404 de outro Project, `PATCH` sem mudança sem linha de auditoria, e as linhas de cada escrita;
  - a expansão: `save` antes da linha de `publications`; o `save` que estoura o teto vai para a dead-letter sem linha de `publications`; Event sem Flow dá `ack` só com o `save` e a Publication; um Flow `blocked` não emite e os outros seguem; o lote do `to` na fila normal e as páginas na `bulk`; a deduplicação `to` ∪ Groups com o `to` vencendo; a página exclui os `external_id` do `to`; uma falha ao publicar dá `requeue`; e o Flow run na reexpansão passa de `blocked` a `expanded`, mas não volta;
  - o lote: `flow_deleted` sem leitura de Channel; cada linha da tabela do primeiro toque, inclusive `missing_data` por `recipient.*` e `render_failed`; o Recipient apagado entre a expansão e o lote dá `recipient_not_found`; a Delivery `flow_deleted` guarda a `key` do Flow vinda do lote; uma Delivery adiada pelo bucket não é renderizada; um `render_failed` cancela a reserva dela; uma versão inexistente vai para a dead-letter `invalid`; os `attributes` inline sem `save` mesclados sobre o cadastro (o inline vence na chave que traz, `null` remove só no envio, e o cadastro não muda), um `required` `recipient.attributes.*` atendido só pelo inline, e o Recipient sem `external_id` vendo só o inline; o id da Delivery igual na reexpansão com páginas deslocadas; e os números do `data` saem como `int64`;
  - o `Consumer` com um canal falso: as duas filas consumidas, o rótulo `queue` em cada desfecho, o `retry(postgres)` numa fila pausando as duas, e o `/health` com `consumer` em `failing` quando só uma fila consome;
  - o `too_large`: um `flow_batch` acima de 1 MiB é aceito, e um Event acima de 1 MiB vai para a dead-letter sem decodificar o corpo inteiro; acima de 1 MiB, o `type` é lido como na leitura completa, e um `type` desconhecido dá `unknown_type` com a linha em `rejected_publications`.
- O teste de integração do adapter Postgres prova que a página da audiência deduplica membros de dois Groups e segue a ordem dos bytes, que um membro acrescentado ao Group entre duas páginas do mesmo snapshot não aparece, que um Group citado por um Flow não é apagado nem numa corrida com o `POST` do Flow, que um Template citado não é apagado, e que a escrita do Flow e a sua linha de `audit_log` entram juntas ou não entram.
- O teste de integração do adapter RabbitMQ prova que `serve` e `work` declaram a `bulk` com os mesmos argumentos da normal, e que um `reject` na `bulk` volta para a `bulk`.
- O job `integration` ganha o teste ponta a ponta de Event → Flow → Delivery com o `fake`, com `to` e Group.
- `make ci` passa, inclusive o `sqlc generate` sem diff e o drift do OpenAPI com as rotas novas.
