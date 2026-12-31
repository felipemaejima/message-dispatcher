# Spec: redis-broker

Status: implementada

Última das 12 specs do v2, depois de [`flows`](flows.md). Ela traz o Redis Streams como broker alternativo ao RabbitMQ, atrás dos mesmos ports e sem mudar o pipeline:
- a escolha do broker por `BROKER`, com cada broker num arquivo Compose próprio;
- o serviço `redis` no Compose, com AOF e `appendfsync always`;
- o adapter `internal/providers/brokers/redis/`, com o `Publisher` e o `Consumer` nas duas filas (dois streams);
- o atraso dos desfechos que devolvem a mensagem, num sorted set por stream;
- o reclaim de mensagens órfãs, o limite de entregas contra poison e a dead-letter, todos dentro do adapter;
- o Redis no job `integration`.

Quem usa: quem opera a instância e prefere o Redis ao RabbitMQ. Também o sistema integrado que publica direto na fila, que passa a ter um `XADD` como caminho oficial. A API, o worker, o histórico e o contrato da Publication não mudam com o broker.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Publication**, **Delivery**, **Attempt**, **Event**, **Delivery report**). Nenhum termo novo: stream, consumer group e sorted set são vocabulário do Redis, internos ao adapter. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Redis Streams como broker: garantias e trade-offs vs RabbitMQ](https://github.com/felipemaejima/message-dispatcher/issues/4), com a [pesquisa](https://github.com/felipemaejima/message-dispatcher/blob/research/redis-streams-vs-rabbitmq/docs/research/redis-streams-vs-rabbitmq.md);
- [Garantias de entrega: retry, DLQ, idempotência e falha parcial](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529), com o [ADR 0004](../adr/0004-application-owned-retry.md);
- [Agendamento e prioridade de envios](https://github.com/felipemaejima/message-dispatcher/issues/23#issuecomment-8126897641), para os dois streams e o stream de origem no sorted set;
- [Deploy: Compose em prod e Kubernetes opcional](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185), para o `BROKER_BIND` e as senhas;
- [Contrato de telemetria: logs, métricas, tracing e health de API e worker](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539), para a dead-letter contada pelo próprio adapter e o `redis_exporter`;
- [Plano de benchmark e metas de escala](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791) e [Metodologia e ferramentas de benchmark](https://github.com/felipemaejima/message-dispatcher/issues/7), para o S1 no Redis;
- [CI de pull request](https://github.com/felipemaejima/message-dispatcher/issues/26#issuecomment-8127708613);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e a [resolução de `foundation`](https://github.com/felipemaejima/message-dispatcher/issues/28#issuecomment-8128336780), que passou para cá o serviço Redis, a escolha do broker no Compose, `BROKER` e `REDIS_URL`.

## Fatias

O épico começa depois do épico de `flows`, porque o adapter já nasce com as duas filas e o `flow_batch`. São três tickets:

1. **Escolha do broker e `Publisher`**: os arquivos Compose por broker, com o serviço `redis`, `BROKER`, `REDIS_URL` e `REDIS_PASSWORD`, a troca do adapter no `cmd/main.go`, a topologia, o `Publisher` Redis com o `Ping` do `/health` e a parte do `.env.example` e do README que cabe a eles. Com `BROKER=redis`, o `serve` publica e o `work` recusa subir, avisando que o `Consumer` Redis ainda não existe.
2. **`Consumer`**, bloqueado pelo 1: a leitura dos dois streams, os desfechos, o sorted set do atraso e o seu mover, a pausa, o SIGTERM, as métricas, o teste ponta a ponta com `BROKER=redis` e a rodada `BROKER=redis` do job `integration`.

**Desvio do ticket 1: a rodada `BROKER=redis` do job `integration` entra no ticket 2.** O CI roda em todo PR, e no ticket 1 o `work` ainda não sobe com `BROKER=redis`, então o `make up --wait` daquela rodada falharia. No ticket 1, o job `integration` segue só com o RabbitMQ, e o `make test-integration` já passa a `REDIS_URL` com `BROKER=redis`. O teste de integração do `Publisher` pula sem `REDIS_URL` e se prova localmente com o serviço `redis` sozinho (`docker compose … up -d redis`, e o `go test` do pacote com a `REDIS_URL` na rede do Compose).

**Desvio do ticket 1: o `make bench` recusa `BROKER=redis`.** Ele empilha os arquivos do broker pelo `BROKER`, como o `make up`, mas o overlay de bench, a pré-carga e as amostras falam com o RabbitMQ, e sem o `Consumer` Redis nada drena. Então, com `BROKER=redis`, o `bench/run.sh` sai com 2 antes de subir o projeto, até o [S1 no Redis](#para-o-s1-no-redis) de `benchmark`.

**Ticket 2, como foi feito:**
- **O mover sobe com o `work`, ao lado do `Consume`.** O `Consume` retorna na pausa, e o mover precisa seguir rodando nela, então ele não mora dentro do `Consume`: o `MoveDelayed(ctx)` do tipo concreto, fora do port, roda até o `ctx` do `work` acabar (o SIGTERM), e o `cmd/main.go` o inicia no `switch` do broker, só com `BROKER=redis`. O `serve` não o roda.
- **As duas métricas do `Consumer` moram num pacote dos brokers**, `internal/providers/brokers/metrics`, que os dois adapters importam: o mesmo nome registrado duas vezes derrubaria o processo no boot, e o binário liga os dois adapters. O mesmo pacote dá o `OutcomeLabel`, o rótulo `outcome` de cada desfecho, igual nos dois; o RabbitMQ só troca para `requeued` a dead-letter que o broker recusou e voltou por `nack`.
- **A leitura em curso não é abandonada.** O `XREADGROUP` roda num contexto que o SIGTERM e a pausa não cancelam, e toda entrada que ele devolve ganha um desfecho, a `requeue` da sobra se o handler já recebe o contexto cancelado. Por isso a parada espera até o fim do `BLOCK` de 5 s, dentro dos 30 s do `stop_grace_period` do `worker`. Os desfechos e o `XGROUP DELCONSUMER` também rodam fora do contexto cancelado, com 5 s de prazo, como a dead-letter do RabbitMQ.
- **O `XACKDEL` leva o modo `KEEPREF`**, o padrão do Redis, porque o go-redis pede o modo explícito. Com um consumer group só, os modos dão no mesmo.
- **A pausa não apaga o consumer**: o `XGROUP DELCONSUMER` roda só quando o `Consume` retorna nil, como diz [Pausa e SIGTERM](#pausa-e-sigterm). Na pausa, o mesmo `work` volta a ler com o mesmo nome.

3. **Reclaim e poison**, bloqueado pelo 2: o heartbeat das mensagens em mãos, o `CLAIM` na leitura, o limite de entregas e o motivo `delivery_limit`.

**Ticket 3, como foi feito:**
- **O `claimMinIdle` e o intervalo do heartbeat entram pelo `Dial`**, depois dos atrasos, e o `cmd/main.go` passa as constantes exportadas do adapter, `ClaimMinIdle` (60 s) e `HeartbeatInterval` (20 s), como o `rabbitmq.DeliveryLimit`. O limite de entregas fica constante interna: o teste forja o contador com `XCLAIM … RETRYCOUNT`.
- **O heartbeat de cada stream roda até o último handler terminar**, não só até a leitura parar, e o `Consume` o espera antes de devolver o erro e do `XGROUP DELCONSUMER`: um `XCLAIM` atrasado recriaria o consumer apagado. Sem id em mãos, ele não chama o Redis.
- **O poison loga `publication dead-lettered`**, a mesma mensagem da dead-letter do handler, em `warn`, só depois do `EXEC`.

Entre o 2 e o 3, uma réplica que caía deixava as mensagens que tinha em mãos presas no PEL. Isso só aconteceu na branch de integração `spec/redis-broker`, que entrou na `main` inteira. Cada ticket atualiza as docs que muda (ver [Docs que mudam junto](#docs-que-mudam-junto)).

## Escolha do broker

- **`BROKER`**: `rabbitmq` (padrão) ou `redis`, lida por `serve` e `work` na função de config de [`foundation`](foundation.md#binário-e-subcomandos). Outro valor faz o processo não subir.
- **URL obrigatória por broker**: `RABBITMQ_BROKER_URL` só com `rabbitmq`, e `REDIS_URL` só com `redis`. Sem ela, o processo não sobe e lista as que faltam, como as outras.
- **`REDIS_URL`** no formato `redis://` ou `rediss://`, lida por `redis.ParseURL` do go-redis. O TLS é do operador, como o do RabbitMQ. Uma `REDIS_URL` malformada faz o processo não subir, com um erro que nomeia a variável sem ecoar a URL, que leva a senha.
- **No `cmd/main.go`**: um `switch` monta o `Publisher`, o `Consumer` e a função de topologia do adapter escolhido. Nada abaixo de `cmd/` sabe qual broker roda. O `Ping` do `/health` também vem do tipo concreto escolhido.
- **Cliente**: `github.com/redis/go-redis/v9`, dependência nova, presa à pasta do adapter.

## Compose

**Um arquivo por broker**, e só vale o do broker escolhido. O `compose.yml` fica sem broker, e cada broker traz o seu serviço e a parte de `api` e `worker` que depende dele:

| Arquivo | O quê |
|---|---|
| `compose.yml` | `postgres`, `migrate`, `api` e `worker`, sem serviço nem senha de broker (só as variáveis vazias do broker gerenciado) |
| `compose.rabbitmq.yml` | o serviço `rabbitmq`, que sai do `compose.yml`, e em `api`/`worker` `BROKER: rabbitmq` e `RABBITMQ_BROKER_URL: ${RABBITMQ_BROKER_URL:-amqp://app:${RABBITMQ_PASSWORD:?}@rabbitmq:5672/}` |
| `compose.redis.yml` | o serviço `redis`, e em `api`/`worker` `BROKER: redis` e `REDIS_URL: ${REDIS_URL:-redis://:${REDIS_PASSWORD:?}@redis:6379/0}` |
| `compose.rabbitmq.dev.yml` | o management (`${RABBITMQ_MANAGEMENT_PORT:-15672}`) no localhost, que sai do `compose.dev.yml` |

- **A escolha**: o `.env` traz `BROKER` e a linha `COMPOSE_FILE=compose.yml:compose.${BROKER}.yml`, que o `.env.example` já traz pronta. O Compose lê o `COMPOSE_FILE` do `.env` e resolve o `${BROKER}` dentro dele. Então, em prod, `docker compose up -d` carrega só o arquivo do broker escolhido, e quem opera só mexe no `BROKER`.
- **Só a senha do broker escolhido é cobrada**: o `${RABBITMQ_PASSWORD:?}` e o `${REDIS_PASSWORD:?}` moram cada um no arquivo do seu broker, e o arquivo do outro nem é lido. Quem usa Redis não preenche nada de RabbitMQ, e vice-versa. O "sem senha padrão" do [Deploy](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185) continua valendo para o broker que sobe.
- **O `BROKER` do container vem do arquivo**: cada arquivo de broker fixa o `BROKER` de `api` e `worker`. O binário nunca roda com um broker diferente do serviço que subiu, e não há combinação errada possível.
- **Broker gerenciado**: quem usa um RabbitMQ ou um Redis de fora troca a linha para `COMPOSE_FILE=compose.yml` e define no `.env` o `BROKER` e a URL. O `compose.yml` declara no `environment:` de `api` e `worker` `BROKER: ${BROKER:-}`, `RABBITMQ_BROKER_URL: ${RABBITMQ_BROKER_URL:-}` e `REDIS_URL: ${REDIS_URL:-}`, sem senha (o `BROKER` vazio vale o padrão), e o arquivo do broker, quando lido, sobrescreve essas chaves. Nenhum arquivo de broker é lido, então nenhuma senha de broker é cobrada.
- **Desvio aceito: arquivo por broker no lugar de profile.** O [Deploy](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185) punha os dois brokers no `compose.yml`, cada um num profile do Compose. Mas o Compose interpola o arquivo inteiro antes de aplicar os profiles, e um `${VAR:?}` de um serviço desligado também barra o `up`. Com profile, quem usa um broker teria de preencher a senha do outro. Com um arquivo por broker, o arquivo do outro não é lido. Sai o `COMPOSE_PROFILES`.
- **Serviço `redis`**:
  - imagem `redis:8.4` ou mais nova, fixada por minor. O `XREADGROUP … CLAIM` pede a 8.4 e o `XACKDEL`, a 8.2;
  - `command: redis-server --appendonly yes --appendfsync always --maxmemory-policy noeviction --requirepass ${REDIS_PASSWORD:?}`;
  - healthcheck `redis-cli ping`, com a senha em `REDISCLI_AUTH` no ambiente do serviço, fora da linha de comando;
  - volume nomeado `redis-data` em `/data`;
  - publicado em `"${BROKER_BIND:-127.0.0.1}:${BROKER_PORT:-6379}:6379"`: a porta do host segue o `BROKER_PORT`, como a do AMQP, com padrão 6379. **Decisão do fechamento do épico**, sem variável nova: o `BROKER_PORT` é a porta do broker escolhido, e o `.env.example` o traz vazio, que vale 5672 no RabbitMQ e 6379 no Redis. Assim dois `make up` com `BROKER=redis` (worktrees paralelos) também sobem lado a lado;
  - `logging` pela mesma âncora dos outros serviços. Âncora YAML não atravessa arquivos, então cada arquivo de broker repete o bloco de `logging`.
- **Desvio do ticket 1: `depends_on` no arquivo do broker.** O plano dizia que `api` e `worker` continuavam sem `depends_on` do broker, mas o `compose.yml` já tinha o `depends_on` dos dois no `rabbitmq` `healthy`, com `required: false` para o RabbitMQ gerenciado. Esse `depends_on` vai junto com o serviço para o arquivo de cada broker, sem `required: false`. O broker gerenciado não lê arquivo de broker, então `api` e `worker` não dependem dele, e o `restart: unless-stopped` cobre o broker fora no boot.
- **`Makefile`**: lê o `BROKER` do `.env` (padrão `rabbitmq`) e passa os arquivos com `-f`, que vence o `COMPOSE_FILE`: `compose.yml`, `compose.<BROKER>.yml`, `compose.dev.yml` e, se existir, `compose.<BROKER>.dev.yml`. Exporta `REDIS_PASSWORD` com padrão `app` quando o `.env` não a define, como já faz com as outras senhas. `BROKER=redis make up` troca o broker pelo shell, para o CI e o bench.
- **`compose.dev.yml`**: perde o management, que vai para o `compose.rabbitmq.dev.yml`. O Redis já sai no localhost pelo `BROKER_BIND` e pelo `BROKER_PORT`, então não tem arquivo de dev.

## Streams e chaves

Os nomes derivam de `MESSAGES_QUEUE`, sem env var nova:

| Chave | Tipo | O quê |
|---|---|---|
| `<MESSAGES_QUEUE>` | stream | a fila normal (`domain.QueueDefault`) |
| `<MESSAGES_QUEUE>.bulk` | stream | a fila `bulk` (`domain.QueueBulk`) |
| `<MESSAGES_QUEUE>.dead` | stream | a dead-letter única, sem consumer group |
| `<MESSAGES_QUEUE>.delayed` | sorted set | o atraso das mensagens da fila normal |
| `<MESSAGES_QUEUE>.bulk.delayed` | sorted set | o atraso das mensagens da `bulk` |

- **Entrada de fila**: um campo só, `body`, com o JSON da mensagem. É o contrato de quem publica direto: `XADD messages * body '<json>'`. Uma entrada sem `body` chega ao handler com o corpo vazio e vai para a dead-letter com `malformed`. Os outros campos são ignorados.
- **Entrada da `.dead`**: `body` e `reason`, com o valor do enum de [`direct-message`](direct-message.md#motivos-de-dead-letter). O campo `reason` faz o papel do header `x-dispatcher-reason`, como decidido em [Garantias de entrega](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529).
- **Consumer group**: `dispatcher`, constante do adapter, o mesmo nos dois streams.
- **Sem Cluster**: um Redis de um nó, como o RabbitMQ de um nó do Compose. As chaves não levam hash tag, e os comandos que tocam duas chaves (`MULTI`, Lua) contam com isso. `// ponytail: Redis de um nó; hash tag {<MESSAGES_QUEUE>} nas chaves se o Cluster entrar.`

## Topologia

A função de topologia do adapter, chamada por `serve` e `work` ao subir, como a do RabbitMQ:
- roda `XGROUP CREATE <stream> dispatcher 0 MKSTREAM` para a fila normal e para a `bulk`, ignorando o erro `BUSYGROUP` de um grupo que já existe;
- o ID inicial é `0`, então mensagens publicadas antes da criação do grupo também são lidas;
- a `.dead` nasce no primeiro `XADD`, e os sorted sets nascem no primeiro `ZADD`.

Um stream ou grupo apagado com o `work` no ar faz a leitura falhar com `NOGROUP`, e o `work` sai e sobe de novo pela [conexão perdida](#conexão-perdida), redeclarando tudo.

## Port `Publisher`

A assinatura de [`flows`](flows.md#port-publisher) não muda: `Publish(ctx, queue, body)`.

- **`XADD <stream> NOMKSTREAM * body <json>`**. Com `NOMKSTREAM`, um stream que não existe devolve nil, e o adapter devolve erro. É o equivalente do `mandatory` do RabbitMQ.
- **Confirmação**: com `appendfsync always`, o Redis só responde ao `XADD` depois do fsync do AOF. A resposta é o publisher confirm. O timeout é o mesmo do RabbitMQ: 5 s pelo `ctx`. O cliente liga o `ContextTimeoutEnabled` do go-redis, para que o prazo do `ctx` valha no publish e no `Ping` do `/health` (o 1 s dele). O go-redis aplica o menor entre o prazo do `ctx` e o `ReadTimeout`, de 5 s por padrão na v9.24, e o teste de integração prova que um publish que espera 3,5 s ainda recebe a confirmação.
- **`Ping(ctx) error`** no tipo concreto, fora do port, como o do RabbitMQ em [`telemetry`](telemetry.md#health): um `PING`. O pool do go-redis reabre a conexão sozinho, então o health não tem caminho de reabrir.
- Os chamadores não mudam: a API publica Direct messages, Events e `delivery_report`, e o worker publica os `flow_batch`.

## Port `Consumer`

A assinatura não muda, e o handler é o mesmo do RabbitMQ.

### Leitura

- **Uma goroutine por stream**, as duas em paralelo, como os dois canais do RabbitMQ em [`flows`](flows.md#port-consumer).
- Cada uma roda em laço `XREADGROUP GROUP dispatcher <consumer> COUNT <livres> BLOCK 5000 CLAIM <claimMinIdle> STREAMS <stream> >`, em que `<livres>` é o que falta para o **`prefetch`** de 400 handlers em andamento naquele stream. O `prefetch` é a mesma constante do RabbitMQ, calibrada no S1. Sem vaga, a goroutine espera um handler terminar antes de ler.
- O `CLAIM` é do [reclaim](#reclaim-e-poison).
- Cada entrada vira um handler numa goroutine, com o `body` da entrada.
- **Nome do consumer**: o `os.Hostname()`, que no Compose é o id do container. Ele é estável num restart e muda quando o container é recriado. O reclaim não depende dele.

### Desfechos

Os desfechos de [`delivery-guarantees`](delivery-guarantees.md#port-consumer), aplicados assim:

| Desfecho | Redis |
|---|---|
| `ack` | `XACKDEL <stream> dispatcher IDS 1 <id>` |
| `retry(attempt, n)` | `MULTI`: `ZADD <stream>.delayed <agora + atraso(n)> <body>` + `XACKDEL`, com atraso(n) = `min(RetryMinDelay × n, RetryMaxDelay)` |
| `retry(rate_limit)` | o mesmo `MULTI`, com atraso `RetryMinDelay` |
| `retry(postgres)` | o mesmo `MULTI`, com atraso `RetryMinDelay`, e a [pausa](#pausa-e-sigterm) |
| `requeue` (sobra do SIGTERM e falha ao publicar um lote) | o mesmo `MULTI`, com atraso `RetryMinDelay` |
| `dead_letter(reason)` | `MULTI`: `XADD <MESSAGES_QUEUE>.dead * body <body> reason <reason>` + `XACKDEL` |

- **Atômico**: o `MULTI`/`EXEC` move a mensagem e a tira do stream de uma vez. Um crash antes do `EXEC` deixa a mensagem no PEL, para o reclaim.
- **`XACKDEL` em vez de trim**: o ack já apaga a entrada, então o stream só guarda o que não foi lido ou está em mãos, e quem publica direto não precisa fazer trim. **Desvio**: [Garantias de entrega](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529) citava trim `ACKED`. O objetivo era não apagar o que ainda não teve ack, e o `XACKDEL` cumpre isso sem um `MAXLEN` para calibrar. Com um consumer group só, apagar no ack não perde nada.
- **O atraso sai de `n`**, como previsto em [`delivery-guarantees`](delivery-guarantees.md#port-consumer): 2, 4, …, 14 min para uma Delivery sozinha, o linear da resolução, e o mesmo do RabbitMQ.
- **Fixado: toda outra devolução espera exatamente `RetryMinDelay`**, 2 min. É o piso que o RabbitMQ impõe a todo `nack` sob `x-delayed-retry-type: all` ([`delivery-guarantees`](delivery-guarantees.md#delayed-retry-no-rabbitmq-43)), com a mesma razão: o adiamento por rate limit não gira em laço quente. Diferente do RabbitMQ, um adiamento depois de um retry não espera mais que o mínimo, porque o Redis não tem `delivery-count` por mensagem. O README cita a diferença.
- **Volta para o stream de onde veio**: cada stream tem o seu sorted set, então a chave guarda a origem, como pede o [Agendamento](https://github.com/felipemaejima/message-dispatcher/issues/23#issuecomment-8126897641). A dead-letter é uma só.
- **Membro do sorted set é o `body`**, inteiro. Um `flow_batch` não tem teto de 1 MiB, e o mover move até 100 por script. `// ponytail: body inteiro no sorted set e 100 por script; menos por script se um lote grande travar o Redis.` Dois corpos iguais no atraso ao mesmo tempo viram um só. Corpo igual é a mesma Publication (`project`, `id`, `occurred_at`), ou o mesmo lote, e uma volta já refaz tudo o que não está final. Então a cópia que some não faz falta.
- **Não gasta o limite de poison**: a mensagem que volta pelo sorted set é uma entrada nova no stream, com o contador de entregas zerado. O adiamento, a pausa e o retry nunca a aproximam do [limite de entregas](#reclaim-e-poison). Isso cumpre a regra do [ADR 0004](../adr/0004-application-owned-retry.md) de que o adiamento e a pane de Postgres não gastam o `delivery-limit`.
- O `retry(attempt, n)` no RabbitMQ decide entre `reject` e `nack` pelo `x-delivery-count`. No Redis não há essa escolha: todo retry é um `ZADD`.

### Mover do atraso

- Cada `work` roda, a cada **1 s**, um script Lua por sorted set. O script pega até 100 membros com score ≤ agora (`ZRANGE … BYSCORE LIMIT 0 100`), faz `XADD <stream> * body <membro>` e `ZREM` de cada um, e devolve quantos moveu. O laço repete enquanto o script devolver 100.
- O script é atômico, então N réplicas rodando o mover ao mesmo tempo nunca movem o mesmo membro duas vezes.
- O `XADD` do mover é sem `NOMKSTREAM`: um stream apagado é recriado, para que o membro nunca saia do sorted set sem chegar a um stream.
- O mover roda também durante a pausa por Postgres: ele só move entre chaves do Redis. Para no SIGTERM.
- Um script que falha é tentado de novo no tick seguinte, e cada falha loga `warn` `delayed messages not moved`, com `queue` e `error`, salvo quando o SIGTERM a causou: um mover que falha sempre não fica mudo enquanto o sorted set cresce.
- "Agora" é o relógio do `work`, em milissegundos, o mesmo usado no `ZADD`. Uma diferença de segundos entre réplicas não pesa diante de atrasos de minutos.
- Sem `work` no ar, nada volta do atraso, como no RabbitMQ sem consumidor.

### Pausa e SIGTERM

Como no RabbitMQ, em [`delivery-guarantees`](delivery-guarantees.md#pausa-por-pane-de-postgres) e em [`flows`](flows.md#port-consumer):
- **`retry(postgres)`** em qualquer stream para a leitura dos dois. Os handlers em andamento terminam, e o `Consume` retorna `ports.ErrConsumerPaused` depois do último desfecho aplicado.
- **SIGTERM**: para a leitura dos dois streams, espera os handlers, aplica a sobra como `requeue` e só então retorna.
- **Consumer apagado na saída**: quando o `Consume` retorna sem erro, todos os desfechos foram aplicados e o PEL do consumer está vazio. O adapter roda `XGROUP DELCONSUMER` nos dois streams. Um consumer que cai sem sair limpo fica no grupo, vazio depois do reclaim. `// ponytail: consumer de réplica que caiu fica no grupo; DELCONSUMER dos ociosos se o XINFO CONSUMERS crescer.`

### Conexão perdida

Um erro do Redis na leitura, no heartbeat ou ao aplicar um desfecho faz o adapter parar de ler, esperar os handlers e retornar o erro. O `work` loga `error` e sai com 1, e o Compose o sobe de novo, como na conexão perdida do RabbitMQ em [`direct-message`](direct-message.md#topologia). As mensagens sem desfecho aplicado ficam no PEL, e o reclaim as entrega de novo.

## Reclaim e poison

O Redis não reentrega sozinho a mensagem de um consumer que caiu: ela fica no PEL até alguém fazer claim ([pesquisa](https://github.com/felipemaejima/message-dispatcher/blob/research/redis-streams-vs-rabbitmq/docs/research/redis-streams-vs-rabbitmq.md#reclaim-de-órfãs)).

- **Heartbeat**: a cada **20 s**, o adapter roda `XCLAIM <stream> dispatcher <consumer> 0 <ids> JUSTID` com os ids que tem em mãos em cada stream. O `JUSTID` zera o tempo ocioso da entrada sem mexer no contador de entregas.
- **Claim na leitura**: o `XREADGROUP` leva `CLAIM <claimMinIdle>`, com **`claimMinIdle` de 60 s**. Ele entrega primeiro as entradas de qualquer consumer do grupo ociosas há 60 s ou mais, depois as novas. Uma entrada só fica ociosa tanto tempo se o seu consumer parou de mandar heartbeat, ou seja, se caiu.
- **Sem teto de duração do handler**: o heartbeat mantém a mensagem com quem está trabalhando nela, por mais que uma Publication grande num Channel lento demore. Um handler que fica 60 s sem heartbeat, travado ou sem rede, pode ter a mensagem tomada por outra réplica e ser processado duas vezes. É a janela de duplicata aceita no [ADR 0004](../adr/0004-application-owned-retry.md).
- **Limite de entregas**: a reply do `CLAIM` traz quantas vezes a entrada já foi entregue antes, 0 numa entrada nova. Acima de **20**, o adapter manda a entrada para a `.dead` com `reason` `delivery_limit`, sem chamar o handler. O 20 é constante do adapter, o mesmo valor do `x-delivery-limit` do RabbitMQ. Como só um crash ou uma conexão perdida fazem o contador subir (ver [Desfechos](#desfechos)), só um poison que derruba o worker 20 vezes chega lá.
- **Desvio: `delivery_limit` entra no enum de motivos de dead-letter** de [`direct-message`](direct-message.md#motivos-de-dead-letter), em `internal/domain`. É a única mudança no core. No RabbitMQ, o poison é dead-letterado pelo broker, com `x-death` `delivery_limit`, e não passa pelo enum. No Redis, quem decide é o adapter, e a métrica pede um `reason` do enum fechado ([`telemetry`](telemetry.md#consumer)). O valor nunca vira linha da tabela `rejected_publications`, porque o adapter não lê o corpo nem sabe o `project`, como o poison do RabbitMQ.
- **Fixado: heartbeat e claim, não nome estável**. A pesquisa sugeria um nome de consumer estável por réplica, para que um restart lesse o próprio PEL. Mas o `--scale worker=N` do Compose não dá nome estável. Além disso, a leitura do próprio PEL (ID `0`) não devolve o contador no go-redis, que só o preenche com `CLAIM`. Com o heartbeat, qualquer réplica recupera a mensagem em cerca de 60 s, e o contador sai da mesma reply.

## O que muda entre os brokers

O README traz esta lista, para quem escolhe o broker:
- **Durabilidade**: com `appendfsync always`, o `XADD` só responde depois do fsync, como o confirm da quorum queue. A replicação do Redis é assíncrona e fica fora do v2.
- **Backlog em memória**: o Redis guarda na RAM todo stream e sorted set, e o AOF é uma cópia em disco. Com `noeviction` e sem `maxmemory`, o backlog cresce até a memória do host. O `data` repetido em cada lote de um Group de 1M, que pode dar cerca de 1 GB ([`flows`](flows.md#flow_batch)), vai inteiro para a RAM. `// ponytail: sem maxmemory; maxmemory e 503 no publish se o backlog do Redis encostar na memória do host.`
- **Atraso**: todo `nack` espera 2 min nos dois brokers. No Redis, um adiamento depois de um retry não espera mais que isso.
- **Crash**: o RabbitMQ devolve a mensagem quando a conexão fecha. O Redis a devolve em cerca de 60 s, pelo reclaim.
- **Poison**: o RabbitMQ conta retries e quedas no `delivery-count`. O Redis conta só quedas.

## Telemetria

- **Métricas**: `dispatcher_consumer_outcomes_total` e `dispatcher_rejected_publications_total`, com os mesmos rótulos (`outcome`, `reason`, `queue`), medidas no adapter Redis **depois do `EXEC`**, com as regras de [`telemetry`](telemetry.md#consumer). Um desfecho cujo `EXEC` falha não conta, e o `work` sai.
- **Poison contado direto**: o `dead_letter` com `delivery_limit` conta `outcome` `dead_letter` e `rejected_publications_total{reason="delivery_limit"}`. Esse é o sinal de poison no Redis, sem exporter.
- **`/health`**: o `broker` do `serve` chama o `Ping` do `Publisher` Redis. O `consumer` do `work` só fica ativo com os dois streams lidos, como no RabbitMQ.
- **Backlog fora do app**: o README aponta o [`redis_exporter`](https://github.com/oliver006/redis_exporter), com `--check-streams` para os dois streams, e as leituras à mão: `XINFO GROUPS <stream>` (`lag` e `pending`) e `ZCARD <stream>.delayed`. O exporter não entra no Compose, porque o Prometheus implantado está fora do v2.
- **Log**: o poison loga `warn` com `reason` e `queue`, sem `project` nem `id`, que o adapter não lê. A conexão perdida loga `error`. O resto, inclusive a dead-letter decidida pelo handler, é o log de [`telemetry`](telemetry.md#log).

## Fatos confirmados

Conferidos num `redis:8.4.10`, com `appendonly yes` e `appendfsync always`:
- `XADD … NOMKSTREAM` num stream inexistente devolve nil;
- a reply do `XREADGROUP … CLAIM` traz, por entrada, o tempo ocioso e o número de entregas anteriores, 0 numa entrada nova. O contador no PEL soma 1 a cada entrega, inclusive no claim de uma entrada de outro consumer;
- `XCLAIM … JUSTID` zera o tempo ocioso e não muda o contador;
- ler o próprio PEL com ID `0` também soma 1 no contador;
- `XACKDEL … IDS` apaga a entrada (`XLEN` 0, PEL vazio);
- `MULTI` com `ZADD` e `XACKDEL` aplica os dois, e o script do mover move do sorted set para o stream.

E num Docker Compose v5.6:
- um `${VAR:?}` de um serviço fora dos profiles ativos falha o `config`, e por isso o broker vai em arquivo próprio, não em profile;
- com `BROKER=redis` e `COMPOSE_FILE=compose.yml:compose.${BROKER}.yml` no `.env`, o `config` carrega só o `compose.redis.yml` e não cobra a `RABBITMQ_PASSWORD`. Um `BROKER=rabbitmq` no shell vence o do `.env` e troca o arquivo;
- `${REDIS_URL:-redis://:${REDIS_PASSWORD:?}@redis:6379/0}` monta a URL com a senha, aceita a `REDIS_URL` do ambiente sem pedir a senha e, sem as duas, falha o `config`.

E no go-redis v9.24, no ticket 3: o contador vem em `XMessage.DeliveredCount`, preenchido só quando a entrada da reply traz os quatro elementos, o que só o `CLAIM` faz, como dizia a [pesquisa](https://github.com/felipemaejima/message-dispatcher/blob/research/redis-streams-vs-rabbitmq/docs/research/redis-streams-vs-rabbitmq.md#clientes-go). O teste de integração prova a fronteira: com 20 entregas anteriores a entrada chega ao handler, e com 21 vai para a `.dead`.

## CI

- **Job `integration`**: roda duas vezes o `make up` e o `make test-integration`, uma com `BROKER=rabbitmq` e outra com `BROKER=redis`, em sequência no mesmo job, com um `make down-v` entre as duas: o check exigido na `main` se chama `integration`, e uma matriz o trocaria por um nome por broker. Os testes de integração de cada adapter pulam sem a URL do seu broker (`RABBITMQ_BROKER_URL`, `REDIS_URL`), como o do Resend sem `RESEND_API_KEY`, e o job passa a URL de cada rodada. Os testes ponta a ponta rodam nas duas (a Direct message de `direct-message`, o Event de `flows` e o webhook de `delivery-reports`). Assim, a troca no `cmd/main.go` também tem teste.
- O job `check` não muda.

## `.env.example`

| Variável | Uso |
|---|---|
| `BROKER` | `rabbitmq` (padrão) ou `redis`, a única escolha de quem opera |
| `COMPOSE_FILE` | `compose.yml:compose.${BROKER}.yml`, pronta, para o Compose carregar só o arquivo do broker escolhido. O comentário diz para não mexer, salvo com broker gerenciado |
| `REDIS_PASSWORD` | senha do Redis, vazia no exemplo, cobrada só com `BROKER=redis` |
| `REDIS_URL` | opcional: sobrescreve a URL que o `compose.yml` monta, para um Redis gerenciado |

O comentário de `BROKER_BIND` passa a citar o 6379, o `BROKER_PORT` fica vazio, com o comentário dizendo que vazio vale 5672 no RabbitMQ e 6379 no Redis ([Compose](#compose)), e o de `MESSAGES_QUEUE` cita as chaves `.delayed` do Redis.

## Para o S1 no Redis

O [S1 no Redis de `benchmark`](benchmark.md#s1-no-redis-ticket-8) deixa para esta spec a env var que troca o broker. Hoje o `make bench` recusa `BROKER=redis` e sai com 2 (o [desvio do ticket 1](#fatias)); o que segue é o que o [ticket 8 de `benchmark`](benchmark.md#s1-no-redis-ticket-8) entrega:
- `BROKER=redis make bench S=…`, que empilha o `compose.redis.yml` no lugar do `compose.rabbitmq.yml`, como o `make up` já faz;
- a pré-carga do k6 faz `XADD messages * body <json>` pelo `sendCommand`;
- a profundidade é `lag` + `pending` de `XINFO GROUPS messages`, mais o `ZCARD messages.delayed`, que no S1 fica em 0.

## Docs que mudam junto

- **`README.md`**:
  - ticket 1: como escolher o broker (só o `BROKER`, com o `COMPOSE_FILE` pronto), os arquivos por broker, o broker gerenciado, e como publicar direto no Redis (`XADD` com o campo `body`, `redis-cli` com `REDISCLI_AUTH`);
  - ticket 2: o [O que muda entre os brokers](#o-que-muda-entre-os-brokers); a `.dead` do Redis (inspecionar com `XRANGE`, apagar com `XDEL`); o backlog pelo `redis_exporter` e pelo `XINFO GROUPS`; e a seção "Novo consumer", que tira o Redis Streams da lista de futuros;
  - ticket 3: o reclaim em cerca de 60 s e o poison com `delivery_limit`.
- **`docs/specs/foundation.md`**:
  - ticket 1: o `compose.yml` sem broker, o `rabbitmq` no `compose.rabbitmq.yml` com a `RABBITMQ_BROKER_URL` montada, o management no `compose.rabbitmq.dev.yml`, o critério de aceite do `config` lendo também o arquivo do broker; o `Makefile` escolhendo os arquivos pelo `BROKER` e exportando `REDIS_PASSWORD`; o 6379 no `BROKER_BIND`; a tabela do `.env.example`; e da linha de `redis-broker` de "Fora desta spec" sai o que o ticket entrega;
  - ticket 2: o Redis no job `integration`, e sai a linha de `redis-broker` de "Fora desta spec".
- **`docs/specs/direct-message.md`**:
  - ticket 1: em "Port `Publisher`", a segunda implementação aponta para cá, e `RABBITMQ_BROKER_URL` fica obrigatória só com `BROKER=rabbitmq`;
  - ticket 3: "Motivos de dead-letter" ganha `delivery_limit`, e sai a linha de `redis-broker` de "Fora desta spec".
- **`docs/specs/delivery-guarantees.md`** (ticket 2): "`n` é neutro de broker" aponta para os [Desfechos](#desfechos), e sai a linha de `redis-broker` de "Fora desta spec".
- **`docs/specs/flows.md`** (ticket 2): sai a linha de `redis-broker` de "Fora desta spec".
- **`docs/specs/delivery-reports.md`** (ticket 2): sai a linha de `redis-broker` de "Fora desta spec".
- **`docs/specs/telemetry.md`**:
  - ticket 1: o `broker` do `/health` cita o `Ping` do Redis;
  - ticket 3: "Poison" ganha o caso do Redis, contado direto com `delivery_limit`; a lista de `reason` ganha o valor; e sai a linha de `redis-broker` de "Fora desta spec".
- **`docs/specs/benchmark.md`**:
  - ticket 1: o `make bench` empilha o arquivo do broker pelo `BROKER`, como o `make up`, e exporta também `REDIS_PASSWORD`;
  - ticket 2: o S1 no Redis aponta para [Para o S1 no Redis](#para-o-s1-no-redis), e sai a linha de `redis-broker` de "Constantes e atalhos".
- **`.env.example`**: como acima.

Sem mudança no `GLOSSARY.md`, nos ADRs, no `payload.json` nem no OpenAPI. Não há termo novo. O [ADR 0004](../adr/0004-application-owned-retry.md) já diz que o atraso no Redis é um sorted set e que a mensagem volta para a fila de onde veio. O envelope não muda.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| O S1 no Redis: o spike do `XADD` no k6, a medida e o relatório | `benchmark` |

Fora do v2: Redis Cluster, réplica e Sentinel; `maxmemory` com recusa de publish; o `redis_exporter` e o Prometheus implantados; `XNACK` (8.8+, fora do Redis Software e do Cloud); `DELCONSUMER` dos consumers ociosos; prioridade e TTL por mensagem. Cada um volta só se o uso pedir.

## Critérios de aceite

- No `make up` com `BROKER=redis`, só o Redis sobe como broker. Uma Direct message por um Channel `fake` termina `sent`, e `XLEN messages` volta a 0.
- Com `BROKER=redis`, uma mensagem v1 publicada por `XADD messages * body '<v1>'` cai na `messages.dead` com `reason` `unsupported_version`, e o worker segue consumindo.
- Com o `.env.example` e `BROKER=redis`, `docker compose config` lista o `redis` e não o `rabbitmq`, recusa sem `REDIS_PASSWORD` e não cobra a `RABBITMQ_PASSWORD`. Com `BROKER=rabbitmq`, o inverso. Com as variáveis definidas, publica o 6379 só em `127.0.0.1`.
- `BROKER=kafka` faz `serve` e `work` não subirem. `BROKER=redis` sem `REDIS_URL` lista a variável que falta.
- Fora o motivo `delivery_limit` no enum de `internal/domain`, nada em `internal/domain`, `internal/application` nem `internal/ports` muda. O adapter só usa o go-redis dentro de `internal/providers/brokers/redis/`.
- O teste de integração do adapter Redis, com atrasos, `claimMinIdle` e heartbeat curtos passados ao construtor, prova:
  - que publicar num stream inexistente volta erro, e que `QueueDefault` e `QueueBulk` vão para os streams certos;
  - que `serve` e `work` declaram os dois grupos de forma idempotente, e que uma entrada publicada antes do grupo é lida;
  - que o `ack` deixa o stream vazio e o PEL vazio;
  - que o `retry(attempt, 3)` espera 3 × o atraso mínimo e volta para o stream de origem, inclusive na `bulk`, e que `retry(rate_limit)`, `retry(postgres)` e `requeue` esperam o mínimo;
  - que o `dead_letter` chega à `.dead` com `body` e `reason`, e sai do stream;
  - que dois movers ao mesmo tempo entregam cada membro uma vez só;
  - que o `retry(postgres)` num stream para a leitura dos dois e devolve `ErrConsumerPaused`, e que o SIGTERM aplica a sobra como `requeue` e apaga o consumer;
  - (ticket 3) que uma entrada lida por um consumer que parou é entregue a outro depois do `claimMinIdle`, que o heartbeat impede esse claim enquanto o handler roda, e que uma entrada com mais de 20 entregas vai para a `.dead` com `delivery_limit` sem chamar o handler e conta na métrica;
  - que uma entrada sem `body` vai para a dead-letter com `malformed`.
- O job `integration` roda os testes dos dois adapters e os testes ponta a ponta com `BROKER=redis`.
- `make ci` passa.
