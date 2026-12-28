# message-dispatcher

Um **processador de filas extensível** escrito em Go para despachar mensagens por múltiplos serviços de comunicação.

A ideia central do projeto é a **plugabilidade**: tanto o broker de filas quanto os serviços de disparo são implementações intercambiáveis. Novos brokers (Kafka, SQS, etc.) e novos serviços de disparo (WhatsApp, SMS, Slack, etc.) podem ser adicionados sem alterar o núcleo da aplicação.

Atualmente implementados:
- **Consumer (broker):** RabbitMQ
- **Notifier (disparo):** Resend (e-mail)

---

## Como funciona

```
[ Provider: Consumer ]  →  [ Application ]  →  [ Provider: Notifier ]
   (ex: RabbitMQ)            dispatcher.go        (ex: Resend, WhatsApp,
                             roteia pelo            SMS, Slack...)
                             campo "channel"
```

1. O consumer (provider) se conecta ao broker e fica aguardando mensagens
2. Ao receber uma mensagem, repassa para o `dispatcher` na camada de aplicação
3. O dispatcher lê o campo `channel` do payload e roteia para o notifier correspondente
4. O notifier (provider) executa a entrega pelo serviço configurado

---

## Estrutura do projeto

O projeto segue a **Arquitetura Hexagonal (Ports & Adapters)**: o domínio e a lógica de aplicação são completamente isolados das implementações externas. Novos brokers ou serviços de disparo são adicionados apenas criando um novo provider — sem alterar nada no núcleo.

```
message-dispatcher/
├── docker-compose.yml                      # Ambiente local (RabbitMQ)
├── .github/                                # CI (job check) e Dependabot
├── Makefile                                # Comandos de desenvolvimento
├── cmd/
│   ├── main.go                             # Entrypoint: subcomandos, config e fiação
│   └── main_test.go
├── internal/
│   ├── application/
│   │   └── dispatcher.go                   # Orquestra o roteamento das mensagens
│   ├── domain/
│   │   └── notification.go                 # Entidade central do domínio
│   ├── ports/
│   │   ├── consumer.go                     # Interface: broker de filas
│   │   └── notifier.go                     # Interface: serviço de disparo
│   └── providers/
│       ├── consumers/
│       │   └── rabbitmq/
│       │       ├── consumer.go             # Implementação: RabbitMQ
│       │       └── consumer_integration_test.go
│       ├── notifiers/
│       │   └── resend/
│       │       ├── notifier.go             # Implementação: Resend (e-mail)
│       │       └── notifier_integration_test.go
│       └── postgres/
│           ├── migrate.go                  # Subcomando migrate (goose)
│           ├── migrate_integration_test.go
│           └── migrations/                 # Migrations SQL embutidas no binário
├── .env.example
├── payload.json                            # Exemplo de payload para testes
├── go.mod
└── go.sum
```

### Camadas

| Camada | Responsabilidade |
|---|---|
| `domain` | Entidades e regras de negócio puras, sem dependências externas |
| `ports` | Interfaces (contratos) que definem o que consumers e notifiers devem implementar |
| `application` | Orquestra o fluxo: recebe a notificação e despacha para o notifier correto |
| `providers` | Implementações concretas dos ports (RabbitMQ, Resend, etc.) |

---

## Tecnologias

| Tecnologia | Uso |
|---|---|
| [Go](https://golang.org) | Linguagem principal |
| [RabbitMQ (amqp091-go)](https://github.com/rabbitmq/amqp091-go) | Consumer provider (implementação atual) |
| [Resend](https://github.com/resend/resend-go) | Notifier provider de e-mail (implementação atual) |
| [pgx](https://github.com/jackc/pgx) e [goose](https://github.com/pressly/goose) | Driver do Postgres e migrations |

---

## Como executar

### Pré-requisitos

- [Docker](https://docs.docker.com/get-docker/) com Compose
- `make` (`sudo apt install make`)
- Conta no [Resend](https://resend.com) com domínio verificado

Não é necessário ter Go instalado: o toolchain roda em container.

### 1. Clone o repositório

```bash
git clone https://github.com/felipemaejima/message-dispatcher.git
cd message-dispatcher
```

### 2. Configure as variáveis de ambiente

```bash
cp .env.example .env
```

Preencha `RESEND_API_KEY` e `EMAIL_FROM`, sem aspas: o `--env-file` do Docker as manteria no valor. Os valores de RabbitMQ já vêm apontando
para o `docker-compose.yml`.

### 3. Suba o ambiente e rode

```bash
make up    # sobe o RabbitMQ
make run   # roda o subcomando work, com o .env
```

O `work` declara a fila (quorum queue) ao subir e fica aguardando mensagens. Rode-o
antes do `make publish`: sem a fila declarada, a mensagem publicada se perde. Um
RabbitMQ de um `make up` antigo guarda a fila como clássica, e o `work` falha com
`PRECONDITION_FAILED`: rode `make down` e `make up` de novo.

O binário tem um subcomando por papel (`dispatcher work`, `dispatcher migrate`); sem
subcomando, imprime o uso e sai com 2. A config vem só do ambiente: faltando variável
obrigatória, o boot falha listando todas. O log sai em JSON no stdout (`slog`), sem o corpo da mensagem.
No SIGTERM, o `work` termina a mensagem em andamento e sai.

Em outro terminal:

```bash
make publish   # publica o payload.json na fila
make peek      # mostra quantas mensagens estão na fila
```

### Migrations

`dispatcher migrate` aplica as migrations pendentes no `DATABASE_URL` e sai: rode-o
antes de subir a versão nova. Nenhum outro subcomando migra no boot. Dois `migrate`
ao mesmo tempo se revezam por um lock de sessão no Postgres. Ainda não há migration
(a primeira chega com os Projects): o `migrate` só cria a tabela de versão do goose
(`goose_db_version`) e sai com 0.

Para quem contribui, as migrations ficam em `internal/providers/postgres/migrations/`,
em SQL, só para frente (`-- +goose Up`), com prefixo de zeros à esquerda
(`001_create_projects.sql`). Valem as regras de **expand/contract**:

- toda migration é compatível com o binário anterior, porque o `migrate` roda com a
  versão antiga ainda de pé;
- o que é destrutivo (apagar ou renomear coluna, tabela, restrição nova sobre dado
  antigo) só entra no release seguinte, depois que nenhum binário em uso depende do
  que sai.

O teste de integração do `migrate` cria e apaga um banco próprio no servidor do
`DATABASE_URL`, e é pulado sem ela: o `make up` ainda não sobe Postgres, então
aponte-a para um à mão.

### Comandos disponíveis

`make help` lista todos. Os principais:

| Comando | Descrição |
|---|---|
| `make up` / `make down` | Sobe / derruba o RabbitMQ |
| `make run` | Roda o subcomando `work` com o `.env` |
| `make publish` | Publica `payload.json` na fila |
| `make peek` | Conta mensagens na fila |
| `make logs` | Logs do RabbitMQ |
| `make test` | Testes unitários (sem rede) |
| `make test-integration` | Testes de integração (envia e-mail real) |
| `make ci` | Roda localmente o que o job `check` do CI roda |
| `make build` | Compila o binário local |
| `make shell` | Shell no container Go |

A UI de gerenciamento do RabbitMQ fica em http://localhost:15672 (`app` / `app`).

---

## Formato do Payload

As mensagens publicadas na fila devem seguir o seguinte formato JSON:

```json
{
  "channel": "resend",
  "message": {
    "to": [
      "destinatario@exemplo.com"
    ],
    "subject": "Assunto da mensagem",
    "body": "<h1>Conteúdo HTML</h1>"
  }
}
```

### Campos

| Campo | Tipo | Descrição |
|---|---|---|
| `channel` | `string` | Nome do notifier de destino (ex: `resend`, `whatsapp`) |
| `message.to` | `array<string>` | Lista de destinatários |
| `message.subject` | `string` | Assunto (específico por notifier) |
| `message.body` | `string` | Corpo da mensagem (suporta HTML) |

O campo `channel` é o identificador que o dispatcher usa para rotear a mensagem ao notifier correto.

---

## Extensibilidade

Para adicionar uma nova implementação, basta criar um novo provider respeitando o contrato definido nos `ports` e registrá-lo no dispatcher.

### Novo notifier (serviço de disparo)

Crie uma pasta em `internal/providers/notifiers/<nome>/` implementando a interface `ports/notifier.go`. Exemplos de notifiers que podem ser adicionados:

- WhatsApp
- SMS
- Slack
- Telegram
- Push Notification

### Novo consumer (broker de filas)

Crie uma pasta em `internal/providers/consumers/<nome>/` implementando a interface `ports/consumer.go`. Exemplos de consumers que podem ser adicionados:

- Apache Kafka
- AWS SQS
- Redis Streams
- Google Pub/Sub

---

## Variáveis de Ambiente

| Variável | Descrição |
|---|---|
| `ENVIRONMENT` | Ambiente de execução (`development`, `production`) |
| `RESEND_API_KEY` | Chave de API do Resend. Só do v1; sem ela o `work` sobe e o Resend recusa o envio |
| `EMAIL_FROM` | Domínio verificado para envio de e-mails (ex: `email@seudominio.com`). Só do v1, opcional como a anterior |
| `RABBITMQ_BROKER_URL` | URL de conexão com o RabbitMQ (formato AMQP), obrigatória no `work` |
| `MESSAGES_QUEUE` | Nome da fila a ser consumida (padrão `messages`) |
| `DATABASE_URL` | URL de conexão com o Postgres (`postgres://usuario:senha@host:5432/banco`), obrigatória no `migrate` |
| `LOG_LEVEL` | Nível do log: `debug`, `info`, `warn` ou `error` (padrão `info`) |

---

## Licença

Este projeto está sob a licença MIT.

---

Desenvolvido por [Felipe Maejima](https://github.com/felipemaejima)
