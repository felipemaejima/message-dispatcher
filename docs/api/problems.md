# Problem types

Toda resposta de erro da API é `application/problem+json` ([RFC 9457](https://www.rfc-editor.org/rfc/rfc9457)):

```json
{
  "type": "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#not-found",
  "title": "Not Found",
  "status": 404,
  "request_id": "0b9e6c1e-6f0d-4c1a-9d4e-3f1f1d2a7c55"
}
```

- `type` aponta para uma das âncoras abaixo;
- `detail` é opcional e nunca ecoa Address, `data`, `external_id` nem credencial;
- `request_id` é o mesmo valor do header `X-Request-Id` da resposta: o do cliente, se casar com `^[A-Za-z0-9._-]{1,128}$`, senão um UUID gerado pela API.

Cada spec acrescenta aqui os `type`s que usa.

## validation

**400.** O request não passa. Num `limit` fora de 1–500, num `cursor` que não decodifica ou veio de outros filtros, ou, em `GET /v1/audit-log`, num `from` ausente ou num `from`/`to` fora do RFC 3339, ou, nas consultas do histórico por id, num `occurred_at` fora do RFC 3339, o `detail` diz qual, sem `errors`. Num corpo com JSON malformado, campo desconhecido, ou uma regra de forma ou de invariante quebrada, a extensão `errors` lista cada erro, com o caminho JSON do campo em `field` e a regra em `rule`:

```json
{
  "type": "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#validation",
  "title": "Bad Request",
  "status": 400,
  "request_id": "0b9e6c1e-6f0d-4c1a-9d4e-3f1f1d2a7c55",
  "errors": [{"field": "to[3].external_id", "rule": "required"}]
}
```

JSON malformado (sintaxe, tipo errado, corpo vazio, algo depois do valor) vem como um erro só, sem `field`: `{"rule": "json"}`. Campo desconhecido também, com `rule` `unknown`. Um valor fora do formato exigido (o slug de um Project, o `name` e o `address_label` de um Channel) vem com `rule` `pattern`, um valor fora da lista permitida (o `scope` de uma Project key) com `rule` `oneof`, e um número que precisa ser maior que zero (o `rate_limit` de um Channel) com `rule` `gt`. Em `POST /v1/direct-messages`, um header `Idempotency-Key` fora da regra (vazio, repetido, acima de 255 caracteres, ou com caractere fora de ASCII 0x20–0x7E, aspas ou barra invertida) vem nos `errors` com `field` `Idempotency-Key` e `rule` `pattern`. Nela, um NUL (`\u0000`) em qualquer chave ou string dos `attributes` de um Recipient do `to` vem com `field` `to[i].attributes` e `rule` `nul`, e um número com mais de 100 dígitos escrito por extenso (`1e100`, `1e-100`), com `rule` `range`; em `attributes` de `POST`/`PATCH /v1/recipients`, os mesmos vêm com `field` `attributes` e `rule` `nul` ou `range`. Um array ou objeto de `attributes`, em qualquer profundidade, acima de 1.000 elementos ou chaves vem com `rule` `too_many_items` e o caminho da primeira violação no `field` (`to[i].attributes.tags`, `attributes.list[3]`); no `PATCH /v1/recipients/{external_id}`, conferido sobre o resultado do merge. Num `PATCH /v1/channels/{name}` com `provider`, os `settings` e as `credentials` que faltam vêm com `rule` `required`, e o `name` no corpo é um campo desconhecido. Num Template, o `content` vazio ou ausente vem com `rule` `min`, uma fonte com o caractere NUL com `rule` `control` em `content.<channel>.<campo>`, um `null` no lugar do conteúdo de um Channel ou de uma fonte com `rule` `type` em `content.<channel>` ou `content.<channel>.<campo>` (vem sozinho, como o `json`), um caminho do `required` fora da forma com `rule` `pattern` e um repetido com `rule` `unique` em `required[i]`, e um `required` acima de 1.000 caminhos com `rule` `max` em `required`, sem os erros de cada caminho; no `PUT /v1/templates/{key}`, a `key` no corpo é um campo desconhecido. Num Flow, a `key` e o `event` fora da regra vêm com `rule` `pattern`, o `template` ausente na criação com `rule` `required`, e uma `key` de Group fora da regra ou repetida com `rule` `pattern` ou `unique` em `groups[i]`; no `PATCH /v1/flows/{key}`, a `key` no corpo é um campo desconhecido.

## unauthorized

**401.** A rota exige `Authorization: Bearer <chave>` e o request veio sem header, com outro esquema, com a chave vazia, ou com uma chave desconhecida ou revogada. Todo 401 dessas rotas leva `WWW-Authenticate: Bearer` e o mesmo corpo, sem `detail`, para não dizer se a chave existiu.

Na rota de webhook (`POST /v1/webhooks/{project}/{channel}`), que não aceita Bearer, o 401 é a assinatura do Provider ausente, inválida ou com o timestamp fora de 5 min, **sem** `WWW-Authenticate` e sem `detail`.

## forbidden

**403.** A chave autentica, mas não serve para a rota: Project key numa rota da Instance key (`/projects`), Instance key numa rota de Project (`/audit-log`, `/channels`), ou Project key de escopo que não cobre o exigido (`admin` cobre `publish` e `manage`). O `detail` diz o que a rota aceita.

## not-found

**404.** O recurso não existe, existe em outro Project, ou a rota não existe. Nas consultas do histórico por id (`/publications/{id}`, `/publications/{id}/deliveries`, `/deliveries/{id}`), também um `id` que não é UUID e uma Publication que o worker ainda não consumiu: o histórico é eventual.

## already-exists

**409.** A chave natural do que o request cria já existe (em `POST /v1/projects`, o slug; em `POST /v1/channels`, o `name` no Project da chave; em `POST /v1/recipients`, o `external_id`; em `POST /v1/groups` e `POST /v1/flows`, a `key`). Nada é gravado. As criações das specs seguintes reaproveitam este `type`.

## ambiguous-id

**409.** Nas consultas do histórico por id sem `?occurred_at=`, o `id` existe com mais de um `occurred_at` no Project da chave: uma Publication publicada de novo com o mesmo `id` (direto na fila) e outro `occurred_at`. O id de uma Delivery deriva do `id` da Publication, então `GET /v1/deliveries/{id}` também responde assim. A extensão `candidates` lista os `occurred_at`, em ordem crescente, para repetir a consulta com um deles:

```json
{
  "type": "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#ambiguous-id",
  "title": "Conflict",
  "status": 409,
  "detail": "the id was published at more than one occurred_at: repeat with one of the candidates",
  "request_id": "0b9e6c1e-6f0d-4c1a-9d4e-3f1f1d2a7c55",
  "candidates": ["2026-12-27T13:03:00.123456Z", "2026-12-27T14:03:00.123456Z"]
}
```

## in-use

**409.** O recurso é citado por outro, e a operação o deixaria sem serviço. Nada é gravado, nem a linha de auditoria. Uma extensão nomeia quem cita, em ordem asc: `templates`, com as `key` dos Templates, ou `flows`, com as `key` dos Flows. Em `DELETE /v1/channels/{name}`, a versão atual de um Template não apagado declara o Channel (versões antigas não contam). Em `PATCH /v1/channels/{name}` que troca o `provider`, a versão atual de um Template não apagado que declara o Channel não compila contra o Provider novo, e `templates` lista só esses. Apagar o Template, ou editá-lo para que passe, resolve. Em `DELETE /v1/templates/{key}` e `DELETE /v1/groups/{key}`, algum Flow cita o Template ou o Group, e `flows` lista esses Flows, com o `detail` `the Flows listed cite it: nothing was written`; apagar o Flow, ou alterá-lo para não citar mais, resolve.

```json
{
  "type": "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#in-use",
  "title": "Conflict",
  "status": 409,
  "detail": "the Templates listed cite it: nothing was written",
  "request_id": "0b9e6c1e-6f0d-4c1a-9d4e-3f1f1d2a7c55",
  "templates": ["welcome"]
}
```

## idempotency-key-in-flight

**409.** Em `POST /v1/direct-messages`, outra requisição com o mesmo `Idempotency-Key` e o mesmo body ainda está publicando. Nada é publicado. Repita em alguns segundos: a trava é solta depois do publish e, se o `serve` caiu, vence sozinha em 30 s.

## invalid-configuration

**422.** O JSON está bem formado, mas a configuração atual o recusa. Nada é gravado. Em `POST /v1/channels`, e em `PATCH /v1/channels/{name}` que mexe em `provider`, `settings` ou `credentials` (sobre o Channel resultante):

- o `provider` fora do registro do processo (ou ausente), a mesma resposta de um nome que nunca existiu: `errors` com `{"field": "provider", "rule": "unknown"}`;
- `settings` ou `credentials` contra a declaração do Provider: `errors` com o caminho JSON no `field` (`settings.from`, `credentials.api_key`) e a regra, `unknown` (campo não declarado), `required` (obrigatório ausente, ou `string` vazia), `kind` (outro tipo JSON) ou `nul` (`string` com o caractere NUL, que o jsonb não guarda);
- só no `PATCH`, as credenciais atuais, que o pedido não traz, ilegíveis com as chaves do processo: `errors` com `{"field": "credentials", "rule": "unreadable"}`. Mandar `credentials` novas resolve. No `PATCH`, o `provider` fora do registro também vale para o Provider atual do Channel;
- a validação do próprio Provider (um `from` que não é e-mail): a mensagem no `detail`, sem `errors`. Ela nunca ecoa o valor de uma credencial.

Em `POST /v1/templates` e `PUT /v1/templates/{key}`, sobre o conteúdo de cada Channel:

- o Channel inexistente no Project, ou com Provider fora do registro: `errors` com `{"field": "content.<channel>", "rule": "unknown"}`, sem checar os campos dele;
- a checagem declarativa contra o `content` que o Provider declara: `unknown` (campo não declarado) ou `required` (obrigatório ausente ou vazio), com o caminho no `field` (`content.email.subject`);
- as regras estruturais: `too_large` (fonte acima de 64 KiB), `syntax` (não compila, ou usa uma função fora dos builtins), `forbidden` (`define`, `template`, `block`, `call`, `range` que não é sobre uma cadeia de campos, `range` além do orçamento: cada `range` itera até 1.000 elementos, e o campo não roda mais que 1.000 × 1.000 corpos, então um par aninhado ou 1.000 `range` lado a lado cabem, e um par mais qualquer outro `range` não) e `escape` (no campo `html`, um erro de escape do `html/template`). As mensagens do compilador de `syntax` e `escape` vão no `detail`, uma por linha, com o caminho do campo; elas trazem a linha e um trecho da fonte, que é do próprio autor.

Em `POST /v1/flows` e `PATCH /v1/flows/{key}`, todos juntos, com `rule` `unknown`: o `template` que não é a `key` de um Template não apagado do Project, inclusive uma fora da regra de slug (`field` `template`), e cada Group inexistente no Project (`field` `groups[i]`, `i` a posição na lista enviada).

## unknown-recipients

**422.** Em `POST` ou `DELETE /v1/groups/{key}/members`, algum `external_id` da lista não tem Recipient cadastrado no Project da chave. A chamada é tudo ou nada: nada foi gravado nem removido, e nenhum Recipient foi criado. A extensão `missing` lista os `external_id` que faltam, em ordem crescente (byte a byte); são os que o próprio cliente mandou:

```json
{
  "type": "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#unknown-recipients",
  "title": "Unprocessable Entity",
  "status": 422,
  "detail": "some external_ids have no Recipient: nothing was written",
  "request_id": "0b9e6c1e-6f0d-4c1a-9d4e-3f1f1d2a7c55",
  "missing": ["u999"]
}
```

## idempotency-key-reused

**422.** Em `POST /v1/direct-messages`, o `Idempotency-Key` já foi usado com outro body neste Project nas últimas 24 h. Nada é publicado. O body conta byte a byte: os mesmos campos em outra ordem são outro body. Use outra chave para outra Publication.

## payload-too-large

**413.** O corpo passa de 1 MiB.

## internal

**500.** Falha interna, inclusive um panic. O corpo não traz detalhe: a causa (e, num panic, a stack) fica no log, que o `request_id` permite achar.

## unavailable

**503.** Uma dependência de que o pedido precisa está fora, e repetir depois resolve. Em `POST /v1/direct-messages` e `POST /v1/events`, o broker não confirmou a publicação (fora, confirm negativo, sem rota ou sem resposta em 5 s): repita com o mesmo `Idempotency-Key`, que republica o mesmo `id`. Na rota de webhook, o broker não confirmou a publicação de um report (fora, confirm negativo, sem rota ou sem resposta em 5 s): o Provider refaz, e os reports já publicados no mesmo pedido voltam sem dano, porque o primeiro de cada tipo vence. A causa fica no log, como no `internal`.
