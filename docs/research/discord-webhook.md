# Webhook de canal do Discord

Fatos levantados no grilling e na implementação do Provider [`discord`](../specs/discord.md) (#168). Pergunta: o que a rota Execute Webhook aceita, o que ela devolve, como ela limita e como ela se comporta com menções — para decidir o corpo do `Send`, a classificação dos erros e a garantia contra `@everyone`.

Tudo abaixo é da doc oficial [1][2][3], menos a seção de menções, que precisou de uma segunda fonte [4] porque a doc não fecha o caso.

## Envio

| | |
|---|---|
| Rota | `POST /api/webhooks/{webhook.id}/{webhook.token}` [1]. Não há forma sem token |
| Autenticação | nenhuma: o token está no caminho. "webhooks ... do not require a bot user or authentication to use" [1] |
| Corpo | pelo menos um de `content`, `file`, `embeds`, `poll`. Opcionais: `username`, `avatar_url`, `tts`, `allowed_mentions`, `flags`, `components`, `attachments`, `thread_name`, `applied_tags` [1] |
| `content` | "up to 2000 characters" [1] |
| `embeds` | "array of up to 10 embed objects"; `title` 256, `description` 4096, até 25 `fields`, `field.name` 256, `field.value` 1024, `footer.text` 2048, `author.name` 256, e a **soma** desses campos em todos os embeds "must not exceed 6000 characters" [3] |
| `thread_id` | query string, não campo do corpo [1] |
| Resposta | "Returns `200 OK` with a message object when `wait` is `true`, or `204 No Content` otherwise" [1] |
| `wait` | "waits for server confirmation of message send before response ... when `false` a message that is not saved does not return an error" [1] |
| Id da mensagem | só com `wait=true`, no `id` do objeto devolvido. Sem ele, a doc não dá outro identificador por mensagem [1] |

## Rate limit e pedidos inválidos

- Global: "All bots can make up to 50 requests per second to our API"; sem header de autorização, "the limit is applied to the IP address" [2].
- Por recurso: webhooks são `webhook_id` ou `webhook_id + webhook_token` [2].
- Headers: `X-RateLimit-Limit`, `-Remaining`, `-Reset` (epoch em segundos), `-Reset-After` (segundos), `-Bucket`; só no 429, `X-RateLimit-Global` e `X-RateLimit-Scope` (`user`, `global` ou `shared`) [2].
- Corpo do 429: `{message, retry_after (float, segundos), global (bool), code?}`. "Your application should rely on the `Retry-After` header or `retry_after` field" [2].
- **Ban de IP por pedido inválido**: "IP addresses that make too many invalid HTTP requests are automatically and temporarily restricted ... this limit is **10,000 per 10 minutes**. An invalid request is one that results in **401**, **403**, or **429** statuses." Os 429 com `X-RateLimit-Scope: shared` "are not counted against you" [2].
- **404 nunca é retentado**: "If a webhook returns a **404** status you should not attempt to use it again - repeated attempts to do so will result in a temporary restriction" [2].

## Erros

Corpo de erro: `{"message": "...", "code": N}`. Códigos relevantes: `10015` "Unknown webhook", `50027` "Invalid webhook token provided", `10012` "Unknown token", `0` "General error" — então `0` é um código de verdade, diferente de ausente. A doc **não** casa cada código com um status, e não diz qual status um webhook apagado devolve no envio; `401` é "The `Authorization` header was missing or invalid" e `404` é "The resource at the location specified doesn't exist" [1][2].

## Menções: o caso que a doc não fecha

O objeto `allowed_mentions` tem `parse` (array de `"roles"`, `"users"`, `"everyone"`, este último controlando `@everyone` e `@here`), `roles`, `users` (até 100 cada) e `replied_user` [3].

- `{"parse": []}` é a forma que a doc documenta para "completely suppress all mentions" [3].
- A doc diz que "the `parse` field is **mutually exclusive** with the other fields", mas o **único** exemplo que ela marca como "validation error" é o `parse` nomeando o mesmo tipo da lista explícita: `"parse": ["users"]` junto de `"users": ["1234", "5678"]` [3].
- A doc **não** tem exemplo de suprimir tudo e ainda mencionar um usuário, e não afirma em lugar nenhum que `users` sozinho (sem `parse`) suprime `@everyone` [3]. Por isso nenhuma das duas formas se decide só pela doc.
- **Quem decide**: a [discord.py](https://github.com/Rapptz/discord.py/blob/master/discord/mentions.py), o cliente mais usado da API, manda `parse` **sempre**, e para "só este usuário" (`everyone=False, roles=False, users=[u]`) o `AllowedMentions.to_dict` produz `{"users": [...], "replied_user": True, "parse": []}` [4]. A forma com `parse: []` **e** `users` é, portanto, a que roda em produção, e é a única cuja supressão a doc afirma. É a que o Provider usa.
- "Do note the API will silently ignore entities whose id are present in the `allowed_mentions` field, but not in the content of the message": o id tem de aparecer no conteúdo para notificar [3].

## Fontes

1. [Execute Webhook](https://docs.discord.com/developers/resources/webhook) (o host `discord.com` redireciona 301 para `docs.discord.com`)
2. [Rate Limits](https://docs.discord.com/developers/topics/rate-limits) e [Opcodes and Status Codes](https://docs.discord.com/developers/topics/opcodes-and-status-codes)
3. [Message resource](https://docs.discord.com/developers/resources/message), seções Embed Limits e Allowed Mentions
4. [`discord/mentions.py`](https://github.com/Rapptz/discord.py/blob/master/discord/mentions.py) da discord.py (MIT, Copyright (c) 2015-present Rapptz), método `AllowedMentions.to_dict`
