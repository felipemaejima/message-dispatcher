# Spec: fundação

Status: implementada (PR #82)

Primeira das 12 specs do v2 e a única sem dependência. Ela entrega o esqueleto em que todas as outras encaixam:
- um binário com subcomandos;
- a API Gin sob `/v1`, com as regras gerais;
- o acesso ao Postgres e as migrations;
- o log em `slog`;
- a imagem distroless e os dois Compose;
- o CI e a release.

O fluxo v1 continua funcionando, agora dentro do subcomando `work`, até a spec `direct-message` removê-lo.

Quem usa: quem opera a instância (sobe, atualiza e faz backup), quem contribui (loop de dev, CI) e, a partir de `tenancy`, todo sistema integrado que fala com a API.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md). Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Topologia: API e worker juntos ou separados, e framework](https://github.com/felipemaejima/message-dispatcher/issues/11);
- [Deploy: Compose em prod e Kubernetes opcional](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185);
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [CI de pull request](https://github.com/felipemaejima/message-dispatcher/issues/26#issuecomment-8127708613);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248).

## Binário e subcomandos

- **Um binário, uma imagem.** `cmd/main.go` despacha por `switch os.Args[1]`, com `flag` em cada subcomando, sem cobra. Ali ficam também a fiação e a leitura de config. Subcomando desconhecido ou ausente imprime o uso e sai com 2.
- **Subcomandos desta spec**:
  - `serve`: a API;
  - `work`: o worker, que nesta spec roda o fluxo v1 (ver [Fluxo v1 até `direct-message`](#fluxo-v1-até-direct-message));
  - `migrate`: aplica as migrations pendentes e sai.
- **Subcomandos de outras specs**: `instance-key` (`tenancy`), `healthcheck` (`telemetry`) e `rotate-credentials` (`channels`) entram no mesmo `switch`.
- **Config**: `os.Getenv` numa função do `main`, por subcomando, que falha no boot listando **todas** as variáveis obrigatórias que faltam, não só a primeira. Sai o `godotenv`. O `.env` chega aos containers pela interpolação do Compose, sem `env_file:`: cada serviço declara em `environment:` só o que o seu subcomando lê (`migrate`: `DATABASE_URL` e `LOG_LEVEL`; `api`: `DATABASE_URL` e `LOG_LEVEL`, e, desde [`channels`](channels.md), `CREDENTIALS_KEY` e `CREDENTIALS_KEY_PREVIOUS`; `worker`: `RABBITMQ_BROKER_URL`, `MESSAGES_QUEUE`, `LOG_LEVEL`, `RESEND_API_KEY` e `EMAIL_FROM`), e as senhas da infra não entram nos containers do dispatcher. Variável nova lida pelo Go entra também no `environment:` do serviço. Ao Go do `Makefile`, o `.env` chega por `--env-file`, quando existe (no CI não existe).
- **Versão**: `main.version`, preenchida no build por `-ldflags "-X main.version=…"`, com `dev` como padrão fora da release.
- **Desligamento**:
  - `serve`: recebe SIGTERM, para de aceitar conexões e termina os requests em andamento dentro dos 10 s padrão do Compose (`http.Server.Shutdown`).
  - `work`: segue o v1 descrito abaixo.

## API: regras gerais

Valem para toda rota pública que as specs seguintes criarem. Nesta spec, a única rota é `GET /v1/openapi.yaml`, e cada regra é provada por teste unitário com rota registrada só no teste. Gin fica confinado em `internal/providers/http/`: nenhum `*gin.Context` entra em `internal/application`, e os handlers passam `c.Request.Context()` adiante.

- **Montagem**: `gin.New()` com recovery e um middleware de log em `slog`, nessa ordem: o recovery é o mais externo, e um panic no próprio middleware de log, ou no do `X-Request-Id`, também cai nele. Os campos e níveis desse log são de `telemetry`.
  - O recovery responde 500 `internal` em Problem Details, com o `request_id` e sem stack nem detalhe interno no corpo. O valor do panic e a stack vão para uma linha `panic` em `slog`, nível `error`, com `request_id`, `panic` (o valor) e `stack`, nunca em texto solto no stderr.
  - A linha do request de um handler em panic sai com status 500, ou com o status já enviado, se a resposta já tinha sido escrita.
  - Resposta já escrita: o recovery não escreve outro corpo, só registra o panic.
  - `http.ErrAbortHandler` volta a subir com `panic`: é a convenção do `net/http` para abortar a resposta sem registrar o panic.
- **Handler que devolve erro**: um adaptador de poucas linhas transforma `func(*gin.Context) error` em `gin.HandlerFunc` e converte o erro em Problem Details. É o único caminho de erro dos handlers.
- **Prefixo `/v1`** em toda rota pública. A versão da API é independente do `version: 2` da Publication na fila.
- **Timeouts**: o `http.Server` do `serve` tem `ReadHeaderTimeout` de 10 s, `ReadTimeout` de 30 s e `IdleTimeout` de 120 s, para que um cliente lento ou ocioso não segure conexões sem prazo.
- **Porta**: o `serve` escuta em `:8080` no container. O host publica em `${API_BIND:-127.0.0.1}:${API_PORT:-8080}`.
- **Caminho**: `UseRawPath` + `UnescapePathValues` ligados, para que um segmento URL-escaped (`a%2Fb`) chegue ao handler como `a/b`. Quem precisa disso é o `external_id`, de `recipients-groups`.
- **JSON**: `snake_case`, timestamps em RFC 3339.
- **Corpo**:
  - até 1 MiB em toda rota (`http.MaxBytesReader`), com 413 acima disso, também no handler que lê o corpo cru e devolve o erro da leitura;
  - campo desconhecido responde 400 (`DisallowUnknownFields`), em toda rota: todo corpo JSON é lido pelo `bind` de `internal/providers/http/body.go`, nunca pelo `ShouldBindJSON` do Gin, que aceita campo desconhecido e algo depois do valor;
  - a fila continua tolerante a campo desconhecido, porque isso é do `Consumer`, não da API.
- **`X-Request-Id`**:
  - o valor do cliente é aceito se casar com `^[A-Za-z0-9._-]{1,128}$`, senão a API gera um UUID;
  - o header sempre volta na resposta;
  - o mesmo valor vai como extensão `request_id` em todo erro.

### Erros: RFC 9457

- Toda resposta de erro é `application/problem+json`, com `type`, `title`, `status`, `detail` opcional e a extensão `request_id`.
- O `type` é uma URL absoluta para uma âncora de `docs/api/problems.md` no `main` (`https://github.com/felipemaejima/message-dispatcher/blob/main/docs/api/problems.md#validation`). Esse arquivo lista cada `type`, com o status e o significado.
- O `detail` nunca ecoa Address, `data`, `external_id` nem credencial.
- **Validação**: os erros do validador do Gin (`validator.ValidationErrors`) e os de `internal/domain` caem no mesmo `errors: [{"field": "to[3].external_id", "rule": "required"}]`. O `field` é o caminho JSON (`RegisterTagNameFunc` com a tag `json`, na semântica do `encoding/json`), nunca o nome do struct Go, salvo onde ele é a própria chave (campo sem tag) ou o único nome (campo `json:"-"`, que não aparece no JSON). Os campos de uma struct embutida sem nome na tag `json` sobem para o nível de quem a embute, como no `encoding/json`. A `rule` é a tag do validador (`required`, `max`…).
  - O erro de `internal/domain` é o `domain.FieldErrors` (lista de `{Field, Rule}`), que o core devolve sem conhecer HTTP.
  - JSON malformado (sintaxe, tipo errado, corpo vazio, algo depois do valor) vira um erro só, sem `field`: `{"rule": "json"}`.
  - Campo desconhecido também vira um erro só, sem `field`, com `rule` `unknown`: o decodificador só dá o nome da chave, não o caminho.
  - Nenhuma mensagem do decodificador ou do validador vai para o `detail`, porque elas trazem nomes de struct Go e trechos do corpo.
- **Divisão do trabalho**: a forma (obrigatório, tipo, tamanho) fica nas tags `binding:` dos structs de request. As invariantes ficam em `internal/domain`, chamadas pela `application`, valendo igual para HTTP, CLI e fila.
- **Mapa de status** (fixo; cada spec usa a linha que lhe cabe):

| Status | Quando |
|---|---|
| 400 | forma ou invariante estrutural: binding, `internal/domain`, campo desconhecido, JSON malformado, cursor inválido |
| 401 | sem chave, ou chave inválida ou revogada, com `WWW-Authenticate: Bearer` (`tenancy`) |
| 403 | escopo insuficiente ou tipo de chave errado para a rota (`tenancy`) |
| 404 | não existe, rota inexistente, ou existe em outro Project |
| 409 | conflito com o estado |
| 413 | corpo acima de 1 MiB |
| 422 | JSON bem formado que a configuração atual recusa |
| 500 | falha interna |

- **`type`s desta spec** em `docs/api/problems.md`: `validation` (400), `not-found` (404, inclusive rota inexistente via `NoRoute`), `payload-too-large` (413) e `internal` (500). As specs seguintes acrescentam os delas no mesmo arquivo.

### Paginação

- Cursor opaco (keyset) em **toda** listagem:
  - `?limit=` com padrão 50 e máximo 500, e `?cursor=` com o cursor;
  - resposta `{"data": [...], "next_cursor": "…" | null}`, sem `total`.
- `limit` fora de 1–500, ou que não é inteiro, responde 400 `validation`, sem ajuste silencioso ao teto. `limit` ou `cursor` vazio vale como ausente.
- O cursor carrega os filtros da consulta, e um cursor usado com filtros diferentes, ou que não decodifica, responde 400 `validation`:
  - os filtros são o caminho do request e todos os parâmetros de query, menos `limit` e `cursor`. Então o cliente troca o `limit` no meio da varredura, mas não o filtro nem o recurso pai (`/groups/a/members` ≠ `/groups/b/members`);
  - o formato interno do cursor não é contrato. O cursor não é assinado: só dá a posição do keyset, e escopo e filtros vêm sempre do próprio request, nunca do cursor;
  - os filtros viajam no cursor só como hash (SHA-256), porque o caminho pode carregar um `external_id`;
  - o `detail` do 400 nunca ecoa o cursor nem os filtros.
- A ordem é de cada listagem: o histórico ordena por `occurred_at` desc, o cadastro pela chave asc.
- Esta spec entrega a codificação do cursor e a leitura de `limit`/`cursor`, em `internal/providers/http/pagination.go`. A primeira listagem é `GET /v1/projects`, de `tenancy`.

### OpenAPI

- **Escrito à mão**, OpenAPI 3.1, em `docs/api/openapi.yaml`, embutido no binário e servido sem auth em `GET /v1/openapi.yaml`.
- Nesta spec, o arquivo traz `info`, os schemas de Problem Details e de página, e o path `/openapi.yaml`. Cada spec seguinte acrescenta os seus paths junto com as rotas.
- Um teste unitário compara `router.Routes()` do Gin com os `paths` do arquivo (método e caminho, com `:param` ↔ `{param}`) e falha nos dois sentidos: rota sem path, ou path sem rota.
- `go:embed` não sobe de diretório: quem embute `docs/api/openapi.yaml` é um pacote no próprio `docs/api/` ou na raiz do módulo.

## Postgres

- **Driver**: `pgx/v5`. O `pgxpool` e o `sqlc` chegam com a primeira query (`tenancy`), que traz a configuração abaixo.
- **sqlc**:
  - `sql_package: pgx/v5`, com `:copyfrom` para os lotes;
  - rodado pela imagem `sqlc/sqlc` no `Makefile`, sem instalação no host;
  - o código gerado entra no repo, num subpacote de `internal/providers/postgres/`.
- **pgx à mão**: fica ao lado do gerado, no mesmo adapter, para queries dinâmicas e para o que o sqlc não expressa.
- **Migrations**: goose v3 como biblioteca, em `internal/providers/postgres/migrations/`:
  - SQL só para frente, embutido via `embed.FS`;
  - `lock.NewPostgresSessionLocker` contra dois `migrate` concorrentes, e `-- +goose NO TRANSACTION` quando necessário;
  - prefixos com zeros à esquerda (`001_`), porque o sqlc lê o schema em ordem lexicográfica;
  - as partições diárias nascem do job do `work` (`direct-message`), não de migration, então o sqlc só vê a tabela pai.
- **Esta spec não cria tabela**: a primeira migration é de `tenancy`. Até ela chegar, o `migrate` com zero migrations conectava, garantia a tabela de versão do goose e saía com 0.
  - o provider do goose recusa zero fontes (`ErrNoMigrations`), então, nesse caso, o `migrate` cria a tabela de versão com a linha de versão 0 pelo próprio store do goose, sob o mesmo `SessionLocker`. Uma migration placeholder queimaria a versão `001_` de `tenancy`. O desvio saiu com a primeira migration, de `tenancy`;
  - o `embed.FS` embutia `all:migrations`, e um `.gitkeep` mantinha o diretório no git e o `go:embed` compilando sem nenhum `.sql`; com o `001_`, ambos saíram e o embed lê `migrations/*.sql`.
- **Expand/contract**: toda migration é compatível com o binário anterior, porque o `migrate` roda com a versão antiga ainda de pé, e o que é destrutivo só entra no release seguinte. A regra fica escrita no README, para quem contribui.
- **Hexágono**: o core alcança o Postgres só por ports estreitos em `internal/ports`, implementados em `internal/providers/postgres/`. Os fakes em memória dos testes unitários fazem as vezes da segunda implementação. Esta spec não cria nenhum port de persistência, porque ainda não há o que persistir. O `AGENTS.md` já trata esses ports como costura deliberada.
- **Ninguém migra no boot**: só o subcomando `migrate`.

## Log

- `log/slog` com handler JSON no stdout, nível por `LOG_LEVEL` (`debug`/`info`/`warn`/`error`, padrão `info`). Valor inválido falha no boot.
- Sai `internal/providers/logger`, que gravava em `storage/logs/` e se perdia com o container. `storage` sai do `.gitignore`.
- Os campos fixos (`cmd`, `version`), os de contexto, os níveis por tipo de evento e o que nunca entra em log são de `telemetry`. Até lá, o v1 loga com o que tem, sem payload (ver [Fluxo v1](#fluxo-v1-até-direct-message)).

## Imagem

`Dockerfile` multi-stage na raiz:
- **build**: `golang:1.27` com `--platform=$BUILDPLATFORM`, cross-compile por `TARGETOS`/`TARGETARCH`, sem QEMU, e `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}"`;
- **final**: `gcr.io/distroless/static-debian12:nonroot`, que traz CA certs e tzdata, roda sem root e não tem shell, com `ENTRYPOINT ["/dispatcher"]`;
- `.dockerignore` mantém `.git`, `.cache`, `bin` e `.env` fora do contexto.

## Compose

O `docker-compose.yml` vira dois arquivos. O projeto é open-source: o `compose.yml` precisa funcionar para quem não conhece o projeto, só com o `.env.example` e o README.

### `compose.yml` (prod, seguro por padrão)

- **Serviços**: `postgres`, `rabbitmq`, `migrate`, `api` e `worker`. Os três últimos usam a mesma imagem `ghcr.io/felipemaejima/message-dispatcher:${DISPATCHER_VERSION:?}`, com `command:` `migrate`, `serve` e `work`. O `DISPATCHER_VERSION` é obrigatório, para que ninguém pegue uma migration nova sem querer num `pull`.
- **Sem senha padrão**: `${POSTGRES_PASSWORD:?}` e `${RABBITMQ_PASSWORD:?}`, e o Compose recusa subir sem elas. Não há suporte a `_FILE` nem a Docker secrets.
- **Postgres sempre interno**: a instância usa só o serviço `postgres` do próprio `compose.yml`. Postgres gerenciado não é suportado ([#83](https://github.com/felipemaejima/message-dispatcher/issues/83) guarda a discussão).
- **URLs**: o `compose.yml` monta `DATABASE_URL` e `RABBITMQ_BROKER_URL` a partir das senhas e dos hostnames da rede (`postgres`, `rabbitmq`). A `DATABASE_URL` é fixa, sem sobrescrita pelo `.env`. Quem usa um RabbitMQ gerenciado define a `RABBITMQ_BROKER_URL` no `.env`, o que sobrescreve a montada, e não sobe o serviço local.
- **Imagens de infra**:
  - `postgres:<major>`: fixado por major, o estável mais recente quando esta spec for implementada, nunca `latest`, e sem tuning;
  - `rabbitmq:4.3-management` ou mais nova, porque o delayed retry das quorum queues de `delivery-guarantees` depende da 4.3 ([ADR 0004](../adr/0004-application-owned-retry.md)).
- **Volumes nomeados** para Postgres e RabbitMQ: a instância é autocontida.
- **Portas**:
  - a API em `${API_BIND:-127.0.0.1}:${API_PORT:-8080}`. O padrão atende um proxy reverso com TLS no mesmo host. Um proxy em outra máquina usa `API_BIND=0.0.0.0`, que abre a API sem TLS para a rede, por decisão explícita de quem opera;
  - o AMQP 5672 em `${BROKER_BIND:-127.0.0.1}`. Com os dois padrões, nada do dispatcher fica exposto fora do host, e quem está fora chega à API pelo proxy reverso. Com `0.0.0.0`, a fila direta fica aberta para a rede, por decisão explícita de quem opera;
  - Postgres e management (15672) nunca são publicados no prod.
- **Ordem de subida**:
  - só o `migrate` faz `depends_on` do `postgres` com `condition: service_healthy`;
  - `api` e `worker` dependem do `migrate` com `condition: service_completed_successfully`;
  - `api` e `worker` não dependem do broker: falham no boot se ele não responder, e o `restart: unless-stopped` tenta de novo;
  - o `migrate` é one-shot (`restart: "no"`).
- **Healthchecks**: `postgres` (`pg_isready`) e `rabbitmq` (`rabbitmq-diagnostics -q ping`). Os de `api` e `worker` chegam com o subcomando `healthcheck`, de `telemetry`. Até lá, `up --wait` espera a infra `healthy`, o `migrate` concluído e `api`/`worker` em `running`.
- **Worker**: sem `container_name`, para escalar com `--scale worker=N` (e para o overlay de `benchmark`), e com `stop_grace_period: 30s`.
- **Logs**: todos os serviços usam `logging: {driver: local}`, por âncora YAML. O `json-file` padrão não rotaciona, e o `slog` a 1k/s enche o disco.
- **TLS** fica fora do Compose: o README indica um proxy reverso na frente da API. O TLS do broker é do operador.

### `compose.dev.yml` (overlay explícito)

O `Makefile` sempre usa `-f compose.yml -f compose.dev.yml`. O overlay:
- troca a imagem por `build: .` em `migrate`, `api` e `worker`;
- publica no localhost o Postgres (`${POSTGRES_PORT:-5432}`) e o management (`${RABBITMQ_MANAGEMENT_PORT:-15672}`). Com elas e `API_PORT`/`BROKER_PORT`, dois `make up` (worktrees paralelos) sobem lado a lado;
- usa as credenciais `app`/`app`. O `Makefile` exporta `POSTGRES_PASSWORD` e `RABBITMQ_PASSWORD` com padrão `app`, `DISPATCHER_VERSION` com padrão `dev` (a tag da imagem construída localmente) e, desde [`channels`](channels.md), `CREDENTIALS_KEY` com um valor fixo de dev, público no repositório e marcado num comentário como só de dev, quando o `.env` não as define, porque o `${…:?}` do `compose.yml` é avaliado antes do overlay. Um `docker compose up` sem o `Makefile` continua recusando subir sem elas.

O overlay de bench (`bench/compose.bench.yml`) é de `benchmark`, e o `FAKE_PROVIDER_ENABLED` de `channels`.

## Fluxo v1 até `direct-message`

A `main` nunca quebra: o payload v1 (`{"channel":"resend","message":{…}}`, `payload.json`) continua sendo entregue até `direct-message` removê-lo de uma vez.

- O `work` consome `MESSAGES_QUEUE` do `RABBITMQ_BROKER_URL` e entrega pelo Resend, como o `cmd/main.go` atual. O adapter fica em `internal/providers/consumers/rabbitmq/`. A troca para `internal/providers/brokers/` vem com o `Publisher`, em `direct-message`.
- **Quem declara a fila**: o `work`, de forma idempotente ao subir, já como **quorum queue** (`x-queue-type: quorum`), o tipo decidido no [ADR 0004](../adr/0004-application-owned-retry.md). Os demais argumentos (dead-letter, `delivery-limit`, delayed retry) e a fila `bulk` são de `direct-message`, `delivery-guarantees` e `flows`. Antes da `v2.0.0` não sai release, então só um volume de dev pode guardar uma fila declarada por esta spec, e `docker compose down -v` o limpa.
- **Env do v1**: o `work` continua lendo `RESEND_API_KEY` e `EMAIL_FROM` do ambiente, no `cmd/main.go`, e monta com elas a configuração de Channel que o dispatcher do v1 passa ao Resend (o adapter não lê env var, ver [`channels`](channels.md#fluxo-v1-até-direct-message)), contra o [ADR 0002](../adr/0002-api-managed-configuration.md), só até `direct-message`, que remove as duas do código e do `.env.example`. O `work` não falha no boot sem elas: o Resend recusa o envio, e a mensagem cai como hoje.
- **Log**: troca o logger de arquivo por `slog`. Recebida, entregue ou recusada vira uma linha com o `channel` e o erro, **sem** o corpo da mensagem: o v1 logava o payload inteiro, com endereços de e-mail.
- **SIGTERM**: o `work` cancela o consumo, termina a mensagem em andamento (entrega e ack ou nack) e sai dentro dos 30 s de grace. A semântica completa, com Deliveries e `nack` com requeue, é de `direct-message`.
- **Publicar em dev**: saem `make publish` e `make peek`. Até a rota de publicação de `direct-message`, a publicação manual de dev passa pelo management em `http://localhost:15672`.

## Loop de dev e `Makefile`

O Go continua em container `golang:1.27`, sem nada além de Docker no host.

| Alvo | O que faz |
|---|---|
| `make up` | `docker compose -f compose.yml -f compose.dev.yml up -d --build --wait`: infra, `migrate`, `api` e `worker`, do fonte. Mudou código, roda de novo, sem hot reload. |
| `make down` | derruba o ambiente |
| `make logs` | acompanha os logs dos serviços |
| `make migrate` | roda o serviço `migrate` (`run --rm`) |
| `make test` | testes unitários (`-short -race`, sem rede) |
| `make test-integration` | testes de integração dos adapters, rodados na rede do Compose, com o `.env`, se existir, e as URLs que o `compose.yml` monta (as do `.env`, se definidas), para que nenhum teste pule por URL vazia |
| `make vet`, `make tidy`, `make build`, `make shell`, `make clean` | como hoje |
| `make ci` | tudo o que o job `check` roda, na mesma ordem (ver [CI](#ci)) |

- **Saem**: `make run` com `--network host`, `publish`/`peek` via `rabbitmqadmin`, `build-lambda`, `GO_LAMBDA` e `./cmd/lambda`.
- **Rede**: o `.env` usa os hostnames da rede do Compose (`postgres`, `rabbitmq`), e o Go do `Makefile` roda nela, não mais na rede do host.
- **Testes de integração**: leem o ambiente, sem `godotenv`.
  - O do Resend pula sem `RESEND_API_KEY`, além do `-short`, e nunca roda no CI.
  - A regra do `AGENTS.md` "nunca rode `make test-integration`" passa a valer só para o teste que envia e-mail real, e esta spec atualiza o `AGENTS.md`.

## CI

GitHub Actions em `.github/workflows/`, runner `ubuntu-latest`.

- **Gatilhos**: `pull_request` para qualquer branch base (o que inclui as branches de integração `spec/<slug>`) e `push` na `main`, além de `workflow_call`, pelo qual a [release](#release) o chama. Um `concurrency` por ref cancela a execução anterior quando chega commit novo. Chamado, o `github.workflow` é o da release, então o grupo vira um por tag, e a release não declara `concurrency`, para que o grupo do CI não a cancele.
- **Toolchain**: os jobs chamam os alvos do `Makefile`, com o Go em container, sem `setup-go`. A versão do Go tem uma fonte só, e nenhum caminho existe só no CI. O `.cache/` (GOPATH e GOCACHE) vai para o `actions/cache`, com chave no hash do `go.sum`.
- **Job `check`** = `make ci`, na ordem:
  1. `gofmt -l` sem saída;
  2. `go mod tidy` sem diff;
  3. `sqlc generate` sem diff, a partir de quando o sqlc existir (`tenancy`);
  4. `make vet`;
  5. `make test`, que inclui o teste de drift do OpenAPI;
  6. `govulncheck`, com versão fixada.

  O `golangci-lint` fica fora: o `vet` basta até uma dor real aparecer.
- **Job `integration`**: `make up` constrói a imagem (só amd64), roda o `migrate` e espera o `--wait`. Depois roda `make test-integration` contra Postgres e RabbitMQ, sem `.env` e sem segredo: valem as senhas padrão do `Makefile`, e o teste do Resend pula. É também o smoke test da imagem e do `compose.yml`, então não há job de build separado no PR. Até `telemetry`, `api`/`worker` não têm healthcheck, e `running` não prova que o processo ficou de pé: um container em loop de restart também passa. O smoke test completo só vale a partir de `telemetry`. Ele cresce com as specs: o Provider `fake` entra em `channels`, os healthchecks de `api`/`worker` em `telemetry` e o Redis em `redis-broker`. Não há testcontainers-go.
- **Cadeia de suprimento e forks**:
  - só `pull_request`, nunca `pull_request_target`;
  - `permissions: contents: read` no nível do workflow;
  - nenhum segredo nos jobs de PR;
  - actions de terceiros fixadas por SHA de commit, com a tag em comentário;
  - `.github/dependabot.yml` semanal para `github-actions`, `gomod` e `docker`. Sem ele, o pin por SHA congelaria as actions.

### Proteção (rulesets do repo)

- **`main`**:
  - PR obrigatório;
  - checks obrigatórios `check` e `integration`;
  - force push e delete bloqueados;
  - nenhum bypass, nem para admin.

  Ficam fora a aprovação obrigatória, porque com mantenedor único ela tranca o próprio mantenedor, e a exigência de branch atualizada. O método de merge é livre.
- **Tags `v*`**: só o mantenedor cria, e uma tag publicada não pode ser atualizada nem apagada.
- **Demais branches** (`spec/*`, `research/*`): sem ruleset. O CI roda nelas, mas não bloqueia merge.

Os rulesets são configuração do GitHub, não arquivo do repo. O ticket que os cria registra no PR o comando (`gh api`) ou o passo na UI.

## Release

O workflow de release fica montado nesta spec, mas a tag `v2.0.0` só sai com as 12 specs implementadas e o relatório do benchmark completo. Até lá, ninguém cria tag `v*`.

Na tag `v*`:
1. Confirma que o commit da tag está na `main` (`git merge-base --is-ancestor`), e falha se não estiver.
2. Roda `check` e `integration` de novo, pelo mesmo workflow do CI via `workflow_call`, sem duplicar YAML.
3. Publica no GHCR (`ghcr.io/felipemaejima/message-dispatcher`) em amd64 e arm64, com labels OCI (`source`, `licenses`, `version`) do `docker/metadata-action`. Só esse job tem `packages: write`.
   - A tag `v1.2.3` publica `1.2.3`, `1.2`, `1` e `latest`.
   - Uma tag com sufixo (`v1.0.0-rc.1`) publica só a tag exata, sem `latest`, e vira prerelease.
   - O `VERSION` do build é a versão sem o `v` (`1.2.3`), a mesma tag da imagem e do `DISPATCHER_VERSION`. Sem QEMU: o `Dockerfile` faz cross-compile.
4. Cria o GitHub Release com `gh release create --generate-notes`. Não há `CHANGELOG.md`: o aviso de migration de contract vai escrito à mão nas notas.

Ficam fora, até alguém pedir: a assinatura com cosign e o SBOM.

## `.env.example`

Depois desta spec:

| Variável | Uso |
|---|---|
| `DISPATCHER_VERSION` | tag da imagem no `compose.yml`, obrigatória. O exemplo traz a versão atual a partir da `v2.0.0`; antes dela não há imagem publicada, o exemplo fica vazio e o `make up` usa `dev` |
| `API_PORT` | porta da API no host (padrão `8080`) |
| `API_BIND` | interface em que a API é publicada (padrão `127.0.0.1`) |
| `BROKER_BIND` | interface em que o AMQP é publicado (padrão `127.0.0.1`) |
| `BROKER_PORT` | porta do AMQP no host (padrão `5672`) |
| `POSTGRES_PORT`, `RABBITMQ_MANAGEMENT_PORT` | só no `make up`: portas do Postgres e do management no localhost (padrão `5432` e `15672`) |
| `POSTGRES_PASSWORD`, `RABBITMQ_PASSWORD` | senhas da infra, vazias no exemplo: o prod recusa subir sem elas, e o `make up` usa `app` |
| `RABBITMQ_BROKER_URL` | opcional: sobrescreve a URL que o `compose.yml` monta, para um RabbitMQ gerenciado. A `DATABASE_URL` não vai no `.env`: o `compose.yml` a monta, porque o Postgres é sempre o interno |
| `MESSAGES_QUEUE` | nome da fila (padrão `messages`) |
| `LOG_LEVEL` | nível do `slog` (padrão `info`) |
| `RESEND_API_KEY`, `EMAIL_FROM` | só o v1, removidas por `direct-message` |

As specs seguintes acrescentam as suas: `TELEMETRY_ADDR` (`telemetry`), `HISTORY_RETENTION_DAYS` (`direct-message`), `CREDENTIALS_KEY`/`CREDENTIALS_KEY_PREVIOUS` e `FAKE_PROVIDER_ENABLED` (`channels`), e `BROKER`, `COMPOSE_FILE`, `REDIS_PASSWORD` e `REDIS_URL` (`redis-broker`, que também tira o `rabbitmq` do `compose.yml` e põe cada broker num arquivo Compose próprio).

## Docs que mudam junto

- **`README.md`**:
  - como subir em dev (`make up`) e em prod (`docker compose pull && docker compose up -d`, com segundos de API fora aceitos);
  - os dois Compose, `API_BIND`, `BROKER_BIND` e o proxy reverso para TLS;
  - a receita de backup (`pg_dump` via `docker compose exec`, ou snapshot do volume);
  - a regra expand/contract;
  - a tabela de variáveis e a de comandos;
  - sai a menção a `make run`/`publish`/`peek`, a Lambda e ao logger em arquivo.
- **`AGENTS.md`**: a regra do `make test-integration` passa a valer só para o teste que envia e-mail real.
- **`docs/api/problems.md`** e **`docs/api/openapi.yaml`**: nascem aqui.
- **`.env.example`**: como acima.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| `instance-key`, Projects, Project keys, middleware de auth, `audit_log`, a primeira migration e a configuração do sqlc | `tenancy` |
| Channels, `GET /providers`, cifragem de credenciais, Provider `fake` e `FAKE_PROVIDER_ENABLED` | `channels` |
| Envelope v2, `Publisher` com confirms, topologia completa do broker, pasta `brokers/`, histórico e partições, `HISTORY_RETENTION_DAYS` e a remoção do v1 | `direct-message` |
| Retry, rate limit e `Idempotency-Key` | `delivery-guarantees` |
| `/metrics`, `/health`, `TELEMETRY_ADDR`, subcomando `healthcheck`, healthchecks de `api`/`worker` e os campos de log | `telemetry` |
| `bench/compose.bench.yml`, k6 e `make bench` | `benchmark` |
| Redis Streams, `BROKER`, `COMPOSE_FILE`, `REDIS_PASSWORD`, `REDIS_URL` e um arquivo Compose por broker | `redis-broker` |

Fora do v2: Kubernetes, AWS Lambda, rate limit da API (fica com o proxy do operador) e CORS (chega com a UI).

## Critérios de aceite

- `make up` num clone limpo, só com `cp .env.example .env` e Docker no host, sobe tudo, e o `migrate` sai com 0.
- `docker compose up` só com o `compose.yml` e sem `POSTGRES_PASSWORD` (ou sem `DISPATCHER_VERSION`) recusa subir. `docker compose -f compose.yml config` com as variáveis definidas não publica Postgres nem management, e publica a API e o AMQP só em `127.0.0.1`.
- Uma mensagem v1 publicada pelo management é entregue pelo Resend, e a fila `messages` aparece como quorum.
- `GET /v1/openapi.yaml` responde o arquivo. Rota inexistente responde 404 em `application/problem+json`, com `request_id` igual ao `X-Request-Id`.
- Os testes unitários provam, com rota registrada no teste:
  - 413 acima de 1 MiB;
  - 400 em campo desconhecido e em JSON malformado;
  - `errors[].field` com o caminho JSON, também no campo de struct embutida;
  - aceitação ou troca do `X-Request-Id` do cliente;
  - 500 sem detalhe interno num panic, inclusive no middleware de log; resposta já escrita sem segundo corpo; `http.ErrAbortHandler` repropagado;
  - cursor com filtro trocado respondendo 400;
  - o drift do OpenAPI nos dois sentidos.
- `make ci` passa localmente. O PR roda `check` e `integration`, e a `main` exige os dois.
- O workflow de release existe, mas nenhuma tag `v*` é criada. A primeira execução real (checagem da `main`, publicação no GHCR, GitHub Release) é a da `v2.0.0`.
