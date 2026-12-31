# Spec: discord

Status: implementada

Primeiro Provider depois do v2. Ela entrega um Provider concreto novo, `discord`, que posta num canal do Discord pelo webhook do canal:
- o Provider `discord` em `internal/providers/notifiers/discord`, com `webhook_url` em `credentials`, o campo de conteúdo `content` e nenhum `settings`;
- a menção opcional do Recipient, montada pelo adapter a partir do Address, com `allowed_mentions` fechado;
- a declaração nova do port `Notifier`, **Address opcional**, e o `GET /v1/providers` que a devolve;
- a classificação dos erros do Discord, inclusive o 404 que nunca é retentado.

Quem usa: quem gere o Project com a chave `manage`, que cadastra o Channel com a URL do webhook; o sistema integrado, que publica para Recipients com ou sem Address no rótulo do Channel; o Recipient, que é mencionado no canal quando tem Address.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Provider**, **Channel**, **Address**, **Recipient**, **Delivery**, **Attempt**). Nenhum termo novo. Decisões de origem:
- [Novos Providers concretos no v2](https://github.com/felipemaejima/message-dispatcher/issues/24#issuecomment-8127169129) e a sua [emenda](https://github.com/felipemaejima/message-dispatcher/issues/24#issuecomment-8256938928), cuja resolução ("no v2 entram só o Resend e o `fake`") previa Provider novo "quando houver um integrador que precise", e que esta spec emenda no ponto de o core não mudar (ver [Address opcional](#address-opcional));
- [Channels e credenciais de Provider por Project](https://github.com/felipemaejima/message-dispatcher/issues/19#issuecomment-8124735519), com o [ADR 0002](../adr/0002-api-managed-configuration.md), o [ADR 0003](../adr/0003-project-configured-channels.md) e o [ADR 0006](../adr/0006-channel-credentials-encryption.md), que mantêm a URL do webhook cifrada em `credentials`;
- a costura e as declarações de [`channels`](channels.md#o-port-notifier), o retry de [`delivery-guarantees`](delivery-guarantees.md#retry-por-delivery) e a classificação do `Send` de [`direct-message`](direct-message.md#classificação-do-send).

Fonte dos números e do contrato HTTP: a doc do Discord ([Execute Webhook](https://docs.discord.com/developers/resources/webhook), [Rate Limits](https://docs.discord.com/developers/topics/rate-limits), [Message](https://docs.discord.com/developers/resources/message)).

## O Provider `discord`

| Lista | Campos |
|---|---|
| `settings` | nenhum |
| `credentials` | `webhook_url` (`string`, obrigatório) |
| `content` | `content` (`text`, obrigatório) |

- `MaxAttempts` é 0 (o padrão de 8 Attempts de [`delivery-guarantees`](delivery-guarantees.md#máximo-de-attempts)).
- O nome e o avatar da mensagem são os configurados no próprio webhook, no painel do Discord. O Provider não declara `username` nem `avatar_url`.
- Sem `settings`, a lista sai `[]` em `GET /v1/providers`, como as `credentials` do `fake`.
- O `discord` entra sempre no registro de Providers de `cmd/main.go`, sem env var: o `FAKE_PROVIDER_ENABLED` existe porque o `fake` é de teste.

### `ValidateChannel`

Depois da checagem declarativa de `domain.ProviderFields.Check`, o `ValidateChannel` recusa uma `webhook_url` que não case com `https://<host>/api/webhooks/<id>/<token>`, com o host numa **allowlist fixa** (`discord.com`, `discordapp.com` e `canary.discord.com`, com `ptb.discord.com`, em qualquer caixa, e **só ASCII**: a dobra Unicode mapeia `İ` (U+0130) para `i`, então `dİscord.com` passaria a allowlist enquanto o `net/http` discaria `xn--discord-7he.com`, um domínio de outra pessoa), `<id>` só dígitos, `<token>` não vazio sem `/`, sem `?` nem `#` em lugar nenhum (o `Send` acrescenta o `?wait=true` dele, que uma query duplicaria e um fragmento engoliria) e sem credenciais na URL.

- **Por que a allowlist**: a URL vem de quem tem a Project key `manage`, e o worker roda na rede do Postgres, do broker e do Redis. Sem a guarda, um Project manda bytes escolhidos por ele a um serviço interno, o que fura o [ADR 0001](../adr/0001-multi-project-tenancy.md). Como o destino legítimo é um punhado de hosts, a allowlist resolve sem o `net.Dialer.Control` que as notas de SMTP da #24 previam para um host livre.
- A mensagem do erro **nunca** ecoa a URL, que carrega o token: o `ValidateChannel` diz só qual é a regra.
- O 422 segue [`channels`](channels.md#status): a mensagem no `detail`, sem `errors[]`.

### `Send`

`POST <webhook_url>?wait=true`, com `net/http` (não há SDK), `Content-Type: application/json` e um `http.Client` único com timeout constante de **15 s**, como o do Resend — abaixo do `stop_grace_period` de 30 s do worker. O `ctx` segue adiante.

Corpo:

```json
{
  "allowed_mentions": {"users": ["111222333444555666"]},
  "content": "<@111222333444555666> o conteúdo renderizado"
}
```

- **A menção é do adapter, não do Template.** Uma menção só resolve se o id também estiver em `allowed_mentions.users`, e um Template não alcança esse campo. Com Address, o adapter prefixa `<@id> ` ao `content` e põe o id em `users`. Sem Address, o corpo leva só `"allowed_mentions": {"parse": []}` e nenhum prefixo.
- **Menção só a quem o Address nomeia.** A doc diz que o `parse` "is **mutually exclusive** with the other fields", e documenta duas formas: `users` sozinho ("Any entities whose id is included can be mentioned") e `parse: []`, que "completely suppress all mentions". O adapter usa exatamente essas duas — `{"users": ["<id>"]}` com Address, `{"parse": []}` sem — e nunca as mistura, porque misturá-las é o exemplo que a doc chama de "validation error".
  - **Risco aceito, a conferir num webhook real**: para a forma `{"users": [...]}`, a doc *não* afirma, em nenhum exemplo, que um `@everyone`, `@here` ou menção de cargo escrito no conteúdo deixa de notificar. A leitura da exclusividade mútua diz que sim (sem `parse`, nenhum tipo é parseado), e é assim que o adapter conta, mas nenhum teste prova: os testes de `httptest` conferem o corpo enviado, não o que o Discord faz com ele. Se a leitura estiver errada, um `@everyone` vindo de variável de Template notifica o servidor numa Delivery com Address. Conferir com um webhook de verdade antes de confiar o conteúdo a um Template de terceiro.
- **Address fora do formato**: um Address que não case com `^[0-9]{17,20}$` (snowflake) vira `*domain.ProviderError` de classe `permanent`, **sem chamar a rede**. O `ValidateChannel` não vê o Address, então esta é a única hora de conferi-lo.
- **Teto de 2000 caracteres**: o `content` final, já com o prefixo da menção, acima de 2000 caracteres é `permanent` **antes** da rede, com erro legível, em vez de gastar um request para colher o 400 do Discord. Nunca é truncado: truncar entrega mensagem errada em silêncio.
- **`?wait=true`**: sem ele, o Discord responde 204 sem corpo e, pela doc, "a message that is not saved does not return an error" — a Attempt gravaria `sent` sobre uma resposta que não garante gravação, e o `provider_message_id` seria sempre nulo. Com ele, a resposta é 200 com o objeto da mensagem, e o `id` dela vira o `providerMessageID` da Attempt. Um 2xx com corpo ilegível ou sem `id` é sucesso com `provider_message_id` nulo, como no Resend.
- **Sem redirect**: o `http.Client` do adapter recusa qualquer redirect (`http.ErrUseLastResponse`), senão a allowlist valeria só para o primeiro salto.
- **A referência opaca da Delivery** (`OutboundDelivery.Ref`) não é enviada: o Discord não tem campo para ela e não emite Delivery reports.

### Classificação dos erros

| Resposta | Classe | Por quê |
|---|---|---|
| 2xx | sem erro | a Attempt é `succeeded` |
| qualquer 4xx fora o 429: 404 (webhook apagado), 401 e 403 (token inválido), 400 (corpo recusado) | `permanent` | repetir o mesmo corpo dá o mesmo erro, e a doc: "If a webhook returns a 404 status you should not attempt to use it again - repeated attempts to do so will result in a temporary restriction". Além disso, 401, 403 e 429 somam no **ban de IP** por pedido inválido (10.000 em 10 min, por IP) |
| 429 | `rate_limited` | — |
| 5xx, timeout, erro de rede | `transient` | — |
| 3xx | `permanent` | o Discord não redireciona a rota de envio, e o adapter não segue redirect nenhum: segui-lo levaria a requisição para fora da allowlist |

- O `http_status` da Attempt é o status, e o `code` é o `code` do corpo de erro do Discord (`{"message": "...", "code": N}`), como texto; sem corpo legível, `code` fica vazio. O `0` é um código de verdade ("General error"), diferente de ausente. Os códigos que esta spec cita (`10015 Unknown webhook`, `50027 Invalid webhook token`) vêm no corpo; a doc não casa cada um com um status, e a classificação não depende disso.
- **O `retry_after` do 429 não adia nada.** Um 429 gasta uma Attempt como qualquer `transient` ([`delivery-guarantees`](delivery-guarantees.md#status-e-classificação)), e o backoff linear da reentrega (2, 4, … 14 min) já é muito maior que o `retry_after` do Discord, que vem em segundos. Ele entra só na mensagem do erro da Attempt. Quem quiser não chegar ao 429 usa o `rate_limit` do Channel.
- **Rate limit do Discord**: o global é 50 requests/s por IP sem header de autorização, e há limite por webhook. O `rate_limit` do Channel (req/s por réplica, [`channels`](channels.md#channel)) é o que o operador ajusta; nada novo é implementado aqui.

### Sem Delivery reports

`ParseReports` devolve sempre `domain.ErrNoReports`: o Discord não informa nada depois de aceitar a mensagem. A rota `POST /v1/webhooks/{project}/{channel}` responde 404 para um Channel `discord`, como para um Channel `fake` ([`delivery-reports`](delivery-reports.md#fake)).

## Address opcional

Hoje um Recipient sem Address no rótulo do Channel termina `skipped` com `missing_address` ([`direct-message`](direct-message.md#ordem)). Para o Discord isso está errado: a mensagem vai para um canal, e o Address só serve para mencionar alguém nela. Um Recipient sem `discord_user_id` deve receber a mensagem **sem menção**, não virar `skipped`.

- **A declaração**: `domain.ProviderFields` ganha `AddressOptional bool`. O zero valor (`false`, Address obrigatório) é o comportamento de hoje, então Resend e `fake` não mudam. Só o `discord` declara `true`.
- **O worker**: no primeiro toque, a linha "sem Address no rótulo do Channel → `skipped`" de [`direct-message`](direct-message.md#ordem) passa a valer **só quando o Provider do Channel exige o Address**. Com `AddressOptional`, a Delivery segue para o `Send` com `OutboundDelivery.Address` vazio, e a coluna `address` da Delivery fica nula. O `recipient_not_found` não muda: um `external_id` que não existe no cadastro continua `skipped`, porque não há Recipient nenhum.
- **A API**: `GET /v1/providers` passa a devolver `{"name", "settings", "credentials", "content", "address_optional"}`. A UI futura usa o campo para dizer no formulário do Channel que o rótulo é opcional. O `address_label` do Channel **continua obrigatório** em todo Provider: ele é a chave pela qual o Address é procurado, exista ele ou não.
- **Por que no core**: a declaração do `Notifier` já é a costura por onde o Provider fala com o core, e é nela que cabe "eu não preciso de Address". A alternativa — obrigar o Project a cadastrar um Address de mentira em todo Recipient — é pior. A mudança é uma condição a mais no primeiro toque, e nenhum `internal/providers` entra em `internal/domain` ou `internal/application`.
- Isto emenda a resolução da [#24](https://github.com/felipemaejima/message-dispatcher/issues/24#issuecomment-8127169129), que previa que um Provider novo não mexeria no core.

## Fora desta spec

- **`embeds`**: [#167](https://github.com/felipemaejima/message-dispatcher/issues/167). O campo de conteúdo `content` cobre o caso de uso; um embed traz declaração aninhada, tetos combinados e escapagem de Markdown.
- **`thread_id`, `thread_name`, `components`, `poll`, anexos e `flags`**: nada declara hoje, e cada um entra como campo novo quando alguém pedir.
- **Bot do Discord** (com token de bot e `POST /channels/{id}/messages`): outro Provider, outra pasta. O webhook não precisa de bot nem de autenticação.
- **Honrar o `retry_after` por Attempt**: pediria atraso por Attempt no retry, que o core não tem e de que o Discord não precisa (ver [Classificação dos erros](#classificação-dos-erros)).

## Testes

- **Unidade**: `ValidateChannel` (URL fora da allowlist, host interno, `id` não numérico, token vazio, `?` ou `#` sozinho — que comeriam o `wait=true` —, credenciais na URL, host que dobra em `discord.com` pelo Unicode (`dİscord.com`, cru e percent-encoded), campo ausente; e a mensagem que não ecoa a URL); o corpo montado com e sem Address (prefixo, `users`, `parse: []`); Address fora do snowflake e `content` acima de 2000 caracteres como `permanent` sem rede; a classificação de cada status contra um `httptest.Server`; o `id` da resposta virando `providerMessageID` e o 2xx ilegível virando sucesso com nulo; `ParseReports` devolvendo `ErrNoReports`.
- **Primeiro toque**: um Recipient sem Address num Channel de Provider com `AddressOptional` é entregue com `address` nulo, e num Provider sem ele continua `skipped` com `missing_address`.
- **Integração**: nenhum teste manda mensagem real para o Discord. O `httptest.Server` cobre o contrato HTTP.

## Docs afetados

- [`channels.md`](channels.md): a seção "Providers do v2" ganha a linha de ponteiro para cá, o `AddressOptional` entra na declaração de `Fields`, e `GET /providers` passa a listar `address_optional`;
- [`direct-message.md`](direct-message.md) e [`recipients-groups.md`](recipients-groups.md): a linha do primeiro toque sem Address, e [`flows.md`](flows.md), que usa a mesma tabela;
- [`delivery-reports.md`](delivery-reports.md): o 404 da rota de webhook vale para `discord` também;
- `docs/api/openapi.yaml`: o `address_optional` em `GET /v1/providers`;
- `README.md`: como cadastrar um Channel `discord` (onde se copia a URL do webhook no painel do Discord) e a lista de casos de 404 da rota de webhook;
- `GLOSSARY.md` e `docs/adr/`: nada muda.
