# Spec: channels

Status: implementada (PR #104)

Terceira das 12 specs do v2, depois de [`tenancy`](tenancy.md). Ela entrega as rotas de entrega de cada Project e o que o binário sabe sobre cada Provider:
- o recurso **Channel**, com `settings`, `credentials` write-only e `rate_limit`;
- a cifragem das credenciais com `CREDENTIALS_KEY` e o subcomando `rotate-credentials` ([ADR 0006](../adr/0006-channel-credentials-encryption.md));
- as declarações e a validação que o port `Notifier` ganha, e o `GET /v1/providers`;
- o Resend lendo a configuração do Channel, e o Provider `fake` atrás de `FAKE_PROVIDER_ENABLED`;
- o cache de Channels do worker, pronto para `direct-message` usar.

Quem usa: o sistema integrado com uma Project key `manage` ou `admin`, que cadastra os Channels do seu Project, e quem opera a instância, que gera e rotaciona a `CREDENTIALS_KEY`. A UI futura monta o formulário do Channel a partir de `GET /v1/providers`.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Channel**, **Provider**, **Address**). Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Channels e credenciais de Provider por Project](https://github.com/felipemaejima/message-dispatcher/issues/19#issuecomment-8124735519), com o [ADR 0002](../adr/0002-api-managed-configuration.md), o [ADR 0003](../adr/0003-project-configured-channels.md) e o [ADR 0006](../adr/0006-channel-credentials-encryption.md);
- [Templates: renderização, variáveis e variantes por Channel](https://github.com/felipemaejima/message-dispatcher/issues/15#issuecomment-8121902503), para os campos de conteúdo declarados pelo Provider;
- [Novos Providers concretos no v2](https://github.com/felipemaejima/message-dispatcher/issues/24#issuecomment-8127169129) e [Plano de benchmark e metas de escala](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791), para o `fake`;
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [Deploy: Compose em prod e Kubernetes opcional](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185) e [CI de pull request](https://github.com/felipemaejima/message-dispatcher/issues/26#issuecomment-8127708613);
- [Contrato de telemetria: logs, métricas, tracing e health de API e worker](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e a [resolução de `tenancy`](https://github.com/felipemaejima/message-dispatcher/issues/29#issuecomment-8128553628).

## Channel

Uma rota de entrega nomeada, presa a um Project e ligada a exatamente um Provider ([ADR 0003](../adr/0003-project-configured-channels.md)).

| Campo | Regra |
|---|---|
| `name` | slug imutável, `^[a-z0-9-]{1,64}$`, único no Project. Não há renomear: "renomear" é criar outro Channel e repor os Templates |
| `provider` | nome de um Provider registrado no processo (ver [Registro de Providers](#registro-de-providers)) |
| `address_label` | obrigatório e sem padrão, `^[a-z][a-z0-9_]{0,63}$`. Os rótulos são livres, sem declaração prévia pelo Project. O formato de identificador existe porque `{{.recipient.addresses.e-mail}}` não compila |
| `settings` | objeto com o que não é segredo (Resend: `from`). Volta na leitura |
| `credentials` | objeto com os segredos (Resend: `api_key`). É cifrado e **nunca volta**, nem como máscara |
| `rate_limit` | número > 0, em req/s por réplica. Omitido ou `null` significa ilimitado |

- **Leitura**: `{name, provider, address_label, settings, rate_limit, credentials_updated_at, created_at, updated_at}`. O `credentials_updated_at` muda a cada envio de `credentials`, mesmo com valores iguais.
- As regras de `name` e de `address_label` são funções de `internal/domain`. A de `address_label` é a mesma que `recipients-groups` usa para as chaves de `addresses`.
- O timeout da chamada ao Provider **não** fica no Channel: é constante no adapter (ver [Resend](#resend)).
- O `rate_limit` é guardado e validado aqui. O token bucket que o aplica, por réplica, e o adiamento acima de 5 s são do [Rate limit por Channel em `delivery-guarantees`](delivery-guarantees.md#rate-limit-por-channel).
- **Sem fallback**: não há Channel padrão da instância. Num Project sem Channels, toda Delivery termina `failed` com `channel_not_configured` (`direct-message`).

## O port `Notifier`

Um `Notifier` por Provider e por processo, montado em `cmd/main.go`. O port ganha dois métodos, sem interface nova, e o `Send` passa a receber a configuração do Channel:

```go
type Notifier interface {
	Fields() domain.ProviderFields
	ValidateChannel(settings, credentials map[string]any) error
	Send(ctx context.Context, channel domain.ChannelConfig, delivery domain.OutboundDelivery) (providerMessageID string, err error) // desde direct-message
	ParseReports(channel domain.ChannelConfig, header http.Header, body []byte) ([]domain.DeliveryReport, error) // desde delivery-reports
}
```

**Onde mora o contrato de cada método**, que esta spec não concentra:

| Método | Contrato em |
|---|---|
| `Fields` | aqui ([`Fields`](#fields-o-que-o-provider-declara) e [Checagem declarativa](#checagem-declarativa)), menos o `MaxAttempts`, de [`delivery-guarantees`](delivery-guarantees.md#máximo-de-attempts) |
| `ValidateChannel` | aqui ([`ValidateChannel`: a validação semântica](#validatechannel-a-validação-semântica)) |
| `Send` | [`direct-message`](direct-message.md#classificação-do-send), com as classes de erro e o que vira Attempt |
| `ParseReports` | [`delivery-reports`](delivery-reports.md#o-port-notifier-parsereports), com a rota que o chama |

Um Provider concreto tem spec própria, que junta as quatro pontas: [`discord`](discord.md) é a primeira.

### `Fields`: o que o Provider declara

`domain.ProviderFields` traz três listas, duas declarações escalares e os tipos em `internal/domain`:

- `Settings` e `Credentials`: campos com `name`, `kind` (`string`, `number` ou `boolean`) e `required`;
- `Content`: campos com `name`, `kind` (`html`, `text` ou `line`) e `required`, como decidido em [Templates](https://github.com/felipemaejima/message-dispatcher/issues/15#issuecomment-8121902503);
- `AddressOptional bool`: `true` quando o Provider alcança o Recipient sem Address, e então um Recipient sem o `address_label` do Channel recebe a Delivery em vez de terminar `skipped` com `missing_address` ([`discord`](discord.md#address-opcional)). O zero valor, `false`, é o Address obrigatório, que o Resend e o `fake` declaram. Sai em `GET /v1/providers` como `address_optional`. O `address_label` do Channel continua obrigatório em todo Provider;
- `MaxAttempts int`: o máximo de Attempts por Delivery, de 0 a 8, com 0 significando o padrão de 8 ([Máximo de Attempts](delivery-guarantees.md#máximo-de-attempts)). O registro de `cmd/main.go` recusa outro valor, e o processo não sobe. O Resend, o `discord` e o `fake` declaram 0, e o campo não aparece em `GET /v1/providers`.

Os campos de conteúdo são declarados e expostos aqui. Quem os confere é `direct-message` (o `content` da Direct message, no worker) e `templates` (no cadastro e no envio).

### Checagem declarativa

Uma função de `internal/domain` confere `settings` e `credentials` contra a declaração do Provider e devolve todos os erros de uma vez:
- campo não declarado: `unknown`;
- campo `required` ausente, ou `string` vazia: `required`;
- valor de outro tipo JSON que o `kind` declarado: `kind`. Como todo `kind` é escalar, um objeto ou uma lista aninhados caem aqui.
- `null` num campo declarado, ou `string` vazia num campo que não é `string`, é outro tipo JSON: `kind`, mesmo num campo opcional. Para não definir um campo opcional, omita-o.
- `string` com o caractere NUL (`\u0000`) num campo declarado: `nul`, porque o jsonb do Postgres não guarda NUL. Vem depois de `required` e `kind`, então um NUL num campo que não é `string` continua `kind`. Uma chave com NUL não é declarada e continua `unknown`.

Os números de `settings` e `credentials` são `float64`, como o `encoding/json` os decodifica, sem regra própria de teto: o `float64` já tem o seu (~1,8e308), e um número além dele não decodifica e responde 400 `json`.

Cada campo gera no máximo um erro. Os erros saem na ordem da declaração, e os `unknown` depois, por nome.

Omitir `settings` ou `credentials` equivale a `{}`, o que basta para um Provider sem campo obrigatório, como o `fake`.

### `ValidateChannel`: a validação semântica

- Roda **só na API**, depois da checagem declarativa, na criação e em todo `PATCH` que troque o `provider` ou mexa em `settings` ou `credentials`. Recebe os objetos finais, depois da troca.
- Não chama a rede. O cadastro **não testa a credencial** contra o Provider: uma chave errada aparece como Delivery `failed` (`provider_rejected`). Um "testar Channel" fica como sugestão para a UI.
- A mensagem do erro vai no `detail` do 422. Ela nunca ecoa o valor de uma credencial, e isso é regra para quem escreve o adapter de um Provider.

### `Send`

- `domain.ChannelConfig` leva `settings` e `credentials` já decifradas.
- A assinatura é a de [`direct-message`](direct-message.md#classificação-do-send): `Send(ctx, domain.ChannelConfig, domain.OutboundDelivery) (providerMessageID string, err error)`, com a Delivery (id, [referência opaca](delivery-reports.md#referência-opaca-da-delivery), Address, conteúdo) e o erro classificado em `*domain.ProviderError` (`permanent`/`transient`/`rate_limited`).
- O adapter pode guardar clientes por credencial internamente. A factory por Channel foi rejeitada, porque seria uma interface sem segunda implementação.

### `ParseReports`

`ParseReports(channel domain.ChannelConfig, header http.Header, body []byte) ([]domain.DeliveryReport, error)` verifica a assinatura do webhook do Provider com o segredo do Channel e traduz o corpo para os Delivery reports, sem I/O. `domain.ErrNoReports` é o Channel que não recebe reports, e `domain.ErrInvalidSignature`, a assinatura recusada. O contrato, os erros e a rota que o chama são de [`delivery-reports`](delivery-reports.md#o-port-notifier-parsereports).

### Registro de Providers

- Uma função de `cmd/main.go` monta o `map[string]ports.Notifier`, usada igual por `serve` e `work`. A chave é o nome do Provider (`resend`, `discord`, `fake`).
- O `fake` só entra no mapa com `FAKE_PROVIDER_ENABLED=true`. Ausente ou com outro valor, ele não existe para o processo.
- **Provider fora do registro** (o `fake` desligado, ou um Provider removido no futuro): a API recusa criar um Channel para ele ou repontar para ele, com 422 e a regra `unknown` no campo `provider`, a mesma resposta de um nome que nunca existiu. Ler e apagar continuam permitidos, e também o `PATCH` só de `address_label` ou `rate_limit`. Um `PATCH` que mexe em `settings` ou `credentials` de um Channel assim responde o mesmo 422, porque não há `Notifier` para validar. No worker, a Delivery termina `failed` com `channel_not_configured` (`direct-message`).

## Providers do v2

Só o Resend e o `fake`, como decidido em [Novos Providers concretos no v2](https://github.com/felipemaejima/message-dispatcher/issues/24#issuecomment-8127169129). Depois do v2 entrou o `discord`, que tem spec própria: [`discord`](discord.md). Cada Provider concreto novo segue por lá, uma spec por Provider.

### Resend

| Lista | Campos |
|---|---|
| `settings` | `from` (`string`, obrigatório) |
| `credentials` | `api_key` (`string`, obrigatório), `webhook_secret` (`string`, opcional) |
| `content` | `subject` (`line`, obrigatório), `html` (`html`, obrigatório), `text` (`text`, opcional) |

- `ValidateChannel` recusa um `from` que `net/mail.ParseAddress` não aceita e, presente, um `webhook_secret` fora de `whsec_` seguido de uma chave não vazia em base64 padrão.
- O adapter não lê mais env var. Ele tem um `http.Client` único, com timeout constante de **15 s**, abaixo dos 20 s decididos e dentro do `stop_grace_period` de 30 s do worker. O cliente do SDK é criado com esse `http.Client` e a `api_key` do Channel (`resend.NewCustomClient`), e o `Send` passa o `ctx` adiante.
- O `webhook_secret` é o segredo de assinatura do webhook do Resend: com ele, o `ParseReports` verifica a assinatura Svix e traduz os eventos ([`delivery-reports`](delivery-reports.md#resend)). Sem ele, o Channel não recebe reports.

### `fake`

Um Provider de verdade em `internal/providers/notifiers/fake`, em processo e sem rede. Ele é a segunda implementação que prova a costura `Notifier`/Channel.

| Lista | Campos |
|---|---|
| `settings` | `latency_ms`, `jitter_ms` e `error_rate`, todos `number` e opcionais, com padrão 0 |
| `credentials` | nenhum |
| `content` | os mesmos do Resend: `subject` (`line`, obrigatório), `html` (`html`, obrigatório), `text` (`text`, opcional) |

- O conteúdo igual ao do Resend permite que um Template sirva aos dois e que o benchmark renderize o mesmo que um envio real.
- `ValidateChannel` exige `latency_ms` e `jitter_ms` inteiros de 0 a 60000 (um minuto), e `error_rate` entre 0 e 1. O teto mantém a espera do `Send` dentro de um `time.Duration` e de um tempo que um benchmark usa.
- `Send` espera `latency_ms` ± um valor uniforme em `jitter_ms`, nunca abaixo de 0, e respeita o cancelamento do `ctx`. Com probabilidade `error_rate`, devolve um erro. A classificação desse erro como `transient` é de `direct-message`.
- Não emite Delivery reports: `ParseReports` devolve sempre `domain.ErrNoReports`, e a [rota de webhook](delivery-reports.md#fake) responde 404 para um Channel dele.

## Rotas

Todas sob `/v1`, com as regras gerais de [`foundation`](foundation.md#api-regras-gerais) e o middleware de [`tenancy`](tenancy.md#middleware-de-autenticação). Só as chaves `manage` e `admin` alcançam estas rotas. A `publish` não lê nem a lista.

| Rota | Resposta |
|---|---|
| `POST /channels` | 201 com o Channel e `Location: /v1/channels/{name}`; 409 se o nome já existe no Project |
| `GET /channels` | página de Channels do Project, por `name` asc |
| `GET /channels/{name}` | o Channel |
| `PATCH /channels/{name}` | 200 com o Channel |
| `DELETE /channels/{name}` | 204 |
| `GET /providers` | as declarações dos Providers registrados no processo |

- **Criação**: `{name, provider, address_label, settings, credentials, rate_limit}`. `settings`, `credentials` e `rate_limit` podem ser omitidos.
- **`PATCH`**: aceita `provider`, `address_label`, `settings`, `credentials` e `rate_limit`. O `name` não é campo do `PATCH`, então mandá-lo responde 400 como qualquer campo desconhecido.
  - Um objeto enviado substitui o atual inteiro. Um campo omitido mantém o valor atual.
  - `rate_limit: null` define ilimitado.
  - Trocar o `provider` exige `settings` e `credentials` no mesmo pedido, senão 400.
  - Quando o pedido troca o `provider` ou mexe em `settings` ou `credentials`, a checagem declarativa e o `ValidateChannel` rodam sobre o resultado, com as credenciais atuais decifradas se não vierem no pedido. Se nenhuma chave as decifrar, responde 422 com a regra `unreadable` no campo `credentials`, e mandar `credentials` novas resolve.
  - Um `PATCH` sem nenhum campo responde 200 com o Channel, sem escrita e sem linha de auditoria.
  - `null` num campo do `PATCH` conta como enviado, com o valor vazio, como na criação: `settings` e `credentials` viram `{}`, `rate_limit` volta a ilimitado, `provider` vira `""` (422 `unknown`) e `address_label` vira `""` (400 `pattern`).
  - A troca de `provider` é pelo valor: só um `provider` diferente do guardado é troca. Um igual ao atual não exige nada nem dispara a validação, para que a UI reenvie o formulário inteiro sem as `credentials`, que são write-only. Numa troca, cada um de `settings` e `credentials` que falta sai no 400 com a regra `required` (`{"field": "settings", "rule": "required"}`), decidido depois de ler o Channel.
  - A ordem é: `name` da rota fora da regra, 404 sem consultar o banco; o 400 do corpo (`address_label` e `rate_limit`); o 404 do Channel inexistente; o `PATCH` vazio; o 400 da troca de `provider` sem `settings` e `credentials`; e, se o pedido troca o `provider` ou mexe em `settings` ou `credentials`, `provider` fora do registro, `unreadable`, a checagem declarativa e o `ValidateChannel`; por último, numa troca de `provider`, o 409 `in-use` ([Channel em uso](templates.md#channel-em-uso)), cuja extensão `templates` lista só os Templates cuja versão atual não passa no Provider novo. Como o 400 da troca vem depois da leitura, um corpo com os dois responde só o primeiro.
  - `updated_at` muda em todo `PATCH` com campo, e `credentials_updated_at` só quando vêm `credentials`. O blob cifrado só é regravado quando vêm `credentials`: um `PATCH` sem elas mantém o blob como está, inclusive o ilegível, que outra chave ainda pode abrir.
  - Dois `PATCH` simultâneos no mesmo Channel nunca gravam uma mistura que nenhuma validação viu. A escrita é condicional: `UPDATE … WHERE project, name AND updated_at =` o lido. Se outra escrita mudou ou apagou a linha desde a leitura, nada é gravado, nem a linha de auditoria, e o pedido refaz leitura → merge → validação → escrita sobre o estado novo, até gravar ou até o `ctx` do pedido acabar. Cada repetição quer dizer que outro escritor gravou. O resultado é o de quem gravou por último, sempre validado sobre a linha que substituiu. A repetição pode mudar a resposta: um 422 ou 400 decidido sobre o estado novo, ou 404 se o Channel foi apagado. Não há status de conflito.
  - Para a guarda valer, o `updated_at` gravado é sempre maior que o lido: o relógio do processo truncado ao microssegundo (a precisão do `timestamptz`) ou, se não passar do lido, o lido + 1 µs, contra relógio atrasado de outra réplica. Por isso o `updated_at` de uma linha só cresce, e nenhuma escrita reproduz o valor que outra leu. Resta um caso: o Channel apagado e recriado entre a leitura e a escrita com o `created_at` no mesmo microssegundo do `updated_at` lido.
- **`DELETE`**: físico, e o `name` fica livre na hora. A linha de auditoria leva o `before` e o `after` nulo. O histórico guarda o nome do Channel como texto e o Provider na Attempt, e o `audit_log` guarda o `before`. Apagar é recusado com 409 `in-use` enquanto a versão atual de um Template não apagado declarar o Channel, e repontar quando essa versão não passa no Provider novo ([Channel em uso](templates.md#channel-em-uso)). O 409 do `DELETE` vem depois do 404, e a extensão `templates` lista todos os Templates que o declaram.
- **404**: Channel inexistente no Project da chave, inclusive quando o nome existe em outro Project.
- **`GET /providers`**: `{"data": [{"name", "settings", "credentials", "content", "address_optional"}], "next_cursor": null}`, por `name` asc, com a lista de campos de cada Provider na ordem da declaração. Usa o formato de página de toda listagem, mas não pagina: são poucos itens, que vêm da memória do processo, e `limit`/`cursor` são ignorados. Uma lista sem campos (as `credentials` do `fake`) sai `[]`, nunca `null`.

### Status

| Caso | Status | `type` |
|---|---|---|
| `name`, `address_label` ou `rate_limit` fora da regra; `PATCH` que troca o `provider` sem `settings` e `credentials` (regra `required`); `name` no `PATCH` (regra `unknown`) | 400 | `validation` |
| nome já existe no Project | 409 | `already-exists` |
| `DELETE`, ou `PATCH` que troca o `provider`, de um Channel declarado pela versão atual de um Template não apagado ([Channel em uso](templates.md#channel-em-uso)) | 409 | `in-use` |
| `provider` fora do registro; checagem declarativa; `ValidateChannel`; credenciais ilegíveis no `PATCH` | 422 | `invalid-configuration` |

O 422 usa o mesmo `errors[]` de `foundation`, com o caminho JSON no `field` (`settings.from`, `credentials.api_key`, `provider`) e a regra (`unknown`, `required`, `kind`, `nul`, `unreadable`). O erro do `ValidateChannel` leva a mensagem no `detail`, sem `errors[]`.

- O 400 lista todos os campos fora da regra de uma vez (no `PATCH`, menos o `required` da troca de `provider`, que vem depois da leitura): `name` e `address_label` com a regra `pattern`, e `rate_limit` ≤ 0 com a regra `gt`. Ele vem antes de qualquer 422: o registro e a declaração do Provider só são conferidos num pedido sem 400.
- `provider` ausente ou vazio é um nome fora do registro: 422 com a regra `unknown` no campo `provider`.
- A ordem é 400, `provider` fora do registro, checagem declarativa, `ValidateChannel` e, por último, o 409 da gravação.
- `GET /channels/{name}` com um `name` fora da regra responde 404 sem consultar o banco, e o `cursor` da listagem cuja chave não é um `name` válido responde 400 `validation`.

## Cifragem das credenciais

Como no [ADR 0006](../adr/0006-channel-credentials-encryption.md):

- **AES-256-GCM** da stdlib sobre o objeto `credentials` inteiro serializado em JSON, um blob por Channel. O blob é o nonce aleatório de 12 bytes seguido do texto cifrado com a tag.
- **AAD** = `project` + `/` + nome do Channel. Nenhum dos dois slugs aceita `/`, então a junção é inequívoca. Copiar o blob para outro Channel ou outro Project faz a decifragem falhar.
- **Onde**: dentro do adapter Postgres de Channels. Ele cifra ao gravar e decifra ao ler, e o core só vê credenciais em claro. O adapter recebe as chaves já decodificadas na construção.
- **`CREDENTIALS_KEY`**: 32 bytes em base64 padrão (a saída de `openssl rand -base64 32`). Ausente ou mal formada, o processo não sobe, e o erro lista a variável como as demais obrigatórias. Nesta spec, exigem a chave o `serve` e o `rotate-credentials`. O `work` passa a exigi-la em `direct-message`, quando ganha o pool e começa a ler Channels. O `migrate` e o `instance-key` não precisam dela.
- **`CREDENTIALS_KEY_PREVIOUS`**: opcional, no mesmo formato e com a mesma regra de boot quando tem valor. Vazia conta como ausente, porque o `.env.example` a traz em branco e o `compose.yml` a repassa assim (`${CREDENTIALS_KEY_PREVIOUS:-}`). A decifragem tenta a chave atual e, se a tag GCM falhar, a anterior. Não há id de chave por linha.
- **Credencial que nenhuma chave decifra**: o processo sobe normalmente. O adapter devolve o Channel marcado como credencial ilegível, sem as `credentials`, e quem lê decide: a API responde o 422 do `PATCH` acima, e o cache do worker trata o Channel como não configurado.

### Subcomando `rotate-credentials`

Recifra com a chave atual toda credencial que a atual ou a anterior decifram. Precisa de `DATABASE_URL`, `CREDENTIALS_KEY` e, para ter efeito, `CREDENTIALS_KEY_PREVIOUS`.

- Lê numa query só o `project`, o nome e o blob de todos os Channels, e regrava cada um no seu próprio `UPDATE … WHERE` o blob ainda é o lido, sem transação que os junte. Se um `PATCH` concorrente trocou as credenciais no meio, a linha é pulada, porque o `PATCH` já gravou com a chave atual. A linha pulada não entra em nenhuma das contagens.
- O `UPDATE` troca só o blob: `credentials_updated_at` e `updated_at` ficam, porque as credenciais em claro são as mesmas.
- Lê as mesmas variáveis do `serve` (`DATABASE_URL`, `CREDENTIALS_KEY`, `CREDENTIALS_KEY_PREVIOUS` e `LOG_LEVEL`), e a falta de uma sai com 1 listando todas, como no boot. Uma falha do banco no meio sai com 1 num log `error`; o que já foi regravado fica, e rodar de novo termina o resto.
- Uma credencial que nenhuma das duas chaves decifra fica como está e sai num log `error` com o `project` e o Channel.
- No fim, um log `info` com as contagens de recifradas e de ilegíveis. Sai com 0 se não houve ilegível, e com 1 se houve.
- Pode rodar de novo sem dano: só troca o nonce.
- **Fora do `audit_log`**, como o `instance-key`: é escrita de CLI, sem uma chave como ator.
- **Como rodar**: em prod, `docker compose run --rm api rotate-credentials` (o serviço `api` já tem a imagem, o `DATABASE_URL` e a `CREDENTIALS_KEY`; o `migrate` não tem a chave). Em dev, o mesmo comando com os dois Compose, que o `make rotate-credentials` roda com os valores de dev do `Makefile`.
- **Procedimento**, documentado no README: `CREDENTIALS_KEY_PREVIOUS` = a velha, `CREDENTIALS_KEY` = a nova, reiniciar `api` e `worker`, rodar `rotate-credentials`, remover `CREDENTIALS_KEY_PREVIOUS` e reiniciar de novo. A rotação é opcional. Trocar a chave sem esse procedimento invalida as credenciais antigas: cada Channel volta a valer com um `PATCH` de `credentials` novas.

## Cache de Channels do worker

Entregue nesta spec, em `internal/application`, com testes unitários sobre o fake em memória do port. A ligação no handler da Publication é de `direct-message`, junto com o pool do `work`.

- Em memória, por réplica, com chave (`project`, `name`) e TTL constante de **30 s** contado da carga. A entrada guarda o Channel com as credenciais já decifradas.
- **Cache negativo**: o nome inexistente também é guardado, para que um nome errado não vire uma query por Publication. A credencial ilegível é guardada como não configurada.
- **Miss**: uma query só busca todos os nomes da Publication que faltam ou expiraram no cache (`project` + lista de nomes).
- **Varredura**: num miss, se a última varredura tem mais de 30 s, as entradas expiradas saem do mapa. Assim o mapa guarda só o que foi pedido nos últimos 30 s, e nomes inventados não crescem a memória sem limite.
- **Credencial ilegível**: cada carga que a encontra gera um log `error` com o `project` e o Channel, sem o segredo. É no máximo um por Channel, por réplica, a cada 30 s.
- **Propagação**: uma troca de credencial, taxa, `address_label` ou Provider, ou uma exclusão, chega ao worker em até 30 s. O README diz isso.
- **Contrato**: `ChannelCache.Channels(ctx, project, names)` devolve um mapa por nome só com os Channels configurados. Fora do mapa é não configurado, seja nome inexistente, credencial ilegível ou nome fora da regra. Um nome fora da regra de `name` (um NUL, que o Postgres nem guarda) não vai ao banco nem entra no mapa, como no `GET /channels/{name}`. Se a query falha, o erro volta e nada é guardado. O port ganha `ChannelsByName(ctx, project, names)`: uma query `name = ANY(...)`, em que nome ausente simplesmente não volta e o ilegível volta marcado.
- Duas Publications que erram o cache ao mesmo tempo podem repetir a query. `// ponytail: miss concorrente repete a query; singleflight se o benchmark acusar.` O [S1 e o S2](benchmark.md#constantes-e-atalhos-que-o-benchmark-decide) contam as buscas. Elas crescem com o `prefetch` no S1 (de dezenas no 100 a ~1.300 no 800, [registro da calibração](../benchmarks/2026-12-29-s1-prefetch.md)) e com as pausas no S2 (66 a 94 por rodada no gate, até ~1.200 a 1.537/s, [registro do gate](../benchmarks/2026-12-29-s2.md)), mas somam dezenas de ms por rodada, até ~100, e não acusam.
- **Bucket e semáforo** ([`delivery-guarantees`](delivery-guarantees.md#rate-limit-por-channel)): a entrada de um Channel configurado guarda um `rate.Limiter` com a taxa do `rate_limit` e burst 1 (nenhum com `rate_limit` nulo) e um semáforo de 400 (`channelSlots`, [`delivery-guarantees`](delivery-guarantees.md#semáforo-por-channel)). A recarga aplica uma taxa nova com `SetLimit` no limiter existente, sem recriá-lo, e mantém o semáforo, inclusive quando outra chamada varre a entrada durante a query da recarga. Uma entrada varrida antes de alguém a pedir leva os dois, e a próxima carga começa com o bucket cheio.

## Postgres

- **Migration `002_channels.sql`**: tabela `channels` com `project` (FK para `projects`), `name`, `provider`, `address_label`, `settings` jsonb, `credentials` bytea, `rate_limit` double precision nulo, `credentials_updated_at`, `created_at` e `updated_at`. A chave primária é (`project`, `name`), com `check` do formato de `name` e de `address_label` e `rate_limit > 0`.
- **Port** em `internal/ports`, implementado em `internal/providers/postgres/`: criar, ler, listar, alterar e apagar um Channel, e buscar vários nomes de um Project numa query (o miss do cache). As escritas recebem a entrada de auditoria junto com o dado, e o adapter grava os dois numa transação, como em [`tenancy`](tenancy.md#audit_log). O fake em memória dos testes unitários faz as vezes da segunda implementação.
- O `rotate-credentials` lê e regrava pelo mesmo adapter, fora do port do core: é o `cmd/main.go` que o chama.

## Auditoria

Cada escrita de Channel grava a sua linha no `audit_log`, pelo mecanismo de `tenancy`:
- `resource_type` `channel`, `resource_id` = `name`, `action` `create`, `update` ou `delete`;
- `before`/`after` com a forma de leitura do Channel. As `credentials` nunca entram, nem cifradas. Uma troca de credencial aparece como `credentials_updated_at` diferente.
- O `before` do `delete` é a linha que o `DELETE … RETURNING` apagou, preenchida pelo adapter na transação da auditoria, como no [`DELETE` de Recipient](recipients-groups.md#merge-sob-lock): um `PATCH` concorrente não o deixa velho.

## Fluxo v1 até `direct-message`

O v1 saiu em [`direct-message`](direct-message.md#remoção-do-v1), com `RESEND_API_KEY` e `EMAIL_FROM`.

## Compose, `Makefile` e CI

- **`compose.yml`**: o `api` recebe `CREDENTIALS_KEY: ${CREDENTIALS_KEY:?}` e `CREDENTIALS_KEY_PREVIOUS: ${CREDENTIALS_KEY_PREVIOUS:-}`. Sem a primeira, o Compose recusa subir, como sem as senhas. O `worker` só as recebe em `direct-message`, quando passa a ler Channels. O `FAKE_PROVIDER_ENABLED` fica desligado: o `compose.yml` não o repassa, então no Compose de prod o `fake` não existe nem com a variável no `.env`.
- **`compose.dev.yml`**: `FAKE_PROVIDER_ENABLED=true` em `api` e `worker`.
- **`Makefile`**: exporta `CREDENTIALS_KEY` com um valor fixo de dev quando o `.env` não a define, como já faz com `POSTGRES_PASSWORD`. O valor fica num comentário que diz que é só de dev. O alvo `rotate-credentials` roda o subcomando pelos dois Compose, como o `instance-key`.
- **Job `integration`**: o ambiente do `make up` já sobe com o `fake` ligado e com a chave de dev, sem segredo no CI. Os testes de integração do adapter Postgres de Channels rodam ali, com chaves geradas pelo próprio teste. A partir de `direct-message`, os testes ponta a ponta enviam pelo `fake`.

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: os paths das seis rotas, com `security` `bearer`. O schema do Channel marca `credentials` como `writeOnly`.
- **`docs/api/problems.md`** ganha `invalid-configuration` (422): o JSON está bem formado, mas a configuração atual o recusa (aqui, o Provider fora do registro, a declaração ou a validação do Provider, ou as credenciais ilegíveis). `templates` e `flows` reaproveitam esse `type`.

## Log

- `credentials`, a `CREDENTIALS_KEY` e a `CREDENTIALS_KEY_PREVIOUS` nunca entram em log, em nenhum nível. Os `settings` também não entram: só o nome do Channel e o Provider.
- O log `error` de credencial ilegível leva `project` e `channel`. O `info` do `rotate-credentials` leva as contagens. Os demais campos e níveis são de [`telemetry`](telemetry.md#log).

## `.env.example`

| Variável | Uso |
|---|---|
| `CREDENTIALS_KEY` | chave de cifragem das credenciais de Channel, 32 bytes em base64. Vazia no exemplo: o prod recusa subir sem ela, e o `make up` usa a de dev. O comentário mostra `openssl rand -base64 32` |
| `CREDENTIALS_KEY_PREVIOUS` | opcional, só durante a rotação |
| `FAKE_PROVIDER_ENABLED` | `true` liga o Provider `fake`. Desligado no prod, ligado no `compose.dev.yml` |

## Docs que mudam junto

- **`README.md`**: o que é um Channel e como cadastrá-lo, a geração da `CREDENTIALS_KEY`, o procedimento de rotação, o aviso de que perder a chave invalida as credenciais (sem barrar o boot), a propagação em até 30 s, a ausência de fallback e o `FAKE_PROVIDER_ENABLED`. Na tabela de comandos, `rotate-credentials`. Na de variáveis, as três acima.
- **`docs/specs/foundation.md`**: o `Makefile` passa a exportar também a `CREDENTIALS_KEY` de dev, e no fluxo v1 quem lê `RESEND_API_KEY`/`EMAIL_FROM` passa a ser o `cmd/main.go`, não o adapter do Resend.
- **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.
- **`.env.example`**: como acima.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| Conferir o `content` da Direct message no worker, `Send` com a Delivery e o retorno classificado, ligar o cache, `channel_not_configured`, pool do `work` e remoção de `RESEND_API_KEY`/`EMAIL_FROM` | `direct-message` |

Fora do v2: testar a credencial no cadastro, fallback para um Channel da instância, roteamento automático entre Channels, Vault/KMS e outros Providers (SMTP, SMS, push, WhatsApp).

## Critérios de aceite

- Com uma chave `manage`, `POST /v1/channels` com Provider `resend`, `from` e `api_key` responde 201 com `Location`, e nem a resposta, nem o `GET`, nem a linha de `audit_log` trazem a `api_key`. Um `PATCH` com `credentials` novas muda o `credentials_updated_at`.
- Numa instância com `FAKE_PROVIDER_ENABLED` desligado, `GET /v1/providers` não lista o `fake` e criar um Channel `fake` responde 422. No `make up`, as duas coisas funcionam.
- `rotate-credentials` com `CREDENTIALS_KEY_PREVIOUS` = a chave velha recifra tudo, e depois de remover a velha um `PATCH` só de `settings` ainda decifra as atuais. Com uma chave errada, o `serve` sobe e o mesmo `PATCH` só de `settings` responde 422 `unreadable`.
- `serve` sem `CREDENTIALS_KEY`, ou com um valor que não decodifica em 32 bytes, não sobe e diz qual variável falta.
- Os testes unitários provam, com os fakes em memória:
  - 403 para chave `publish` em `/v1/channels` e em `/v1/providers`;
  - 400 em `name` ou `address_label` fora da regra, em `rate_limit` ≤ 0, em `name` no `PATCH` e em troca de `provider` sem `settings` e `credentials`, e 200 num `PATCH` com o `provider` atual sem eles;
  - 409 em nome repetido no Project, e o mesmo nome aceito em outro Project;
  - 422 com `errors[]` para campo desconhecido, obrigatório ausente e `kind` errado, para `provider` fora do registro e para `from` inválido no `ValidateChannel`;
  - `PATCH` que omite `settings` mantém o atual, e `rate_limit: null` volta a ilimitado;
  - um `PATCH` cuja linha outro `PATCH` mudou entre a leitura e a escrita é validado de novo sobre a linha nova, e o `updated_at` gravado passa do lido mesmo com o relógio atrás dele;
  - 404 ao ler um Channel de outro Project;
  - o cache: uma query por miss para todos os nomes que faltam, nenhuma query dentro dos 30 s (inclusive para o nome inexistente), recarga depois do TTL, e credencial ilegível tratada como não configurada;
  - a cifragem: o blob decifra só com a mesma AAD, e a chave anterior decifra quando a atual falha;
  - o `fake`: `error_rate` 1 sempre devolve erro, 0 nunca, e o `ctx` cancelado interrompe a espera.
- O teste de integração do adapter Postgres prova que a coluna `credentials` não contém o texto em claro, que o blob copiado para outro Channel não decifra, que a escrita e a sua linha de `audit_log` entram juntas ou não entram, que a alteração sobre um `updated_at` que não é mais o da linha não grava nada, que o `rotate-credentials` pula a linha alterada no meio, e que o `before` do `DELETE` é a última versão gravada, mesmo depois de um `PATCH` posterior à leitura da `application`. Ele também prova o que a cifragem no adapter tira do alcance dos fakes: com a chave atual errada e a anterior certa, um `PATCH` só de `settings` decifra pela anterior; e, depois do `rotate-credentials` e sem a chave velha, um `PATCH` só de `settings` ainda decifra.
- Uma mensagem v1 publicada pelo management continua sendo entregue pelo Resend.
- `make ci` passa, inclusive o `sqlc generate` sem diff e o drift do OpenAPI com as rotas novas.
