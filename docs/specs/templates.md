# Spec: templates

Nona das 12 specs do v2, depois de [`benchmark`](benchmark.md). Ela entrega o conteúdo cadastrado:
- o recurso **Template**, com um conteúdo por Channel, versões numeradas e imutáveis e soft delete;
- a validação no cadastro: os campos declarados pelo Provider, as regras estruturais do motor e os comentários condicionais do Outlook;
- o schema `required` opcional por versão;
- a renderização e a conferência do `required`, como funções provadas por testes unitários, e o cache de versões compiladas que o worker usa;
- a recusa (409) de apagar ou repontar um Channel que a versão atual de um Template declara.

Quem usa: o sistema integrado, que cadastra Templates com uma Project key `manage` ou `admin`, e a UI futura, pela mesma API. A `publish` não alcança as rotas. Quem envia por um Template é o Flow, que chega com [`flows`](#fora-desta-spec): esta spec não envia nada, e tudo o que ela entrega se prova sem Flow.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Template**, **Channel**, **Provider**, **Recipient**, **Address**, **Flow**, **Delivery**). Nenhum termo novo. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Templates: renderização, variáveis e variantes por Channel](https://github.com/felipemaejima/message-dispatcher/issues/15#issuecomment-8121902503), com a emenda de [numeração](https://github.com/felipemaejima/message-dispatcher/issues/15#issuecomment-8126023081) e a [pesquisa do motor de templates](https://github.com/felipemaejima/message-dispatcher/blob/research/motor-templates/docs/research/motor-templates.md);
- [Modelo de domínio: receptor, grupo, template e Flow](https://github.com/felipemaejima/message-dispatcher/issues/10#issuecomment-8101426770);
- [Contrato da mensagem na fila v2: uma mensagem para n Channels](https://github.com/felipemaejima/message-dispatcher/issues/12#issuecomment-8103531761), com o [ADR 0003](../adr/0003-project-configured-channels.md);
- [Execução de Flow e fan-out de grupos grandes](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248) e [Modelo do histórico e auditoria](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380), com o [ADR 0005](../adr/0005-outcome-history.md);
- [Channels e credenciais de Provider por Project](https://github.com/felipemaejima/message-dispatcher/issues/19#issuecomment-8124735519), para o 409 do Channel;
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e as resoluções de [`channels`](https://github.com/felipemaejima/message-dispatcher/issues/30#issuecomment-8128800807) e de [`benchmark`](https://github.com/felipemaejima/message-dispatcher/issues/34#issuecomment-8130413516).

## Fatias

O épico começa depois do ticket do gate de [`benchmark`](benchmark.md), que o bloqueia. São três tickets:

1. **Templates**: a migration `<n>_templates.sql`, a compilação com a validação do cadastro (`domain.CompileContent`), a validação do `required`, as sete rotas, as linhas de auditoria e a parte do OpenAPI, do `problems.md` e do README que cabe a elas.
2. **Renderização**, bloqueado pelo 1: os dados do template, o `Render`, o `MissingPaths` e o cache de versões compiladas.
3. **Channel em uso**, bloqueado pelo 1: o 409 `in-use` ao apagar ou repontar um Channel.

O 2 e o 3 são independentes entre si. Cada ticket atualiza as docs que muda (ver [Docs que mudam junto](#docs-que-mudam-junto)). O 2 entrega funções sem chamador no worker até `flows`, como o cache de Channels de [`channels`](channels.md#cache-de-channels-do-worker) esperou `direct-message`.

## Template

| Campo | Regra |
|---|---|
| `key` | obrigatória na criação, slug `^[a-z0-9-]{1,64}$`, pela mesma função do slug de Project, do nome de Channel e da `key` de Group. Única entre os Templates não apagados do Project, e imutável |
| `content` | objeto do nome do Channel para o conteúdo daquele Channel, com pelo menos 1 Channel. A chave segue a regra do nome de Channel. O conteúdo é um objeto do nome do campo para a fonte do template, sempre string |
| `required` | lista opcional de caminhos (ver [Schema `required`](#schema-required)), com padrão `[]` |

- **Leitura**: `{key, version, required, content, created_at}`, onde `created_at` é o da versão. `required` é sempre uma lista, nunca `null`, e `content` volta com as fontes como foram enviadas.
- **Um conteúdo por Channel declarado**, e o Flow envia por todos eles. Os campos de cada conteúdo são os que o Provider do Channel declara em `Fields().Content` ([`channels`](channels.md#fields-o-que-o-provider-declara)), e a UI os lê em `GET /v1/providers`.
- **O Channel precisa existir** no Project no cadastro, com um Provider registrado no processo.

### Versões

- **Numeradas e imutáveis**: 1, 2, 3… Toda edição cria uma versão nova com o conteúdo inteiro, inclusive a que só troca os Channels declarados ou o `required`.
- **A numeração é por (`project`, `key`) e nunca reinicia**: depois do soft delete de `welcome` v3, o próximo `welcome` nasce em v4. Assim todo par (`key`, `version`) é único para sempre no Project, e é ele que identifica uma versão no histórico, no lote do Flow e no cache.
- **Versões nunca são apagadas**: `GET /templates/{key}/versions/{n}` lê qualquer versão que já existiu sob a `key`, inclusive das encarnações apagadas. Um lote pendente sempre lê a sua versão, e a auditoria mostra o que foi enviado.
- **Sem versão quando nada muda**: um `PUT` com `content` e `required` iguais aos da versão atual responde 200 com ela, sem versão nova e sem linha de auditoria. Assim o `PUT` repetido por um retry do cliente não infla a numeração.

### Soft delete

Apagar um Template marca o Template como apagado: ele some das rotas de leitura, de `PUT` e da listagem, e a `key` fica livre para um Template novo, com outro id interno. As versões continuam legíveis por `GET /templates/{key}/versions/{n}`. A recusa de apagar um Template citado por um Flow chega com `flows` (ver [Fora desta spec](#fora-desta-spec)).

## Validação no cadastro

O `POST` e o `PUT` compilam o conteúdo de cada Channel por `domain.CompileContent(content, fields)`, contra o `Fields().Content` do Provider **atual** do Channel. A mesma função roda no 409 de repontar ([Channel em uso](#channel-em-uso)) e roda de novo no envio, contra o Provider atual, quando `flows` a ligar. Ela devolve todos os erros de uma vez, cada um com o caminho e a regra.

### Campos declarados

A checagem declarativa é a função que `direct-message` já usa no `content` da Direct message ([Checagem do conteúdo](direct-message.md#checagem-do-conteúdo)):
- campo não declarado: `unknown`;
- campo `required` ausente ou vazio: `required`.

Um Channel inexistente no Project, ou com Provider fora do registro, dá `unknown` no próprio Channel (`content.<channel>`), sem checar os campos dele.

### Regras estruturais

Valem sempre, para todo campo:

| Regra | `rule` |
|---|---|
| fonte de até **64 KiB** por campo | `too_large` |
| compila: `html/template` no `kind` `html`, `text/template` nos `kind` `text` e `line` | `syntax` |
| a árvore não tem `define`, `template` nem `block` | `forbidden` |
| o pipeline do `range` é uma cadeia de campos só (`.data.items`, `$.data.items`, `$item.tags` ou `.`), nunca uma variável sozinha, um literal ou o resultado de uma função, porque desde o Go 1.22 o `range` aceita inteiro | `forbidden` |
| no máximo **2** `range` aninhados | `forbidden` |
| funções: os builtins menos `call`, sem função própria. Uma função desconhecida já não compila (`syntax`), e `call` é recusado na árvore | `forbidden` / `syntax` |
| no `kind` `html`, uma execução de teste com dados vazios em `io.Discard` não dá erro de escape do `html/template` | `escape` |

- **`missingkey=error`** em todo template compilado, no cadastro e no envio.
- **A execução de teste** só existe para disparar o erro de escape, que o `html/template` só calcula na primeira execução. Um erro que não é `*template.Error` do `html/template`, como uma chave ausente nos dados vazios, é ignorado nela.
- **Status**: os erros vão no 422 `invalid-configuration`, com `errors[]` de [`foundation`](foundation.md#api-regras-gerais) (`{"field": "content.resend.html", "rule": "syntax"}`). As mensagens do compilador nos erros `syntax` e `escape` vão juntas no `detail`, uma por linha, com o caminho do campo. Elas trazem a linha e o trecho da fonte, que é do próprio autor e não é dado de Recipient.
- Os números (64 KiB, 2 níveis) são constantes de `internal/domain`.

### Comentários condicionais do Outlook

O `html/template` remove todo comentário HTML, inclusive o `<!--[if mso]>…<![endif]-->` de que o e-mail depende no Outlook. Por isso, no `kind` `html`:
- **Comentário condicional** é um comentário HTML (de `<!--` até o primeiro `-->`) cujo texto começa com `[if` ou termina com `<![endif]`. Isso cobre `<!--[if mso]>…<![endif]-->` e as duas pontas do padrão que esconde conteúdo do Outlook, `<!--[if !mso]><!-->` e `<!--<![endif]-->`, sem engolir o conteúdo entre elas.
- **Cada comentário condicional sai literal**, como o autor o escreveu, por uma emissão `template.HTML`. Uma ação `{{…}}` dentro dele não é executada: o `html/template` já a removeria junto com o comentário.
- **A troca é do compilador**, depois das regras estruturais rodarem sobre a fonte original, com uma função interna que a fonte do autor não alcança. O cadastro guarda e devolve a fonte original.
- Os outros comentários continuam sendo removidos.

### Schema `required`

Lista opcional de caminhos que a versão exige nos dados, sem tipos e sem JSON Schema, para não trazer uma lib nova à fronteira de confiança:

```json
"required": ["data.order_id", "data.customer.name", "recipient.attributes.first_name"]
```

- **Caminhos aceitos**: `data.<k>(.<k>)*`, `recipient.external_id`, `recipient.attributes.<k>(.<k>)*` e `recipient.addresses.<rótulo>`, com o rótulo na regra de `address_label` de [`channels`](channels.md#channel). Cada `<k>` é um segmento não vazio, sem ponto. `// ponytail: chave com ponto não é expressável no caminho; sintaxe de escape se alguém precisar.`
- Caminho fora dessa forma, ou repetido, responde 400 com o `field` `required[i]`.
- **A API não confere o schema** contra dados: ela não resolve Flows, e quem publica direto na fila não passa por ela. Não há conferência cruzada entre a árvore do template e o schema no v2.
- O que o schema faz no envio está em [Renderização](#renderização).

## Renderização

Esta seção é entregue como funções de `internal/domain` e um cache em `internal/application`, provados por testes unitários. Quem as chama é o handler do `flow_batch` de `flows`, por Recipient × Channel, logo antes de gravar a Attempt `sending`. Uma renderização que falha não cria Attempt.

### Dados do template

`domain.TemplateData(data, recipient)` monta o único formato que um template enxerga:

```json
{"data": {…},
 "recipient": {"external_id": "u1", "attributes": {…}, "addresses": {"email": "a@b.com"}}}
```

- **`.data`**: o `data` do Event, inteiro.
- **`.recipient.attributes`** e **`.recipient.addresses`** (por rótulo, como em `{{.recipient.addresses.email}}`): sempre presentes, mesmo que vazios.
- **`.recipient.external_id`**: presente quando o Recipient tem um.
- Nome, id e `occurred_at` do Event ficam de fora até alguém pedir.
- **Mapas, não structs**: `map[string]any`, para que `.data`/`.recipient` funcionem em minúsculas e o `missingkey=error` valha em todo nível.
- **Números como `json.Number`**: quem decodifica o `data` e os `attributes` usa `UseNumber`. Assim `12345678901234567` sai como foi escrito, e não como `1.2345678901234568e+16`, e um número vindo dos dados não alimenta um `range` sobre inteiro.

### `Render`

`CompiledContent.Render(data)` executa cada campo do conteúdo e devolve `map[string]string`:
- **Saída**: um writer com teto de **1 MiB** por campo. Estourar interrompe a execução com erro.
- **`line`**: CR e LF removidos depois de renderizar, contra injeção de cabeçalho, como a Direct message já faz ([`direct-message`](direct-message.md#checagem-do-conteúdo)).
- **Erro**: uma chave ausente (pelo `missingkey=error`), o teto estourado ou qualquer outro erro de execução devolvem `domain.ErrRender`. `flows` o grava como `failed` com `render_failed`, sem retry: é a classe de falha definitiva do [ADR 0004](../adr/0004-application-owned-retry.md).
- **Valor opcional**: `{{with index .data "x"}}…{{end}}`. O `index` de uma chave ausente devolve o valor zero, sem erro, e o `with` pula o bloco. Renderizar vazio por padrão foi rejeitado, porque no `map[string]any` uma chave ausente sairia como `<no value>`.
- O teto de 1 MiB é constante de `internal/domain`.

### `MissingPaths`

`domain.MissingPaths(required, data)` devolve os caminhos do `required` que faltam nos dados do template. Falta um caminho quando um segmento não existe, quando o valor é `null`, ou quando um segmento intermediário não é objeto. Uma string vazia conta como presente.

`flows` a chama em dois momentos:
- os caminhos `data.*` na expansão, por Flow: se falta algum, aquele Flow não emite nenhum lote e vira um Flow run `blocked`;
- os caminhos `recipient.*` no lote, por Delivery, antes de renderizar: se falta algum, só aquela Delivery fica `skipped` com `missing_data`.

### Cache de versões compiladas

- Um cache em memória por réplica do `work`, com a chave (`project`, `key`, `version`, nome do Channel, Provider) e o `CompiledContent` como valor. A versão é imutável, então o cache não expira nem invalida.
- O Provider entra na chave porque o envio compila contra o Provider **atual** do Channel: um Channel repontado depois da expansão recompila, e a checagem declarativa roda de novo contra o Provider novo.
- Uma checagem que falha também fica no cache, para não recompilar a cada Delivery. `flows` a grava como `failed` com `invalid_content` naquele Channel.
- `// ponytail: cache sem teto; versões acumulam enquanto o processo vive. LRU se a memória do work crescer com o número de versões enviadas.`
- O `serve` não usa o cache: ele compila uma vez por escrita.

## Channel em uso

Troca o "Nesta spec, apagar e repontar não têm condição" de [`channels`](channels.md#rotas):
- **`DELETE /channels/{name}`** é recusado com 409 `in-use` enquanto a versão **atual** de algum Template não apagado declarar o Channel. Versões antigas não contam.
- **Repontar** (`PATCH` que troca o `provider`) é recusado com 409 `in-use` se a versão atual de algum Template não apagado que declara o Channel não passa em `domain.CompileContent` contra o Provider novo.
- A extensão **`templates`** lista as `key` desses Templates, em ordem asc. Nada é gravado.
- O port `Templates` ganha a leitura das versões atuais, de Templates não apagados, que declaram um Channel.
- **Sem trava entre os dois recursos**: um `PUT` de Template e um `DELETE` ou repontar do Channel ao mesmo tempo podem deixar uma versão atual que o Channel não serve. O envio revalida contra o Channel e o Provider atuais de qualquer forma, e a Delivery termina `channel_not_configured` ou `invalid_content`. `// ponytail: sem trava entre Template e Channel; FOR UPDATE no Channel e FOR KEY SHARE na escrita do Template se a corrida aparecer.`

## Rotas

Todas sob `/v1`, com as regras gerais de [`foundation`](foundation.md#api-regras-gerais) e o middleware de [`tenancy`](tenancy.md#middleware-de-autenticação). Só as chaves `manage` e `admin` alcançam estas rotas. A `publish` não lê nem a lista.

| Rota | Resposta |
|---|---|
| `POST /templates` | 201 com a versão criada e `Location: /v1/templates/{key}`; 409 se a `key` já existe num Template não apagado do Project |
| `GET /templates` | página de Templates não apagados do Project, por `key` asc, com `{key, version, created_at}` da versão atual |
| `GET /templates/{key}` | a versão atual |
| `PUT /templates/{key}` | 200 com a versão nova, ou com a atual se nada mudou |
| `DELETE /templates/{key}` | 204 |
| `GET /templates/{key}/versions` | página das versões do Template não apagado, por `version` asc, com `{key, version, created_at}` |
| `GET /templates/{key}/versions/{n}` | a versão `n`, de qualquer encarnação |

- **Corpos**: `POST /templates` recebe `{key, content, required}`, e `PUT /templates/{key}` recebe `{content, required}`. O `required` pode ser omitido. A `key` não é campo do `PUT`, então mandá-la responde 400 como campo desconhecido.
- **`POST` depois de um soft delete**: cria um Template novo, com a versão seguinte à maior que a `key` já teve.
- **`PUT` numa `key` sem Template não apagado**: 404. Criar é sempre `POST`.
- **Listagens sem `content`**: um Template pode ter vários campos de até 64 KiB, e uma página de 500 com o conteúdo inteiro passaria de dezenas de MiB. O conteúdo vem só na leitura de uma versão.
- **404**: Template inexistente ou apagado no Project da chave, inclusive quando a `key` existe em outro Project; em `/versions/{n}`, a versão que nunca existiu sob a `key`. Um `{n}` que não é inteiro positivo responde 404, porque não pode existir.

### Status

| Caso | Status | `type` |
|---|---|---|
| forma; `key` ou nome de Channel fora da regra; `content` vazio, que não é objeto ou com fonte que não é string; caminho do `required` fora da regra ou repetido; campo desconhecido | 400 | `validation` |
| chave `publish` | 403 | `forbidden` |
| Template ou versão inexistente | 404 | `not-found` |
| `key` já existe num Template não apagado | 409 | `already-exists` |
| Channel apagado ou repontado com Template que o declara ([Channel em uso](#channel-em-uso)) | 409 | `in-use` |
| body acima de 1 MiB | 413 | `payload-too-large` |
| Channel inexistente ou com Provider fora do registro; campo não declarado ou obrigatório ausente; `too_large`, `syntax`, `forbidden`, `escape` | 422 | `invalid-configuration` |

## Postgres

**Migration `<n>_templates.sql`** (ticket 1), com `<n>` o próximo número livre na `main` quando o ticket for implementado (`007` se as duas de `recipients-groups` já tiverem entrado). Os dois épicos correm em paralelo, e o goose recusa por padrão aplicar uma migration de número menor que a última aplicada, então o número não é reservado de antemão:
- `templates`: `id` bigint identity PK, `project` (FK para `projects`), `key` text `COLLATE "C"` com `check` do formato, `current_version` int, `created_at` e `deleted_at` nulo. Índice único parcial (`project`, `key`) `WHERE deleted_at IS NULL`.
- `template_versions`: `project`, `key` (`COLLATE "C"`), `version` int, `template_id` (FK para `templates`), `required` text[] `not null default '{}'`, `content` jsonb e `created_at`. Chave primária (`project`, `key`, `version`), e um índice (`template_id`, `version`) para a listagem de versões.

- **O id interno** separa as encarnações de uma `key`. É ele que o Flow cita em `flows`, e um Template recriado com a mesma `key` tem outro id. Ele não aparece na API.
- **`COLLATE "C"`**: a ordem da listagem e do cursor é a dos bytes, a mesma em qualquer locale do banco. Num locale como `en_US`, o hífen seria ignorado na ordenação.
- **Sem índice em `content`**: a leitura do [Channel em uso](#channel-em-uso) filtra por `content ? $channel` nas versões atuais de um Project, que são poucas. `// ponytail: filtro sem índice em content; índice GIN se um Project tiver milhares de Templates.`

### Numeração sob concorrência

- **`POST`**, uma transação: `INSERT` em `templates` (o índice parcial recusa uma `key` viva com 409, inclusive quando dois `POST` concorrem), a versão `coalesce(max(version), 0) + 1` sobre (`project`, `key`) em `template_versions`, o `current_version` e a linha de auditoria.
- **`PUT`**, uma transação: `SELECT … FOR UPDATE` do Template não apagado (sem linha, 404), a comparação com a versão atual, o `INSERT` da versão `current_version + 1`, o `UPDATE` do `current_version` e a linha de auditoria. Dois `PUT` concorrentes ganham versões seguidas, sem buraco e sem repetição.
- **`DELETE`**, uma transação: `SELECT … FOR UPDATE`, `deleted_at = now()` e a linha de auditoria.

### Port

Em `internal/ports`, implementado em `internal/providers/postgres/`:
- **`Templates`**: criar, ler a versão atual, listar, criar versão e apagar (as escritas com a entrada de auditoria), listar versões, ler uma versão de qualquer encarnação, e a leitura do [Channel em uso](#channel-em-uso).

O fake em memória dos testes unitários faz as vezes da segunda implementação.

## Auditoria

Cada escrita de Template pela API grava a sua linha no `audit_log`, pelo mecanismo de [`tenancy`](tenancy.md#audit_log):

| `resource_type` | `resource_id` | `action` | `before` / `after` |
|---|---|---|---|
| `template` | `key` | `create` | `before` nulo; `after` `{key, version}` |
| `template` | `key` | `update` | `{key, version}` da versão anterior e da nova |
| `template` | `key` | `delete` | `before` `{key, version}` da versão atual; `after` nulo |

- **Só a referência da versão**: as versões nunca são apagadas, então `GET /templates/{key}/versions/{n}` mostra o conteúdo exato de qualquer linha. Copiar fontes de até 64 KiB por campo em cada linha duplicaria o que já está guardado para sempre.
- O 409 do Channel em uso não grava linha, porque nada foi escrito.

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: os paths das sete rotas, com `security` `bearer`, e o 409 `in-use` em `DELETE` e `PATCH /channels/{name}`.
- **`docs/api/problems.md`**:
  - ganha `in-use` (409): o recurso é citado por outro e a operação o deixaria sem serviço. Uma extensão nomeia quem cita (`templates` aqui, `flows` em `flows`), e nada foi gravado;
  - `invalid-configuration` passa a citar também o conteúdo de Template (Channel, campos do Provider, regras estruturais e escape).

## Log

Nada de novo. Fonte de template, `data`, `attributes`, Address e conteúdo renderizado nunca entram em log ([`telemetry`](telemetry.md)). Uma falha de renderização entra só como o `reason` da Delivery, em `flows`.

## `.env.example`

Nenhuma variável nova.

## Docs que mudam junto

- **`README.md`**:
  - ticket 1: o que é um Template, o conteúdo por Channel a partir de `GET /v1/providers`, as versões e a numeração que não reinicia, o soft delete, as regras estruturais e os comentários condicionais do Outlook;
  - ticket 2: os dados disponíveis (`.data`, `.recipient.*`), o `{{with index .data "x"}}…{{end}}` para valor opcional, o schema `required` e o que acontece no envio quando falta um caminho, que vale a partir de `flows`.
- **`docs/specs/channels.md`** (ticket 3): em [Rotas](channels.md#rotas), o "Nesta spec, apagar e repontar não têm condição" passa a apontar para [Channel em uso](#channel-em-uso), a tabela de Status ganha o 409 `in-use`, e as duas linhas de `templates` saem de "Fora desta spec".
- **`docs/specs/direct-message.md`** (ticket 1): a [Checagem do conteúdo](direct-message.md#checagem-do-conteúdo) passa a dizer que a função declarativa é a mesma que `domain.CompileContent` usa no cadastro do Template.
- **`docs/specs/recipients-groups.md`** (ticket 2): a linha de `.recipient.attributes`/`.recipient.addresses` em "Fora desta spec" aponta para os [Dados do template](#dados-do-template), e fica com `flows` só a leitura no lote.
- **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| Chamar a renderização no `flow_batch`, revalidar no envio contra o Provider atual e ligar o cache no `work` | `flows` |
| Os `reason` `invalid_content` (Template), `render_failed` e `missing_data` nas Deliveries de Flow, e o Flow run `blocked` pelo `required` | `flows` |
| A versão congelada na expansão, levada no `flow_batch`, e a versão do Template em `deliveries` e nos Flow runs | `flows` |
| Decodificar o `data` do lote e os `attributes` lidos no lote com `UseNumber` | `flows` |
| 409 (extensão `flows`) ao apagar um Template citado por um Flow, e 422 para um Flow com Template inexistente | `flows` |
| Template e Flow no `setup()` do k6 dos cenários de Event → Flow | `benchmark` |

Fora do v2: MJML, preview de Template, tipos ou JSON Schema no `required`, conferência cruzada entre a árvore e o `required`, funções próprias e templates reutilizáveis (`define`/`template`/`block`).

## Critérios de aceite

- Com uma chave `manage` e um Channel `fake`, `POST /v1/templates` com `subject` e `html` para esse Channel responde 201 com `version` 1 e `Location: /v1/templates/{key}`. Um `PUT` com outro `html` responde 200 com `version` 2, e `GET /v1/templates/{key}/versions` lista 1 e 2. Repetir o mesmo `PUT` responde 200 com `version` 2, sem nova linha de auditoria.
- Depois de `DELETE /v1/templates/{key}`, o `GET` da `key` responde 404 e `GET /v1/templates/{key}/versions/2` ainda devolve a versão 2. Um `POST` com a mesma `key` responde 201 com `version` 3, e `GET /v1/templates/{key}/versions` lista só a 3.
- `DELETE /v1/channels/{name}` com um Template cuja versão atual declara o Channel responde 409 `in-use`, com a `key` em `templates`. Depois do soft delete do Template, responde 204.
- Os testes unitários provam, com os fakes em memória:
  - 403 para chave `publish` em `/v1/templates`;
  - 400 em `key` fora da regra, em `content` vazio, em fonte que não é string, em `key` no `PUT`, e em caminho do `required` fora da regra (`order_id`, `data.`, `recipient.addresses.E-mail`) ou repetido;
  - 422 com o `field` e a `rule` de cada caso: Channel inexistente, Provider fora do registro, campo não declarado, `subject` ausente, fonte de 64 KiB + 1 byte, `{{define "x"}}`, `{{block "x" .}}`, `{{template "x"}}`, `{{call .data.f}}`, `{{range 10}}`, `{{$n := 5}}{{range $n}}`, três `range` aninhados, função desconhecida, e `<a href="{{.data.u}}` (escape);
  - `{{range .data.items}}{{range .tags}}…{{end}}{{end}}` e `{{with index .data "x"}}…{{end}}` aceitos;
  - 409 em `key` repetida no Project, a mesma `key` aceita em outro Project, e 404 ao ler um Template ou uma versão de outro Project;
  - 409 `in-use` ao repontar um Channel para um Provider de teste cujos campos a versão atual não atende, e 200 quando atende;
  - a renderização: `.data`, `.recipient.external_id`, `.recipient.attributes` e `.recipient.addresses`; `ErrRender` numa chave ausente e acima de 1 MiB de saída; CR/LF removidos de um campo `line`; `<b>` escapado e `javascript:` trocado por `#ZgotmplZ` num campo `html`; `12345678901234567` como `json.Number` sai igual; `range` sobre um número dos dados dá `ErrRender`;
  - os comentários: `<!--[if mso]><table><![endif]-->` e o par `<!--[if !mso]><!-->`…`<!--<![endif]-->` saem literais, o conteúdo entre o par é renderizado e escapado, e um `<!-- nota -->` comum some;
  - o `MissingPaths`: chave ausente, `null` e intermediário que não é objeto faltam, e string vazia não falta;
  - o cache: a mesma chave compila uma vez, e outro Provider para o mesmo Channel recompila e repete a checagem declarativa;
  - as linhas de auditoria de cada escrita, e nenhuma no `PUT` sem mudança.
- O teste de integração do adapter Postgres prova:
  - dois `PUT` concorrentes geram versões seguidas, sem buraco e sem repetição;
  - dois `POST` concorrentes com a mesma `key` dão um 201 e um 409;
  - a numeração continua depois do soft delete;
  - a escrita e a sua linha de `audit_log` entram juntas ou não entram;
  - a listagem por `key` segue a ordem dos bytes.
- `make ci` passa, inclusive o `sqlc generate` sem diff e o drift do OpenAPI com as rotas novas.
