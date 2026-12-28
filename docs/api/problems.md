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

**400.** O request não passa. Num `limit` fora de 1–500 ou num `cursor` que não decodifica ou veio de outros filtros, o `detail` diz qual, sem `errors`. Num corpo com JSON malformado, campo desconhecido, ou uma regra de forma ou de invariante quebrada, a extensão `errors` lista cada erro, com o caminho JSON do campo em `field` e a regra em `rule`:

```json
{
  "type": "https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#validation",
  "title": "Bad Request",
  "status": 400,
  "request_id": "0b9e6c1e-6f0d-4c1a-9d4e-3f1f1d2a7c55",
  "errors": [{"field": "to[3].external_id", "rule": "required"}]
}
```

JSON malformado (sintaxe, tipo errado, corpo vazio, algo depois do valor) vem como um erro só, sem `field`: `{"rule": "json"}`. Campo desconhecido também, com `rule` `unknown`.

## not-found

**404.** O recurso não existe, existe em outro Project, ou a rota não existe.

## payload-too-large

**413.** O corpo passa de 1 MiB.

## internal

**500.** Falha interna, inclusive um panic. O corpo não traz detalhe: a causa (e, num panic, a stack) fica no log, que o `request_id` permite achar.
