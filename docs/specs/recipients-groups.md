# Spec: recipients-groups

Status: implementada

Oitava das 12 specs do v2, depois de [`benchmark`](benchmark.md). Ela entrega o cadastro de quem recebe:
- o recurso **Recipient**, com `addresses` e `attributes`, alterado por JSON Merge Patch;
- o recurso **Group**, com membros explícitos, cadastrados e removidos em lote;
- o cadastro ligado ao worker da Direct message: a busca do `external_id`, a precedência do Address inline e o upsert do `save`.

Quem usa: o sistema integrado. Com uma Project key `manage` ou `admin`, ele gere Recipients e Groups pela API. Com a `publish`, ele cadastra Recipients pelo `save` de uma Publication, sem acesso às rotas de cadastro. A UI futura gere os mesmos recursos pela mesma API.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Recipient**, **Address**, **Group**, **Channel**, **Direct message**, **Delivery**). Nenhum termo novo. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Modelo de domínio: receptor, grupo, template e Flow](https://github.com/felipemaejima/message-dispatcher/issues/10#issuecomment-8101426770);
- [Contrato da mensagem na fila v2: uma mensagem para n Channels](https://github.com/felipemaejima/message-dispatcher/issues/12#issuecomment-8103531761), com o [ADR 0001](../adr/0001-multi-project-tenancy.md) e o [ADR 0003](../adr/0003-project-configured-channels.md);
- [Execução de Flow e fan-out de grupos grandes](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248);
- [Modelo do histórico e auditoria](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380);
- [Channels e credenciais de Provider por Project](https://github.com/felipemaejima/message-dispatcher/issues/19#issuecomment-8124735519), para a regra dos rótulos de Address;
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e a [resolução de `benchmark`](https://github.com/felipemaejima/message-dispatcher/issues/34#issuecomment-8130413516).

## Fatias

O épico começa depois do ticket do gate de [`benchmark`](benchmark.md), que o bloqueia. São três tickets:

1. **Recipients**: a migration `005_recipients.sql`, o `domain.MergePatch`, as cinco rotas de Recipient, as linhas de auditoria e a parte do OpenAPI, do `problems.md` e do README que cabe a elas.
2. **Direct message com cadastro**, bloqueado pelo 1: o `save` e a busca no worker, e a nova tabela do primeiro toque.
3. **Groups e membros**, bloqueado pelo 1: a migration `006_groups.sql`, as sete rotas de Group e o `unknown-recipients`.

O 2 e o 3 são independentes entre si. Cada ticket atualiza as docs que muda (ver [Docs que mudam junto](#docs-que-mudam-junto)).

## Recipient

| Campo | Regra |
|---|---|
| `external_id` | obrigatório na criação, até 255 caracteres, sem caractere de controle, nem `.` ou `..` (segmentos que um cliente que normaliza o caminho, como o curl, resolve e tira do `Location`), pela mesma função de `internal/domain` que valida o envelope v2. É escolhido pelo sistema integrado, único no Project e imutável |
| `addresses` | objeto do rótulo para o valor. O rótulo segue a regra de `address_label` de [`channels`](channels.md#channel) (`^[a-z][a-z0-9_]{0,63}$`), pela mesma função, e o valor é uma string não vazia e sem caractere de controle, pela mesma função do valor de Address do envelope v2. Opcional na criação, com padrão `{}` |
| `attributes` | objeto JSON livre, sem campos fixos. Opcional na criação, com padrão `{}`. Responde 400, pela mesma função de `internal/domain` que valida `to[i].attributes` no envelope v2 (`domain.AttributesRule`): um NUL (`\u0000`) em qualquer chave ou string, que o jsonb do Postgres não guarda (`attributes`, regra `nul`), ou um número com mais de 100 dígitos escrito por extenso (`attributes`, regra `range`, ver [Teto dos números](#teto-dos-números)). Responde 400 também quando um array ou objeto, em qualquer profundidade, passa de 1.000 elementos ou chaves (regra `too_many_items`, com o caminho, como `attributes.tags`), conferido sobre o resultado: no `POST`, os `attributes` enviados; no `PATCH`, o resultado do merge (ver [Teto de elementos](templates.md#teto-de-elementos)). Os números ficam com todos os dígitos de uma escrita a outra, na forma que o jsonb grava (`1e2` vira `100`) |

- **Leitura**: `{external_id, addresses, attributes, created_at, updated_at}`. `addresses` e `attributes` são sempre objetos, nunca `null`.
- **Um Address por rótulo**, e cada Channel lê um rótulo. Um rótulo que nenhum Channel lê é guardado do mesmo jeito.
- **Sem teto de tamanho para `attributes`** além do limite de 1 MiB do body e da Publication. O [teto de elementos](templates.md#teto-de-elementos) limita arrays e objetos a 1.000, mas o tamanho total da linha fica sem teto próprio. `// ponytail: attributes sem teto de tamanho próprio; merges sucessivos podem crescer a linha, teto por Recipient se pesar.`
- **Exclusão física**: o `external_id` fica livre na hora, e o Recipient sai de todos os Groups. As Deliveries continuam no histórico, que guarda o `external_id` como texto.

### Teto dos números

Um número de `attributes` tem no máximo 100 dígitos escrito por extenso, sem expoente, contando os zeros que o expoente acrescenta: `1e99` (100 dígitos) passa, `1e100` e `1e-100` (101) não, nem uma mantissa de 101 dígitos. O sinal e o ponto não contam. O expoente vale com os dois sinais, e um expoente que nem cabe num inteiro também é recusado.

- **Por quê**: o jsonb guarda o número como `numeric`, compacto, mas o devolve por extenso em toda leitura. Sem teto, um `1e131071` de 9 bytes vira ~131 mil caracteres a cada `GET`, e uma linha pesada passa do 1 GB de texto do Postgres: a leitura, a listagem, o lock do `PATCH`, o `RETURNING` do `DELETE` e o lock do `save` falhariam para sempre, e cada mensagem do worker que tocasse a linha iria para a `.dead` como `postgres_error`, sem replay que a salvasse. A linha do `audit_log` herdaria o mesmo.
- **O pior caso com o teto**: `1e99`, 4 bytes, vira 100 caracteres, 25 vezes. É um teto por escrita: 1 MiB de body acrescenta no máximo ~25 MB de texto à leitura. Merges sucessivos com chaves novas ainda somam na mesma linha, agora a um custo 25 vezes maior por byte lido, não mais de dezenas de milhares; o teto de tamanho por Recipient é o atalho de [Sem teto de tamanho para `attributes`](#recipient).
- **Onde**: `domain.AttributesRule`, no `POST` e no `PATCH` (`attributes`, regra `range`) e na validação do envelope (`to[i].attributes`, regra `range`), comum à API e ao worker. No `PATCH`, confere o patch: o atual já passou pela regra.
- **Teto escolhido assim**: 100 dígitos cobrem qualquer contador, id numérico e `float64` comum (`1.5e-20` tem 22), e o expoente sozinho já não multiplica o tamanho.

### Merge Patch

O `PATCH` e o `save` aplicam a mesma função, `domain.MergePatch`, que é o algoritmo da [RFC 7396](https://www.rfc-editor.org/rfc/rfc7396) em poucas linhas de stdlib:
- uma chave do patch com `null` remove a chave do alvo;
- uma chave com objeto mescla recursivamente sobre o valor do alvo (sobre `{}`, se o alvo não for objeto);
- qualquer outro valor, inclusive um array, substitui o valor do alvo inteiro.

A função roda separada sobre `addresses` e sobre `attributes`. O documento do `PATCH` é `{addresses?, attributes?}`, e um campo ausente fica como está. `"addresses": null` esvazia todos os Addresses, e `"attributes": null` esvazia os `attributes`.

- **No `PATCH`**: cada valor de `addresses` é uma string não vazia ou `null`. Assim o resultado é sempre um mapa válido de rótulo para string.
- **No `save`**: os valores de `addresses` não aceitam `null`, pela validação do envelope de [`direct-message`](direct-message.md#publication-o-envelope-v2). Por isso, o `PATCH` é o único jeito de remover um Address, como decidido. Um `null` dentro de `attributes` remove a chave, como no `PATCH`.
- **Teto sobre o resultado**: quando o patch traz `attributes`, o resultado do merge passa pelo [teto de elementos](templates.md#teto-de-elementos): 900 chaves gravadas mais 200 novas somam 1.100, e o `PATCH` responde 400 `too_many_items` sem escrita. O merge roda sob o lock, então o 400 vem depois do 404 do Recipient inexistente. Um patch só de `addresses` não confere o teto.
- **Sem escrita quando nada muda**: se o resultado é igual ao atual, o `PATCH` responde 200 com o Recipient, sem escrita e sem linha de auditoria. A igualdade é a do jsonb (`1e2` igual a `100`), e a resposta traz o Recipient como gravado.

## Group

- **`key`**: slug imutável, `^[a-z0-9-]{1,64}$`, único no Project, pela mesma função do slug de Project e do nome de Channel. Não há renomear.
- **Leitura**: `{key, created_at}`, sem contagem de membros. Não há `PATCH`, porque a `key` é o único campo.
- **Membros explícitos**: um Recipient pode estar em vários Groups. Não há segmento por regra.
- **Exclusão física**: os membros saem junto, e a `key` fica livre na hora. Enquanto algum Flow citar o Group, o `DELETE` é recusado com 409 `in-use` e a extensão `flows` ([Template e Group em uso](flows.md#template-e-group-em-uso)). `// ponytail: cascata síncrona no DELETE; apagar os membros em lotes se um Group de 1M segurar o request.`

### Membros em lote

`POST` e `DELETE` em `/groups/{key}/members` recebem `{"external_ids": [...]}`:
- **Lista**: de 1 a 1.000 `external_id`, cada um na regra do Recipient, sem repetição. Fora disso, 400, com a mesma função que recusa o `external_id` repetido no `to`;
- **Tudo ou nada**: se algum `external_id` não tem Recipient cadastrado, a resposta é 422 `unknown-recipients`, com a extensão `missing` (os que faltam, em ordem asc). Nada é gravado e nenhum Recipient é criado. A regra vale para `POST` e `DELETE`;
- **Idempotente**: adicionar quem já é membro, ou remover um Recipient cadastrado que não é membro, não muda nada;
- **Resposta**: 204.

`GET /groups/{key}/members` devolve a página de `{external_id}`, por `external_id` asc.

## Rotas

Todas sob `/v1`, com as regras gerais de [`foundation`](foundation.md#api-regras-gerais) e o middleware de [`tenancy`](tenancy.md#middleware-de-autenticação). Só as chaves `manage` e `admin` alcançam estas rotas. A `publish` não lê nem a lista.

| Rota | Resposta |
|---|---|
| `POST /recipients` | 201 com o Recipient como gravado (`1e2` volta `100`, como no `GET`) e `Location: /v1/recipients/{external_id}`; 409 se o `external_id` já existe no Project |
| `GET /recipients` | página de Recipients do Project, por `external_id` asc, sem filtro |
| `GET /recipients/{external_id}` | o Recipient |
| `PATCH /recipients/{external_id}` | 200 com o Recipient |
| `DELETE /recipients/{external_id}` | 204 |
| `POST /groups` | 201 com o Group e `Location: /v1/groups/{key}`; 409 se a `key` já existe no Project |
| `GET /groups` | página de Groups do Project, por `key` asc |
| `GET /groups/{key}` | o Group |
| `DELETE /groups/{key}` | 204; 409 `in-use` enquanto algum Flow o citar ([`flows`](flows.md#template-e-group-em-uso)) |
| `POST /groups/{key}/members` | 204 |
| `DELETE /groups/{key}/members` | 204 |
| `GET /groups/{key}/members` | página de membros |

- **Corpos**: `POST /recipients` recebe `{external_id, addresses, attributes}`; `POST /groups` recebe `{key}`; `PATCH /recipients/{external_id}` recebe `{addresses, attributes}`. O `external_id` não é campo do `PATCH`, então mandá-lo responde 400 como campo desconhecido.
- **Content-Type do `PATCH`**: o corpo é lido como JSON qualquer que seja o header. A doc e o OpenAPI declaram `application/merge-patch+json` e `application/json`.
- **`external_id` no caminho**: vai URL-escaped, e o `Location` o escapa com `url.PathEscape` (`a/b` vira `a%2Fb`; `+` fica `+`). O roteador o devolve ao handler desescapado uma vez, pelas regras de segmento de caminho (`url.PathUnescape`, ver [`foundation`](foundation.md#api-regras-gerais)): `+` é `+`, nunca espaço, então `tenant%2Fuser+1` e `tenant%2Fuser%2B1` nomeiam o mesmo `tenant/user+1`. Todo `external_id` válido volta pelo seu `Location`. No caminho, um valor fora da regra responde 404, porque não pode existir.
- **404**: Recipient ou Group inexistente no Project da chave, inclusive quando existe em outro Project. Nas rotas de membros, o Group é conferido antes de tudo: Group inexistente (ou `key` fora da regra no caminho) responde 404 antes de qualquer 400 do corpo (malformado, campo desconhecido, lista fora da regra) ou 422, e o `GET` de membros de um Group inexistente responde 404 antes de qualquer 400 de `limit` ou `cursor`, não uma página vazia.

### Status

| Caso | Status | `type` |
|---|---|---|
| forma; `external_id`, rótulo ou `key` fora da regra; valor de Address vazio, com caractere de controle ou que não é string; NUL ou número acima de 100 dígitos por extenso em `attributes`; array ou objeto acima de 1.000 elementos ou chaves em `attributes` (`too_many_items`, no `PATCH` sobre o resultado do merge); `external_ids` vazio, acima de 1.000 ou repetido; campo desconhecido | 400 | `validation` |
| chave `publish` | 403 | `forbidden` |
| Recipient ou Group inexistente | 404 | `not-found` |
| `external_id` ou `key` já existe no Project | 409 | `already-exists` |
| Group citado por Flow, no `DELETE` ([`flows`](flows.md#template-e-group-em-uso)) | 409 | `in-use` |
| membro sem Recipient cadastrado | 422 | `unknown-recipients` |

## Worker: a Direct message com o cadastro

Este trecho troca o [interino de `direct-message`](direct-message.md#interino-até-recipients-groups). A [ordem do handler](direct-message.md#ordem), já alterada por [`delivery-guarantees`](delivery-guarantees.md#reserva-antes-da-primeira-transação), ganha dois passos e uma tabela nova no primeiro toque:

- **4. Estado atual**, como antes.
- **4a. `save`** (novo): se a Publication ainda não tem nenhuma Delivery gravada, os Recipients do `to` com `save` vão para o cadastro num upsert só, pelo `Save` do port (ver [Postgres](#postgres)). Se já há Delivery gravada, o passo é pulado. Um resultado de merge que passa do [teto de elementos](templates.md#teto-de-elementos) desfaz a transação do `Save` inteira e recusa a Publication: `dead_letter(invalid)` com a linha em `rejected_publications` e o `field` `to[i].attributes` (mais o caminho, como `to[2].attributes.tags`) do primeiro Recipient que estoura, por `external_id`, sem Delivery nem Recipient gravados.
- **5. Channels**, como antes.
- **5a. Recipients** (novo): o handler lê do cadastro, numa query só, os Addresses dos `external_id` do `to` que não têm Address inline no rótulo de algum Channel resolvido no passo 5. Se todos têm, não há query, e o caminho do gate do [`benchmark`](benchmark.md), com Address inline, não paga nada a mais.
- **6. Primeiro toque**: as linhas de Channel (`channel_not_configured`, `invalid_content`) continuam antes. A linha interina de `recipient_not_found` e a de `missing_address` dão lugar a esta tabela, por Recipient × Channel, onde L é o `address_label` do Channel:

| Recipient | Address usado | Delivery |
|---|---|---|
| tem Address inline em L | o inline | segue |
| sem inline em L, cadastrado, com Address em L | o cadastrado | segue |
| sem inline em L, cadastrado, sem Address em L | — | `skipped`, `missing_address` |
| `external_id` não cadastrado e nenhum Address inline | — | `skipped`, `recipient_not_found` |
| sem inline em L, com Address inline em outro rótulo, sem cadastro (ou sem `external_id`) | — | `skipped`, `missing_address` |

- **Provider que não exige Address**: as duas linhas de `missing_address` valem só quando o Provider do Channel exige o Address. Com `AddressOptional` declarado ([`channels`](channels.md#fields-o-que-o-provider-declara)), elas viram "segue", sem Address e com a coluna `address` nula ([`discord`](discord.md#address-opcional)). A linha de `recipient_not_found` não muda.
- **O `save` sobrescreve**: uma chave `publish` troca, pelo `save`, o Address de um Recipient já cadastrado, sem linha de auditoria. O risco e a regra operacional estão no [ADR 0007](../adr/0007-save-overwrites-registry.md).
- **Por que o `save` só na primeira volta**: o [Execução de Flow](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248) roda o `save` do Event uma vez, na expansão. O análogo na Direct message é a primeira volta, antes de qualquer Delivery gravada. Uma volta de delayed retry chega minutos ou horas depois, e repetir o merge desfaria um `PATCH` feito no meio. A repetição sobra numa reentrega antes da primeira transação (crash, pane de Postgres, ou todas as Deliveries adiadas pelo bucket), a mesma janela do Event, e o merge é idempotente.
- **O `save` vem antes da busca**: um Recipient com `save` que não tinha cadastro já está cadastrado no passo 5a. Sem Address em L, ele fica com `missing_address`, não com `recipient_not_found`.
- **Precedência por rótulo**: o inline vence o cadastrado só no rótulo que traz. Os outros rótulos vêm do cadastro. A Delivery grava em `address` o valor que usou.
- **`address` só para quem lê o cadastro**: como a Delivery pode gravar o Address do cadastro, e a `publish` não lê o cadastro, o histórico por id (`GET /v1/publications/{id}/deliveries`, `GET /v1/deliveries/{id}`) responde `address: null` a uma chave que não cobre `manage` (a `publish`). A `manage` e a `admin` veem o valor. O `null` vale também para o Address inline que a própria `publish` mandou: o histórico não sabe de onde veio o valor, e a regra fica uma só.
- **Aceito: o `reason` revela o cadastro**: para a `publish`, `recipient_not_found` contra `missing_address` ainda diz se um `external_id` está cadastrado no Project. Decidido aceitar: é um bit por `external_id`, que a `publish` só obtém publicando de verdade, e escondê-lo tiraria do sistema integrado o motivo do `skipped`.
- **Aceito: o `error` da Attempt pode repetir o Address**: o `attempts[].error` é o texto do próprio Provider (no Resend, o `message` da resposta) e continua visível à `publish`, ao lado do `provider_code`. Se o Provider repetir o destinatário na mensagem, o Address do cadastro chega à `publish` por esse campo. Decidido aceitar ([#147](https://github.com/felipemaejima/message-dispatcher/issues/147)): o texto é o que o sistema integrado tem para diagnosticar a falha que ele mesmo publicou, só aparece numa Delivery que falhou no Provider, e esconder exigiria saber o que cada Provider ecoa.
- **Sem `external_id`**: um Recipient só com Addresses nunca consulta nem toca o cadastro.
- **`attributes`**: na Direct message, só entram no cadastro pelo `save`, porque ela não usa Template. Os números chegam ao cadastro com todos os dígitos que vieram na Publication: o worker lê o envelope sem passar os números por `float64`.
- **NUL e número longo em `attributes`**: a validação do envelope, de `internal/domain`, comum à API e ao worker, recusa em `to[i].attributes`, com ou sem `save`, um NUL (`\u0000`) em qualquer chave ou string, com `{"field": "to[i].attributes", "rule": "nul"}`, e um número acima do [teto](#teto-dos-números), com `"rule": "range"`. Na API é o 400 `validation`; no worker, a rejeição dos passos 1 a 3. Vale sem `save` também, para a regra ser uma só: os `attributes` de um Recipient são o que o cadastro guarda.
- **O que o jsonb ainda recusasse**, no `save`: com o teto, nenhum número do envelope passa do `numeric`, mas o adapter continua traduzindo a recusa do Postgres como rede de segurança. A recusa não muda numa reentrega, então o desfecho não é `retry(postgres)`, que repetiria a Publication para sempre: é a rejeição dos passos 1 a 3, `dead_letter(invalid)` com a linha em `rejected_publications`, sem Delivery nem Recipient gravados. O erro é `{"field": "to.attributes", "rule": "range"}` (ou `"nul"`), sem a posição no `to`, porque o Postgres recusa o lote sem dizer qual Recipient. Decidido assim para não entregar sem cadastrar o que o sistema pediu, sem que ele saiba.
- **Pane de Postgres** no 4a ou no 5a: `retry(postgres)`, e qualquer outra falha dele, `dead_letter(postgres_error)`, como em [`delivery-guarantees`](delivery-guarantees.md#pausa-por-pane-de-postgres).
- **Fora do `audit_log`**: o `save` da Direct message, como o do Event, é escrita do worker. A fila não autentica, então não há uma chave como ator.
- **Uma regra só**: a escolha do Address (inline em L, senão o cadastrado em L) é uma função de `internal/domain`, que o `flow_batch` de `flows` reaproveita.

## Postgres

- **Migration `005_recipients.sql`** (ticket 1): tabela `recipients` com `project` (FK para `projects`), `external_id` text `COLLATE "C"`, `addresses` jsonb, `attributes` jsonb (os dois `not null default '{}'`), `created_at` e `updated_at`. A chave primária é (`project`, `external_id`), com `check` do tamanho de 1 a 255 e sem caractere de controle.
- **Migration `006_groups.sql`** (ticket 3):
  - `groups` com `project` (FK para `projects`), `key` e `created_at`, com chave primária (`project`, `key`) e `check` do formato da `key`;
  - `group_members` com `project`, `group_key` e `external_id` (`COLLATE "C"`), e chave primária (`project`, `group_key`, `external_id`);
  - FK (`project`, `group_key`) para `groups` e FK (`project`, `external_id`) para `recipients`, as duas `ON DELETE CASCADE`, mais um índice (`project`, `external_id`) para a cascata do Recipient.
- **`COLLATE "C"`**: a ordem da listagem e do cursor é a dos bytes, a mesma em qualquer locale do banco. A chave primária de `group_members` já serve à leitura de membros por keyset de `flows`.
- **Chaves naturais, sem id interno**: o `flow_batch` leva o `external_id` dos membros ([Execução de Flow](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248)), então a leitura da audiência não precisa de join.

### Merge sob lock

O merge roda no adapter, sob o lock da linha, para que um `PATCH` e um `save` concorrentes não percam a escrita um do outro. O adapter chama o `domain.MergePatch`, e o fake em memória usa a mesma função.

- **`Patch`**, uma transação: `SELECT … FOR UPDATE` do Recipient, merge, `UPDATE` e a linha de auditoria. Se nada mudou, desfaz a transação, sem escrita.
- **`Save`**, uma transação para todos os Recipients com `save` da Publication:
  1. `INSERT … SELECT FROM unnest(…) ON CONFLICT DO NOTHING` cria vazios os que faltam;
  2. `SELECT … FOR UPDATE` de todos. Um Recipient apagado entre o 1 e o 2 não volta no `SELECT`: o adapter desfaz a transação e devolve um erro marcado como transitório, que o worker trata como pane de Postgres (`retry(postgres)`, ver [Transitório](delivery-guarantees.md#transitório)). A reentrega refaz o `save`, porque nenhuma Delivery foi gravada, e cria de novo o apagado. Assim o `save` nunca some calado para um Recipient;
  3. merge;
  4. `UPDATE … FROM unnest(…)`.

  A entrada vai ordenada por `external_id`, então dois `save` concorrentes travam as linhas na mesma ordem, sem deadlock.
- **Desvio** do mecanismo de [`tenancy`](tenancy.md#audit_log): ali, a `application` monta a entrada de auditoria inteira. No `PATCH` de Recipient, ela monta o ator, a ação e o recurso, e o adapter preenche o `before`/`after` com a linha travada e o resultado. O merge só é correto sob o lock, e o lock não atravessa o port. No `DELETE` de Recipient, do mesmo jeito, o adapter preenche o `before` com a linha que o `DELETE … RETURNING` apagou, e não com uma leitura anterior que um `PATCH` ou `save` concorrente deixaria velha. O `DELETE` de Group faz o mesmo: o `before` é o Group que o `DELETE … RETURNING` apagou, e não um homônimo apagado e recriado no meio. Nem o Recipient nem o Group têm segredo, então não há nada a redigir.
- **Criação**: o `INSERT … RETURNING` devolve o Recipient como gravado, e o 201 o responde nessa forma, a mesma do `GET`.

### Membros

Uma transação por chamada:
1. `SELECT … FOR KEY SHARE` do Group (inexistente responde 404) e dos Recipients da lista. Assim, nem o Group nem os Recipients podem ser apagados no meio;
2. os que faltam são a lista menos os encontrados. Se faltar algum, a transação é desfeita e a resposta é 422;
3. `INSERT … ON CONFLICT DO NOTHING RETURNING` ou `DELETE … RETURNING`. A linha de auditoria leva só os `external_id` que mudaram, e nenhuma linha é gravada se nada mudou.

A lista vai ordenada por `external_id`, então duas chamadas concorrentes travam as linhas na mesma ordem, e `missing` e os `external_id` da auditoria saem em ordem de bytes. Como no [desvio do `PATCH`](#merge-sob-lock), a `application` monta o ator, a ação e o recurso, e o adapter preenche o `after` (`add_members`) ou o `before` (`remove_members`): só sob os locks se sabe quem mudou.

### Ports

Em `internal/ports`, implementados em `internal/providers/postgres/`:
- **`Recipients`**: criar, ler, listar, `Patch` e apagar (as escritas com a entrada de auditoria), `Save` e a leitura dos Addresses e dos `attributes` de vários `external_id` de um Project, numa query (o passo 5a, e o passo 5 do [`flow_batch`](flows.md#worker-o-flow_batch) de `flows`, que usa os `attributes` nos dados do template);
- **`Groups`**: criar, ler, listar e apagar, adicionar e remover membros (com a entrada de auditoria), listar membros e a página da audiência dos Groups de um Flow, num snapshot só (a query de [Audiência](flows.md#audiência) de `flows`).

Os fakes em memória dos testes unitários fazem as vezes da segunda implementação.

## Auditoria

Cada escrita de Recipient e de Group pela API grava a sua linha no `audit_log`, pelo mecanismo de [`tenancy`](tenancy.md#audit_log):

| `resource_type` | `resource_id` | `action` | `before` / `after` |
|---|---|---|---|
| `recipient` | `external_id` | `create`, `update`, `delete` | a forma de leitura do Recipient |
| `group` | `key` | `create`, `delete` | `{key, created_at}` |
| `group` | `key` | `add_members` | `before` nulo; `after` `{"external_ids": [...]}`, só os que entraram |
| `group` | `key` | `remove_members` | `before` `{"external_ids": [...]}`, só os que saíram; `after` nulo |

- Um lote de 1.000 membros grava uma linha só.
- Apagar um Recipient grava só a linha dele. A saída dos Groups, em cascata, não gera linha. Apagar um Group também não lista os membros.
- `addresses` e `attributes` entram no `before`/`after`: não são segredo, e a auditoria tem o mesmo controle de acesso do histórico (`manage`).
- O `save`, do Event ou da Direct message, fica fora.

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: os paths das doze rotas, com `security` `bearer`. O `PATCH` de Recipient declara `application/merge-patch+json` e `application/json`. O Recipient do cadastro é o schema `RegisteredRecipient`, porque `Recipient` já é o item do `to` do envelope.
- **`docs/api/problems.md`** ganha `unknown-recipients` (422): algum `external_id` da lista de membros não tem Recipient cadastrado. A extensão `missing` lista quais, e nada foi gravado.

## Log

Nada de novo. `external_id`, valor de Address e `attributes` nunca entram em log ([`telemetry`](telemetry.md)), e o rótulo `route` das métricas e do log de request é o template (`/v1/recipients/:external_id`), nunca o caminho cru.

## `.env.example`

Nenhuma variável nova.

## Docs que mudam junto

- **`README.md`** (tickets 1 e 3): o que são Recipient e Group e como cadastrá-los. Entram também:
  - o Merge Patch, com `null` para remover um Address;
  - o `save` de uma Publication como o caminho em lote para cadastrar Recipients, até 1.000 por Publication, sem linha de auditoria;
  - os membros em lote e o 422 com `missing`;
  - o que a exclusão de um Recipient faz com os Groups e com o histórico.
- **`docs/specs/direct-message.md`** (ticket 2):
  - a seção "Interino até `recipients-groups`" vira uma linha que aponta para cá;
  - a [Ordem](direct-message.md#ordem) ganha os passos 4a e 5a, e a linha interina do primeiro toque dá lugar à tabela daqui;
  - a linha de `recipients-groups` em "Fora desta spec" sai.
- **`docs/specs/tenancy.md`** (tickets 1 e 2): em [`audit_log`](tenancy.md#audit_log), "Fora da auditoria" passa a citar o `save` da Direct message, e "Transação no adapter" cita o desvio do `PATCH` de Recipient.
- **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| Como o S4 cadastra os 100k Recipients antes dos membros do Group | `benchmark` |

Fora do v2: opt-out e preferências do Recipient, segmento por regra, contagem de membros, filtro ou busca na listagem de Recipients, rota de criação de Recipients em lote (o caminho em lote é o `save`), vários device tokens por rótulo (push) e um teto de tamanho próprio para `attributes`.

## Critérios de aceite

- Com uma chave `manage`, `POST /v1/recipients` com `external_id` `a/b` responde 201 com `Location: /v1/recipients/a%2Fb`, e o `GET` desse `Location` devolve o Recipient. O mesmo vale para `a/b+c`, `a+b`, `100%` e um `a%2Fb` literal: o `GET`, o `PATCH` e o `DELETE` do `Location` alcançam esse Recipient e nenhum vizinho (`a/b c`, `a/b`), e `a%2Bb` no caminho nomeia `a+b`.
- `PATCH` com `{"addresses": {"phone": null}, "attributes": {"plan": "pro"}}` remove o `phone`, mantém o `email`, acrescenta o `plan` e grava uma linha `update` com o `before` e o `after`. Repetir o mesmo `PATCH` responde 200 sem nova linha.
- Com um Group e 999 Recipients cadastrados, `POST /v1/groups/{key}/members` com esses 999 e mais 1 não cadastrado responde 422 com `missing` contendo só o último, e o Group continua vazio. Sem o não cadastrado, responde 204, e `GET /v1/groups/{key}/members` pagina os 999.
- `DELETE /v1/recipients/{external_id}` tira o Recipient do Group, e as Deliveries dele continuam em `GET /v1/deliveries?recipient=…`.
- No `make up`, com um Channel `fake` de `address_label` `email`, uma Direct message com `to` `[{"external_id": "u1"}]`:
  - entrega para o `email` cadastrado de `u1`;
  - com `"addresses": {"email": "outro@x.com"}` inline, entrega para o inline;
  - sem `u1` cadastrado, termina `skipped`/`recipient_not_found`.
- Uma Direct message com `save` cadastra o Recipient, legível por `GET /v1/recipients/{external_id}`, sem linha no `audit_log`.
- Os testes unitários provam, com os fakes em memória:
  - o `MergePatch`: `null` remove, objeto aninhado mescla, array substitui, chave ausente fica;
  - 403 para chave `publish` em `/v1/recipients` e `/v1/groups`;
  - 400 em `external_id` acima de 255, com caractere de controle, `.` ou `..`, em rótulo fora da regra, em valor de Address vazio ou numérico, em `external_id` no `PATCH`, em `key` fora da regra, e em lista de membros vazia, acima de 1.000 ou repetida;
  - 409 em `external_id` e em `key` repetidos no Project, e os mesmos valores aceitos em outro Project;
  - 404 ao ler um Recipient ou um Group de outro Project, e ao mexer nos membros de um Group inexistente, inclusive com corpo malformado, campo desconhecido, `cursor` ou `limit` inválidos;
  - 400 numa Direct message com NUL ou número acima do teto em `to[i].attributes`, com o campo posicionado, e no `POST` e no `PATCH` de Recipient com eles em `attributes`;
  - `address: null` para a chave `publish` no histórico por id, e o valor para a `manage`;
  - 422 com `missing` também no `DELETE` de membros, e nada removido;
  - cada linha da tabela do primeiro toque, inclusive o Recipient com `save` sem Address em L (`missing_address`) e a precedência do inline só no seu rótulo;
  - o passo 5a sem query quando todo `external_id` tem Address inline em todos os rótulos;
  - o `save` pulado numa volta com Delivery já gravada: um `PATCH` feito entre as voltas continua valendo;
  - as linhas de auditoria de cada escrita, inclusive uma linha só por lote de membros e nenhuma quando nada mudou.
- O teste de integração do adapter Postgres prova:
  - dois `Save` concorrentes sobre o mesmo Recipient, com rótulos diferentes, e um `Patch` concorrente a um `Save`: nenhuma escrita se perde e não há deadlock;
  - que apagar o Recipient ou o Group leva os membros junto;
  - que um Recipient apagado no meio do `POST` de membros não deixa membro órfão;
  - que um Recipient apagado no meio do `Save` faz o `Save` falhar com erro comum, para o retry, sem gravar nada;
  - que o `before` do `DELETE` de Recipient e do de Group é a linha apagada, e o 201 do `POST` traz o Recipient como gravado;
  - que a escrita e a sua linha de `audit_log` entram juntas ou não entram;
  - que a listagem por `external_id` segue a ordem dos bytes.
- `make ci` passa, inclusive o `sqlc generate` sem diff e o drift do OpenAPI com as rotas novas.
