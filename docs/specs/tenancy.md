# Spec: tenancy

Status: implementada (PR #95)

Segunda das 12 specs do v2, depois de [`foundation`](foundation.md). Ela entrega quem pode falar com a API e o que fica registrado das escritas:
- os **Projects** e o isolamento por coluna `project`;
- a **Instance key**, criada pelo subcomando `instance-key`;
- as **Project keys**, com os escopos `publish`, `manage` e `admin`;
- o middleware de autenticação e a regra de escopo por rota;
- o `audit_log` e a sua consulta;
- a primeira migration, o `pgxpool` e o sqlc, que `foundation` deixou para cá.

Quem usa: quem opera a instância (cria a primeira Instance key, os Projects e as chaves) e o sistema integrado, que recebe uma Project key e, com o escopo `manage`, consulta a auditoria do seu Project.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Project**, **Project key**, **Instance key**). Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Autenticação e tenancy da API](https://github.com/felipemaejima/message-dispatcher/issues/2), com o [ADR 0001](../adr/0001-multi-project-tenancy.md) e o [ADR 0002](../adr/0002-api-managed-configuration.md);
- [Topologia: API e worker juntos ou separados, e framework](https://github.com/felipemaejima/message-dispatcher/issues/11);
- [Modelo do histórico e auditoria](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380);
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [Contrato de telemetria: logs, métricas, tracing e health de API e worker](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e a [resolução da fundação](https://github.com/felipemaejima/message-dispatcher/issues/28#issuecomment-8128336780).

## Project

- **Identidade**: um slug imutável que casa com `^[a-z0-9-]{1,64}$`, validado em `internal/domain`. É ele que vai no payload da fila, nas chaves de deduplicação e na coluna `project` de toda tabela de dados ([ADR 0001](../adr/0001-multi-project-tenancy.md)). Não existe id interno: o slug é a chave primária.
- **Ciclo de vida no v2**: só criar e listar. Não há renomear, desativar nem apagar. Para cortar um sistema integrado, quem opera revoga as chaves dele.
- **Nada é compartilhado**: toda tabela de dado de Project que as specs seguintes criarem tem a coluna `project` (o slug), e toda query filtra por ela. Num request com Project key, o Project vem sempre da chave, nunca de header ou body.
- **Forma**: `{slug, created_at}`.

## Chaves

As duas são chaves de máquina, em `Authorization: Bearer <chave>`. Não há JWT, OAuth nem login humano no v2: isso chega com a UI.

- **Formato**: `mdi_` (Instance key) ou `mdk_` (Project key) seguido de 32 bytes de `crypto/rand` em base64url sem padding (43 caracteres).
- **Mostrada uma vez**: a chave em claro só aparece na saída do `instance-key create` ou na resposta de criação da Project key. O banco guarda o SHA-256 da chave inteira e um `prefix` visível, os 12 primeiros caracteres (`mdk_` + 8), para quem opera reconhecer a chave numa listagem.
- **Id**: UUID. É o que aparece na URL de revogação, no ator da auditoria e nos logs. O da Instance key é gerado pelo Postgres (`gen_random_uuid()`); o da Project key, como o seu `created_at` (truncado em microssegundos), é carimbado pela `application` antes da escrita, porque o `after` da linha de auditoria já os leva, e o adapter grava esses valores.
- **Sem expiração**: uma chave vale até ser revogada. A rotação é criar a nova e revogar a velha, e um Project pode ter n chaves ativas.
- **Revogação**: grava `revoked_at`. A chave revogada continua listada e deixa de autenticar no request seguinte, porque cada request consulta o banco (ver [Middleware](#middleware-de-autenticação)). Revogar de novo uma chave já revogada responde como sucesso e não muda o `revoked_at` original.

### Instance key

- Cria e lista Projects, emite e revoga Project keys. **Nunca** acessa dado de um Project: toda rota de Project responde 403 para ela.
- Nasce pelo subcomando de CLI, que é o bootstrap e o acesso de emergência. Mora no banco, para que a gestão pela API chegue com a UI sem migração ([ADR 0002](../adr/0002-api-managed-configuration.md)).

### Project key

- Presa a um Project, com **exatamente um** escopo, fixo na criação:

| Escopo | Pode |
|---|---|
| `publish` | publicar Events e Direct messages e consultar o que publicou (inclui o upsert de Recipient embutido no Event) |
| `manage` | gerir o cadastro e consultar o histórico e a auditoria |
| `admin` | `publish` + `manage` |

- O `admin` **não** emite chaves no v2. Só a Instance key emite.
- Esta spec entrega a regra; as rotas de cada escopo chegam com as specs donas. Aqui, a única rota de Project é `GET /v1/audit-log` (`manage`/`admin`).

## Subcomando `instance-key`

Entra no `switch` do `cmd/main.go` e chama a mesma `application` que o HTTP. Precisa só de `DATABASE_URL`.

| Uso | Saída |
|---|---|
| `instance-key create` | a chave em claro, sozinha numa linha do stdout, para caber num script; o aviso de que ela não volta a aparecer vai para o stderr |
| `instance-key list` | uma linha por chave, ativas e revogadas, das mais antigas para as mais novas: `id`, `prefix`, `created_at` e `revoked_at` (vazio se ativa), separados por tab, com as datas em RFC 3339 UTC |
| `instance-key revoke <id>` | nada; sai com 0. Id inexistente sai com 1 e uma mensagem no stderr |

- Uso inválido imprime o uso e sai com 2, como os demais subcomandos.
- Revogar a última Instance key é permitido: a CLI cria outra.
- **Não entra no `audit_log`**: a auditoria cobre as escritas da API de gestão, e a CLI não tem uma chave como ator. O `instance-key list` já mostra `created_at` e `revoked_at`. A CLI não loga a chave em nenhum nível, e o stdout do `create` leva só ela.
- Um id que não é UUID conta como inexistente (sai com 1). As chamadas da CLI só alcançam Instance keys: uma Project key não aparece no `list` nem é revogável por ela.
- **Como rodar**: em prod, `docker compose run --rm migrate instance-key create` (o serviço `migrate` já tem a imagem, o `DATABASE_URL` e a dependência do Postgres). Em dev, `make instance-key ARGS=create`, que roda o mesmo comando com os dois Compose.

## Rotas

Todas sob `/v1`, com as regras gerais de [`foundation`](foundation.md#api-regras-gerais).

| Rota | Chave | Resposta |
|---|---|---|
| `POST /projects` | Instance key | 201 com o Project; 409 se o slug já existe |
| `GET /projects` | Instance key | página de Projects, por `slug` asc, byte a byte (`a-b` antes de `a0`), a ordem do cursor qualquer que seja a collation do banco: a coluna é `COLLATE "C"`, e a listagem anda pelo índice da PK. Um cursor cuja chave não é um slug válido responde 400 `validation` ("cursor does not decode") |
| `POST /projects/{project}/keys` | Instance key | 201 com `{id, prefix, scope, key, created_at}`; o `key` só aparece aqui |
| `GET /projects/{project}/keys` | Instance key | página de `{id, prefix, scope, created_at, revoked_at}`, por (`created_at`, `id`) asc, revogadas incluídas |
| `DELETE /projects/{project}/keys/{key_id}` | Instance key | 204, inclusive para chave já revogada |
| `GET /audit-log` | Project key `manage`/`admin` | página da auditoria do Project da chave (ver [`audit_log`](#audit_log)) |

- **Corpos**: `POST /projects` recebe `{"slug": "…"}`; `POST /projects/{project}/keys` recebe `{"scope": "publish" | "manage" | "admin"}`. Slug ou escopo fora da regra responde 400; o slug (inclusive ausente ou vazio) vem em `errors` como `{"field": "slug", "rule": "pattern"}`, e o escopo (inclusive ausente ou vazio) como `{"field": "scope", "rule": "oneof"}`.
- **`created_at` do Project**: a `application` o carimba (relógio da API, truncado em microssegundos, a precisão do `timestamptz`) antes da escrita, porque o `after` da linha de auditoria já o leva; o adapter grava esse valor, e a resposta do 201 é o mesmo Project. O mesmo instante é o `occurred_at` da linha de auditoria.
- **Sem `Location`** nas duas criações. **Desvio**: o [Contrato da API HTTP](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421) diz que a criação "responde 201 com o recurso e `Location`", mas nem Project nem Project key têm rota de item no v2, então o header apontaria para uma rota inexistente.
- **404**: Project inexistente nas rotas de chave, e `key_id` inexistente, malformado (não é UUID), de outro Project ou de uma Instance key no `DELETE`.

## Middleware de autenticação

Fica em `internal/providers/http/` e é aplicado por grupo de rota, não globalmente: `GET /v1/openapi.yaml` continua sem auth, e a [rota de webhook](delivery-reports.md#rota-de-webhook) também fica fora do Bearer: ela é registrada fora dos grupos do middleware, e a única autenticação dela é a assinatura do Provider.

1. Lê `Authorization: Bearer <chave>` (o esquema sem distinção de maiúsculas, como manda a RFC 9110). Header ausente, outro esquema ou chave vazia: **401**.
2. Calcula o SHA-256 e busca a chave pelo hash (índice único). Não encontrada ou revogada: **401**. O corpo é o mesmo nos três casos, para não dizer se a chave existiu.
3. Põe no contexto do request o principal: tipo (Instance ou Project key), `id` da chave e, na Project key, o `project` e o escopo.
4. O grupo confere o tipo e o escopo: Instance key em rota de Project, Project key em `/projects` ou escopo insuficiente: **403**.

- Todo 401 leva `WWW-Authenticate: Bearer`.
- A checagem de escopo é uma função de `internal/domain` (o escopo da chave cobre o escopo exigido pela rota, com `admin` cobrindo `publish` e `manage`), para valer igual onde mais for chamada.
- **Uma query por request**, pelo índice único do hash, sem cache. Assim a revogação vale na hora. `// ponytail: one lookup per request; a short-TTL cache if the benchmark blames authentication.` O [S2](benchmark.md#s2-o-gate) mede a busca: no gate a 1.000/s, ela custa 0,011 ms por request, com o p99 da API em 25 ms, e não acusa ([registro do gate](../benchmarks/2026-12-29-s2.md)).
- **Log**: a chave e o header `Authorization` nunca entram em log, em nenhum nível. O `id` da chave e o `project` entram no contexto de log do request. Os demais campos e níveis são de [`telemetry`](telemetry.md#log).

## `audit_log`

Uma linha por escrita da API de gestão, gravada **na mesma transação** da escrita. Esta spec entrega a tabela, o mecanismo e as linhas das suas próprias escritas. Cada spec seguinte que cria uma escrita de gestão (Channels, Recipients, Groups, Templates, Flows) grava a sua linha pelo mesmo mecanismo.

- **Colunas**: `id` (bigint identity), `project`, `occurred_at`, `actor_type` (`instance_key`/`project_key`), `actor_id`, `action` (`create`/`revoke` aqui; `update`/`delete` nas specs seguintes), `resource_type` (`project`/`project_key` aqui), `resource_id` e `before`/`after` em jsonb.
- **Project da linha**: o Project de que a escrita trata. A criação do Project leva o próprio slug; a emissão e a revogação de chave levam o Project da chave. Assim a coluna é `not null`, e o `manage` do Project lê também o que a Instance key fez nele.
- **Segredos sempre redigidos**: hash de chave, chave em claro e credenciais de Channel nunca entram em `before`/`after`. A Project key aparece como `{id, prefix, scope, created_at, revoked_at}`.
- **Revogação**: a linha `revoke` leva em `before` a chave ativa e em `after` a mesma chave com o `revoked_at`, que a `application` carimba. Revogar uma chave já revogada não muda nada e **não** grava outra linha; duas revogações concorrentes da mesma chave gravam uma linha só.
- **Fora da auditoria**: o `save` de Recipient feito por Event ou por Direct message ([`recipients-groups`](recipients-groups.md#worker-a-direct-message-com-o-cadastro)), que é escrita do worker (o risco disso está no [ADR 0007](../adr/0007-save-overwrites-registry.md)), e as escritas da CLI `instance-key`.
- Sem partição e sem retenção: fica fora do `HISTORY_RETENTION_DAYS`.
- **Transação no adapter**: o port de persistência de cada escrita recebe a entrada de auditoria junto com o dado, e o adapter Postgres grava os dois numa transação. A `application` monta a entrada (ator, ação, recurso, `before`/`after` redigidos), e nenhuma transação atravessa o port.
  - Ordem na transação: o dado primeiro, a linha depois (`audit_log.project` tem chave estrangeira para `projects.slug`). Falhou qualquer uma das duas, nenhuma fica.
  - `before` de uma criação (e `after` de uma remoção) é SQL `NULL`, não o jsonb `null`.
  - Unique violation da chave natural da escrita (aqui, a PK `projects_pkey`, o slug) vira o erro de chave natural repetida do port, que a API responde 409 `already-exists` em qualquer rota. Outra unique violation (colisão de `id` ou de `hash` de chave) continua erro interno, 500.
  - Desvio, no `PATCH` de Recipient ([`recipients-groups`](recipients-groups.md#merge-sob-lock)): a `application` monta o ator, a ação e o recurso, e o adapter preenche o `before`/`after` com a linha travada e o resultado do merge, porque o merge só é correto sob o lock da linha, e o lock não atravessa o port. No `DELETE` de Recipient, de Channel ([`channels`](channels.md#auditoria)) e de Group ([`recipients-groups`](recipients-groups.md#merge-sob-lock)), o adapter preenche o `before` com a linha que o `DELETE … RETURNING` apagou, na mesma transação, e não com uma leitura anterior que uma escrita concorrente deixaria velha. O mesmo vale para os membros em lote de um Group ([`recipients-groups`](recipients-groups.md#membros)): o adapter preenche o `after` (`add_members`) ou o `before` (`remove_members`) com os `external_id` que mudaram sob os locks.
  - O `occurred_at` vem do relógio da API, não do `now()` do Postgres: a `application` carimba a entrada com o mesmo instante que o `after` leva (o `created_at` numa criação, o `revoked_at` numa revogação), e o adapter o grava. Assim o instante que o `after` leva e o `occurred_at` da mesma linha nunca divergem.

### `GET /v1/audit-log`

- Só `manage`/`admin`, sempre do Project da chave. A leitura pela Instance key fica para a UI.
- Filtros: `from` (obrigatório, RFC 3339), `to` (padrão "agora"), `resource_type`, `resource_id` e `actor_id`. Sem `from`: 400.
  - O intervalo é `from` ≤ `occurred_at` < `to`. Filtro vazio vale como ausente, como `limit` e `cursor`.
  - `from` ausente ou vazio, ou `from`/`to` fora do RFC 3339, respondem 400 `validation` com o `detail` dizendo qual, sem `errors` (como `limit` e `cursor`).
  - `resource_type`, `resource_id` e `actor_id` comparam por igualdade. Um `actor_id` que não é UUID não casa com linha nenhuma: página vazia, não 400. O mesmo vale para um `resource_type`/`resource_id` com byte NUL ou UTF-8 inválido, que o Postgres não guarda.
- Ordem por (`occurred_at`, `id`) desc, com o cursor de `foundation`. Índice (`project`, `occurred_at`, `id`). A query não tem `OR` no keyset, que o plano genérico de um prepared statement não simplificaria: a primeira página parte de (`to`, maior `bigint`).
- Item: `{id, occurred_at, actor: {type, id}, action, resource_type, resource_id, before, after}`. O `id` é o inteiro da linha; `before`/`after` vêm como o JSON gravado, `null` onde a coluna é `NULL`.

## Postgres

O que `foundation` deixou para cá:

- **`pgxpool`**: um pool por processo, aberto no boot do `serve` e do `instance-key` a partir de `DATABASE_URL`. O `work` ganha o seu quando tiver a primeira query.
- **sqlc**: `sqlc.yaml` na raiz, com `engine: postgresql`, `sql_package: pgx/v5`, o schema lido de `internal/providers/postgres/migrations/` e as queries de `internal/providers/postgres/queries/`. O código gerado entra no repo, num subpacote de `internal/providers/postgres/`. `make sqlc` roda a imagem `sqlc/sqlc` fixada por versão.
- **`make ci`** ganha o passo 3 de `foundation`: `sqlc generate` sem diff.
- **Primeira migration** (`001_tenancy.sql`):
  - `projects` (`slug` PK `COLLATE "C"`, `created_at`), com `check` do formato do slug;
  - `keys` (`id` uuid PK, `project` nulo para a Instance key, `scope`, `prefix`, `hash` bytea único, `created_at`, `revoked_at`), com um `check` que exige `project` e `scope` juntos (Project key) ou nenhum dos dois (Instance key), e o `scope` em `publish`/`manage`/`admin`;
  - `audit_log`, como acima;
  - `keys.project` e `audit_log.project` com chave estrangeira para `projects.slug`, também `COLLATE "C"`: Projects nunca são apagados, e o slug de uma linha sempre existe.
- **Ports** em `internal/ports`, estreitos, implementados em `internal/providers/postgres/`: um para Projects, um para chaves (inclusive a busca pelo hash) e um para ler a auditoria. Os fakes em memória dos testes unitários fazem as vezes da segunda implementação.

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: os paths das seis rotas, o `securitySchemes` `bearer` (`type: http`, `scheme: bearer`) e a `security` em cada rota autenticada. O teste de drift de `foundation` passa a cobri-las.
- **`docs/api/problems.md`** ganha:
  - `unauthorized` (401): sem chave, ou chave inválida ou revogada; na [rota de webhook](delivery-reports.md#rota-de-webhook), também a assinatura inválida, sem `WWW-Authenticate`;
  - `forbidden` (403): tipo de chave errado para a rota, ou escopo insuficiente;
  - `already-exists` (409): a chave natural já existe (aqui, o slug do Project). As specs seguintes reaproveitam esse `type` nas suas criações.

## `.env.example`

Nenhuma variável nova: o `serve` e o `instance-key` usam o `DATABASE_URL` que `foundation` já documenta. O `serve` passa a exigi-lo no boot, e o `compose.yml` o entrega também ao serviço `api`.

## Docs que mudam junto

- **`README.md`**: o bootstrap de uma instância nova (subir, `instance-key create`, criar o Project, emitir a Project key), os escopos, a rotação de chave por criar e revogar, e o aviso do [ADR 0001](../adr/0001-multi-project-tenancy.md): a credencial do broker equivale a acesso total, porque a fila direta não autentica e aceita qualquer `project` no payload.
- **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.
- **Tabela de comandos do README**: `instance-key` e `make instance-key`.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| `project` obrigatório no payload, carimbado pela API, e dead-letter de Publication com Project ausente ou inexistente | `direct-message` |
| Rotas de publicação e de consulta do histórico, com os seus escopos | `direct-message` |
| Linhas de auditoria de Channels, com as credenciais redigidas | `channels` |

Fora do v2: login humano, JWT/OAuth, gestão de Instance keys pela API, leitura da auditoria pela Instance key, emissão de chave pelo `admin`, expiração de chave, renomear ou apagar Project e rate limit da API (fica com o proxy do operador).

## Critérios de aceite

- Numa instância nova, `instance-key create` imprime uma chave `mdi_…`, e com ela `POST /v1/projects` cria um Project e `POST /v1/projects/{project}/keys` emite uma chave `mdk_…` que só aparece nessa resposta.
- `GET /v1/projects/{project}/keys` lista a chave emitida com `prefix` e sem o segredo. Depois do `DELETE`, ela continua listada com `revoked_at`, e o request seguinte com ela responde 401.
- `instance-key revoke <id>` faz a Instance key responder 401 no request seguinte.
- Os testes unitários provam, com os fakes em memória:
  - 401 com `WWW-Authenticate: Bearer` sem header, com outro esquema, com chave desconhecida e com chave revogada;
  - 403 para Instance key em `GET /v1/audit-log`, para Project key em `/v1/projects` e para chave `publish` em `GET /v1/audit-log`;
  - `admin` aceito onde se exige `manage` ou `publish`;
  - 400 em slug fora de `^[a-z0-9-]{1,64}$` e em escopo desconhecido, e 409 em slug repetido;
  - 404 ao revogar a chave de outro Project;
  - `GET /v1/audit-log` sem `from` responde 400, e só traz linhas do Project da chave.
- O teste de integração do adapter Postgres prova que a escrita e a sua linha de `audit_log` entram juntas ou não entram, e que nenhum `before`/`after` contém o hash ou a chave.
- `make ci` passa, inclusive o `sqlc generate` sem diff e o drift do OpenAPI com as rotas novas.
