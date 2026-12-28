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

## not-found

**404.** O recurso não existe, existe em outro Project, ou a rota não existe.

## internal

**500.** Falha interna. O corpo não traz detalhe: a causa fica no log, que o `request_id` permite achar.
