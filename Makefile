# Valor do shell, senao o do .env (ultima linha, sem CR), senao o padrao: vazio conta como ausente.
env = $(or $($(1)),$(shell sed -n 's/^$(1)=//p' .env 2>/dev/null | tail -n1 | tr -d '\r'),$(2))

# O broker escolhe os arquivos: o -f vence o COMPOSE_FILE do .env. BROKER=redis make up troca pelo shell.
export BROKER := $(call env,BROKER,rabbitmq)
COMPOSE := docker compose -f compose.yml -f compose.$(BROKER).yml -f compose.dev.yml $(addprefix -f ,$(wildcard compose.$(BROKER).dev.yml))

# O ${...:?} do compose.yml e avaliado antes do overlay: o dev precisa dos padroes.
export POSTGRES_PASSWORD  := $(call env,POSTGRES_PASSWORD,app)
export RABBITMQ_PASSWORD  := $(call env,RABBITMQ_PASSWORD,app)
export REDIS_PASSWORD     := $(call env,REDIS_PASSWORD,app)
export DISPATCHER_VERSION := $(call env,DISPATCHER_VERSION,dev)
# Chave de cifragem das credenciais de Channel SO DE DEV: publica no repositorio, nunca use em prod.
export CREDENTIALS_KEY    := $(call env,CREDENTIALS_KEY,mKKgJBdWQEVTgaxax8L3dbVy58qXgcFk4xNuN6s1zYc=)

# Toolchain Go roda em container: nao precisa de Go instalado na maquina.
# -u: arquivos gerados saem com o seu usuario, nao root
# GOPATH/GOCACHE em .cache/: cache persiste entre runs, sem volume nomeado
# -modcacherw: o cache de modulos sai gravavel, e o rm -rf do clean e do git worktree remove funciona
DOCKER_GO := docker run --rm -t \
		-v "$(PWD)":/app -w /app \
		-u $(shell id -u):$(shell id -g) \
		-e GOPATH=/app/.cache/gopath -e GOCACHE=/app/.cache/gobuild -e GOFLAGS=-modcacherw
GO        := $(DOCKER_GO) golang:1.27 go
SQLC      := docker run --rm -v "$(PWD)":/src -w /src -u $(shell id -u):$(shell id -g) sqlc/sqlc:1.32.0

.DEFAULT_GOAL := help

help: ## Lista os comandos
	@grep -hE '^[a-z][a-z-]*:.*##' $(MAKEFILE_LIST) | sed -E 's/:[^#]*## /\t/' | expand -t22

# --- ambiente ---------------------------------------------------------------

up: ## Sobe infra, migrate, api e worker, construidos do fonte
	$(COMPOSE) up -d --build --wait

down: ## Derruba o ambiente (os volumes ficam)
	$(COMPOSE) down

down-v: ## Derruba o ambiente e apaga os volumes
	$(COMPOSE) down -v

logs: ## Acompanha os logs dos servicos
	$(COMPOSE) logs -f

migrate: ## Roda o migrate
	$(COMPOSE) run --rm migrate

# @: o eco da receita sujaria o stdout, que no create leva so a chave.
instance-key: ## Cria, lista ou revoga Instance keys (ARGS=create | list | "revoke <id>")
	@$(COMPOSE) run --rm migrate instance-key $(ARGS)

# O api e o servico que tem a CREDENTIALS_KEY e a CREDENTIALS_KEY_PREVIOUS.
rotate-credentials: ## Recifra as credenciais de Channel com a CREDENTIALS_KEY (rotacao)
	$(COMPOSE) run --rm api rotate-credentials

# Leva dezenas de minutos e ocupa a maquina. Os parametros (S, WORKERS, ...) vao pelo ambiente.
bench: ## Benchmark num projeto Compose a parte (S=s1|s2|s5|s6|s7|s8|s9, INDEXES=pk; ver README, Benchmark)
	@bench/run.sh

# --- go (tudo em container) -------------------------------------------------

# -race: o golang:1.27 tem cgo e gcc; o cache de Channels se diz seguro para uso concorrente.
# Os bench/*_test.sh rodam no host: so bash e awk, sem Go e sem Docker.
test: ## Testes unitarios com o race detector e os dos scripts do bench (sem rede, sem e-mail real)
	@for t in bench/*_test.sh; do echo "$$t"; bash "$$t" || exit 1; done
	$(GO) test -short -race ./...

# Na rede do Compose, com as URLs que o compose.<BROKER>.yml monta, salvo se o .env as define.
# So a URL do broker escolhido: os testes do adapter do outro pulam.
# API_URL leva o teste ponta a ponta a api do make up.
# Sem .env (o CI), sem --env-file: o docker run recusaria o arquivo ausente.
test-integration: ## Testes de integracao (exige 'make up'; com RESEND_API_KEY, envia e-mail real)
	$(DOCKER_GO) --network $$($(COMPOSE) config | sed -n 's/^name: //p')_default $(addprefix --env-file ,$(wildcard .env)) \
		-e DATABASE_URL='postgres://app:$(POSTGRES_PASSWORD)@postgres:5432/app' \
		$(if $(filter redis,$(BROKER)),-e REDIS_URL='$(call env,REDIS_URL,redis://:$(REDIS_PASSWORD)@redis:6379/0)',-e RABBITMQ_BROKER_URL='$(call env,RABBITMQ_BROKER_URL,amqp://app:$(RABBITMQ_PASSWORD)@rabbitmq:5672/)') \
		-e API_URL=http://api:8080 \
		golang:1.27 go test -count=1 ./...

vet: ## Analise estatica
	$(GO) vet ./...

tidy: ## Arruma o go.mod
	$(GO) mod tidy

sqlc: ## Gera o codigo do sqlc (internal/providers/postgres/db/)
	$(SQLC) generate

# Mesma ordem do job check (.github/workflows/ci.yml). O wildcard */ pula o .cache/.
.PHONY: ci
ci: ## Roda localmente o que o job check do CI roda
	out=$$($(GO) run cmd/gofmt -l $(wildcard */ *.go)) && test -z "$$out" || { echo "gofmt: $$out"; exit 1; }
	$(GO) mod tidy -diff
	$(SQLC) diff
	$(MAKE) vet
	$(MAKE) test
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

deps: ## Baixa as dependencias
	$(GO) mod download

build: ## Compila o binario local
	$(GO) build -o bin/dispatcher ./cmd

shell: ## Abre um shell no container Go
	$(DOCKER_GO) -i golang:1.27 bash

clean: ## Limpa binarios e cache de build
	rm -rf bin .cache

.PHONY: help up down down-v logs bench migrate instance-key rotate-credentials sqlc test test-integration vet tidy deps build shell clean
