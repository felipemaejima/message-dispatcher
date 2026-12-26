# Laravel for Go como base da API e do worker

Pesquisa do ticket #3 (mapa #1). Fontes consultadas em 2026-12-26. Os links para o código e a documentação embutida do framework apontam para commits fixos: `laravel/go-framework@daa6def` e `laravel/go@c849ba1` (o esqueleto de aplicação).

## Resposta

**Não adotar o Laravel for Go agora, nem para a API, nem para o worker. A base dos dois fica em stdlib `net/http` + `pgx`/`pgxpool` + `sqlc` + migrations em SQL. Laravel PHP só para a API também fica de fora. O Laravel for Go volta a ser avaliado quando chegar à 1.0.**

- **Worker: o subsistema de filas não serve, e o framework não acrescenta nada no caminho quente.** O worker de filas do Laravel só executa jobs no envelope do próprio framework, em que o tipo do job é localizado pelo nome. O driver Redis usa listas e sorted sets, não Streams. Não há driver RabbitMQ. O v2 consome payloads publicados por sistemas externos, e é para isso que existe o port `Consumer`. Um `queue.Driver` próprio resolve o transporte, mas não resolve o formato da mensagem.
  - Daria para hospedar o `Consumer` atual num comando de console de longa duração (`LongRunning`, [console](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/console.md#long-running-commands)), mas aí o Laravel vira só um `main` com dependências a mais.
- **API: tecnicamente viável, mas cara de manter.** O framework é `net/http` por baixo, o roteador delega ao `http.ServeMux`, as migrations e o worker estão no mesmo binário, e o `*db.DB` aceita código gerado pelo `sqlc`. O problema é a instabilidade:
  - O primeiro beta saiu em 2026-12-02. Até 2026-12-22 já eram sete tags (v0.1.0 a v0.5.0).
  - Cada minor de v0.2 a v0.5 trouxe breaking changes documentadas.
  - O projeto não aceita PRs de fora.
  - O layout é imposto: o módulo se chama sempre `app` e os pacotes ficam na raiz (`models/`, `handlers/`, `jobs/`). Isso briga com o módulo `github.com/felipemaejima/message-dispatcher` e com `internal/{domain,application,ports,providers}`.
  - Separar a API do worker cria a pergunta de quem é dono do schema: o ORM e as migrations em Go do Laravel, ou SQL lido pelo `sqlc` no worker.
- **Os dois juntos: herda os problemas do worker.**
- **Laravel PHP só para a API: não.** Traria um segundo runtime (PHP ≥ 8.3 e extensões), uma segunda linguagem e um modelo de domínio duplicado entre PHP e Go, em troca de CRUD e auth que o Go resolve com pouco código.

**Trade-offs da recomendação.** Com stdlib + pgx + sqlc, o projeto escreve à mão o que o Laravel daria pronto:
- auth por token (hash SHA-256 de um token aleatório, buscado no Postgres);
- validação de entrada;
- paginação;
- o runner de migrations, que é uma ferramenta pequena ou um container.

Em troca:
- nenhuma API do framework muda debaixo do projeto;
- o hexágono continua como está;
- o pgx nativo dá `CopyFrom` para gravar o histórico em lote, coisa que o `database/sql` (base do Laravel for Go) não expõe.

**O que não decide a questão:**
- **Go 1.27**: é só trocar a imagem `golang:1.26` por `golang:1.27`.
- **Licença**: MIT.
- **Throughput HTTP**: mesmo um benchmark de terceiros põe o Laravel for Go na casa dos milhares de req/s.

Nenhuma fonte mede throughput do worker de filas do Laravel for Go, então nada aqui sustenta ou derruba a meta de 1.000 envios/s por réplica com ele.

## Evidências

### Maturidade

- A documentação traz um aviso de beta: "Laravel for Go is currently in beta. Releases before 1.0 may include breaking changes to APIs and configuration." ([installation](https://laravel.com/go/docs/0.x/installation.md), [upgrading](https://laravel.com/go/docs/0.x/upgrading.md))
- O post de lançamento é de 2 de dezembro de 2026: "Today we are releasing the first beta of Laravel Go" ([blog](https://laravel.com/blog/introducing-laravel-for-go)).
- Tags do `laravel/go-framework`, por data do commit:

  | Tag | Data |
  |---|---|
  | v0.1.0 | 2026-12-02 |
  | v0.1.1 | 2026-12-03 |
  | v0.1.2 | 2026-12-03 |
  | v0.2.0 | 2026-12-04 |
  | v0.3.0 | 2026-12-08 |
  | v0.4.0 | 2026-12-16 |
  | v0.5.0 | 2026-12-22 |

  Não há GitHub Releases, só tags ([tags](https://github.com/laravel/go-framework/tags)). Fonte: `gh api repos/laravel/go-framework/tags`.
- O `docs/upgrade.md` tem uma seção de breaking changes em cada minor. v0.2.0 e v0.3.0 têm "Breaking API changes". A v0.4.0 renomeia métodos de relacionamento, `r.ValidateInInto` e `r.OnFinish`. A v0.5.0 passa o context para mailables e para `Input.Mismatches` ([upgrade.md](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/upgrade.md), [CHANGELOG](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/CHANGELOG.md)).
- O caminho oficial de upgrade é um agente seguindo uma skill: "Upgrading a Laravel for Go application is designed to be handled by your AI coding agent" ([upgrading](https://laravel.com/go/docs/0.x/upgrading.md)).
- Não há contribuição externa por código: "This repository doesn't accept pull requests from outside contributors" ([CONTRIBUTING](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/CONTRIBUTING.md), [README do esqueleto](https://github.com/laravel/go/blob/c849ba1bbb40510e741e1e896210f492895a72f8/README.md)).

### Go 1.27

- O `go.mod` do framework declara `go 1.27` ([go.mod](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/go.mod)). A documentação de instalação confirma: "Laravel needs Go 1.27 or later" ([installation](https://laravel.com/go/docs/0.x/installation.md)). O envelope da fila usa `encoding/json/v2` ([queue/payload.go](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/queue/payload.go)).
- O go1.27.0 saiu em 2026-08-19 e a versão corrente é a go1.27.5, de 2026-12-08 ([Go release history](https://go.dev/doc/devel/release)). Para o repo, que hoje usa `go 1.26.4` e a imagem `golang:1.26` no `Makefile`, a migração é trocar a imagem.

### Docker sem CLI no host

- O instalador oficial é um `curl … | sh` que grava o CLI em `~/.laravel/bin` ([installation](https://laravel.com/go/docs/0.x/installation.md)).
- O CLI é dispensável depois que a aplicação existe: "In environments where the `laravel` CLI isn't installed, run commands through Go instead: `go run . route:list`" ([development](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/development.md)).
- Em produção tudo roda pelo binário: `./app`, `./app migrate --force` e `./app queue:work`. As migrations são compiladas dentro dele. Num container, o servidor precisa de `SERVER_HOST=0.0.0.0` ([deployment](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/deployment.md)).
- A documentação não traz guia de Docker nem um jeito de criar a aplicação sem o CLI. O esqueleto é público ([laravel/go](https://github.com/laravel/go)), mas clonar o esqueleto não é um caminho documentado.

### Node/Vite numa API pura

- A instalação pede Node: "install Go, Node.js, and Git". O `laravel new` "installs its frontend dependencies" e já vem com Inertia, React, TypeScript, Tailwind e Vite Plus ([installation](https://laravel.com/go/docs/0.x/installation.md)).
- O binário Go não depende de Node. O `main.go` só chama `laravel.Run(bootstrap.Options())` ([main.go](https://github.com/laravel/go/blob/c849ba1bbb40510e741e1e896210f492895a72f8/main.go)).
- O fluxo de desenvolvimento passa por npm: `npm run dev` usa `concurrently` com air e `vp dev` ([package.json](https://github.com/laravel/go/blob/c849ba1bbb40510e741e1e896210f492895a72f8/package.json)).
- O `bootstrap/app.go` do esqueleto liga Inertia e sessão por padrão ([bootstrap/app.go](https://github.com/laravel/go/blob/c849ba1bbb40510e741e1e896210f492895a72f8/bootstrap/app.go)).
- Sem um build do Vite, os helpers degradam sem quebrar a página: "`vite` writes its HTML comment and `viteAsset` returns an empty URL" ([vite](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/vite.md)).
- **Não há modo "API-only" documentado.** Tirar Node, Inertia e Vite do esqueleto seria trabalho manual.

### Peso de dependências

O `go.mod` do framework puxa diretamente:
- os drivers de MySQL e SQLite (`modernc.org/sqlite`), além do pgx;
- `go-redis`;
- OpenTelemetry com o exporter OTLP;
- protobuf;
- e, de forma transitiva, gRPC.

O repo hoje tem três dependências diretas ([go.mod do framework](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/go.mod)).

### Convivência com a arquitetura hexagonal

**Layout**
- "`go.mod` names your module `app`, so your packages import one another by paths that start with `app`" ([structure](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/structure.md)).
- Os pacotes ficam na raiz e são agrupados por tipo de código (`routes`, `models`, `handlers`, `jobs`, `services`), não por camada.

**Dependências**
- As dependências da aplicação são lidas do context com `services.From(ctx)`. Campos de interface no `Services` são permitidos, mas o acesso continua sendo pelo context ([services](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/services.md)).
- Banco, fila e mail também são alcançados pelo context (`db.Table`, `mail.To`). É um service locator, não injeção pelos construtores, como o `cmd/main.go` faz hoje.

**Filas** ([queues](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/queues.md))
- Os drivers embutidos são `database`, `redis`, `sqs`, `sync`, `discard` e `cloud`. Não há RabbitMQ.
- Um job é uma struct com `Handle(ctx) error`, listada em `jobs.All`. O worker executa só os jobs dessa lista: "Laravel records each job's name in the queue payload and finds the job's type by that name when a worker runs it".
- O envelope tem `version`, `id`, `job`, `data`, `dispatched_at` e mais campos ([queue/payload.go](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/queue/payload.go)).
- O driver Redis usa `RPUSH`/`BLPOP`/`ZADD`/`ZRANGEBYSCORE` mais um script Lua. São listas, não Streams nem consumer groups ([queue/redisqueue](https://github.com/laravel/go-framework/tree/daa6defaf987aff4403c8373c728ba434e8f7d48/queue/redisqueue)).
- Dá para plugar um backend novo implementando `queue.Driver` (`Push`, `Reserve`, `Clear`). O `Reserve` devolve um job reservado por vez, e o worker cuida de retries, timeouts e lease ([queue/driver.go](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/queue/driver.go)).
- A concorrência é por processo, com `queue:work --concurrency=N`, uma goroutine por job.

**Banco**
- É construído sobre `database/sql`.
- O `*db.DB` expõe `ExecContext`, `QueryContext` etc. e pode ser passado ao código gerado pelo `sqlc`, entrando inclusive nas transações do framework ([database](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/database.md#using-databasesql-directly)).
- As migrations são funções Go com um schema builder (ou SQL), compiladas no binário. Só rodam para frente: não há `down` nem rollback ([migrations](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/migrations.md)).

**Auth**
- Há personal access tokens com escopos e expiração, guardados com hash numa tabela `personal_access_tokens` ligada a um model `User` ([api-authentication](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/api-authentication.md)).
- Um guard próprio também é suportado ([authentication](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/docs/authentication.md)).

### Throughput HTTP

- O roteador "delegates to [http.ServeMux]" ([routing/router.go](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/routing/router.go)). A aplicação é um `http.Handler` ([installation](https://laravel.com/go/docs/0.x/installation.md)).
- O benchmark da própria Laravel roda num Laravel Cloud Pro de 4 GiB, com MySQL e rampa de 1 a 2.000 RPS ([blog](https://laravel.com/blog/laravel-rust-benchmark), [repo](https://github.com/laravel/laravel-framework-benchmarking-2026), que testou a v0.1.1).
  - Diz que o Laravel for Go segurou taxas altas por mais tempo que PHP, Django e Rails, e que nenhum framework chegou a 2.000 RPS.
  - O número do Go só aparece num gráfico interativo, sem valor no texto. Laravel PHP fez 97 RPS no melhor trecho.
  - Sob carga, a latência do Go se espalha. O post atribui isso, sem confirmar, à fila de conexões do `database/sql`.
- **Fonte não primária:** [ohugonnot/laravel-bench](https://github.com/ohugonnot/laravel-bench) testou a v0.2.0 numa única rodada, num laptop com WSL2. Usar só a proporção, não os números absolutos.
  - Em `GET /api/posts`, o Laravel for Go fez 7.367 req/s e o `net/http` puro, 11.414.
  - Em `/health`, foram 91.258 contra 210.430.
  - O Laravel PHP com Octane fez 1.606 em `GET /api/posts`.

### Licença

- O framework e o esqueleto são MIT ([LICENSE do framework](https://github.com/laravel/go-framework/blob/daa6defaf987aff4403c8373c728ba434e8f7d48/LICENSE.md), [README do esqueleto](https://github.com/laravel/go/blob/c849ba1bbb40510e741e1e896210f492895a72f8/README.md)).

### Alternativa: stdlib `net/http` + `pgx`/`sqlc` + migrations em SQL

- **pgx**: MIT, "supports Go 1.25 and higher and PostgreSQL 15 and higher" ([pkg.go.dev/pgx/v5](https://pkg.go.dev/github.com/jackc/pgx/v5)).
  - A interface nativa é mais rápida que a do `database/sql` e expõe `COPY` e `LISTEN/NOTIFY`, que o `database/sql` não tem.
  - O `CopyFrom` já compensa a partir de cerca de 5 linhas. Isso é relevante para gravar o histórico a 1.000–10.000 envios/s.
  - O `pgxpool` dá o pool concorrente.
- **sqlc**: gera Go a partir de SQL, com `sql_package: "pgx/v5"` desde a v1.18.0 ([using Go and pgx](https://docs.sqlc.dev/en/latest/guides/using-go-and-pgx.html)).
  - Tem imagem oficial `sqlc/sqlc`: `docker run --rm -v $(pwd):/src -w /src sqlc/sqlc generate` ([install](https://docs.sqlc.dev/en/latest/overview/install.html)).
  - Cabe no padrão "nada instalado no host" do `Makefile`.
- **Migrations em SQL**: arquivos `.sql` versionados, aplicados por um runner em container. A escolha da ferramenta fica para a spec de persistência.
- **Encaixe no repo**:
  - Os ports `Consumer` e `Notifier` continuam as costuras.
  - Os providers novos (Redis Streams, Postgres) são pastas em `internal/providers/`.
  - Nenhum SDK vaza para o core, e a configuração continua por env vars.

### Laravel PHP só para a API

- O Laravel 13 exige PHP ≥ 8.3 e um conjunto de extensões (ctype, curl, dom, mbstring, pdo, openssl…), e é servido por Nginx + PHP-FPM ou FrankenPHP/Octane ([deployment](https://laravel.com/docs/deployment)). Seria um segundo runtime e uma segunda imagem.
- O domínio (Canal, Provedor, Evento, Fluxo, templates e receptores) passaria a ser modelado em duas linguagens que compartilham o mesmo schema. A API não é o caminho quente; o worker é. Por isso o ganho de produtividade no CRUD não paga a duplicação.
