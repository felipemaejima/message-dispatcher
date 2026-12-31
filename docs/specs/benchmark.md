# Spec: benchmark

Status: implementada (o registro do S8 está pendente; S3/S4, S10 e S1 no Redis chegam com os tickets 6–8)

Sétima das 12 specs do v2, depois de [`delivery-guarantees`](delivery-guarantees.md) e [`telemetry`](telemetry.md). Ela entrega o jeito reproduzível de medir o pipeline e a régua que decide se ele aguenta:
- o overlay `bench/compose.bench.yml`, os scripts do k6 e o `make bench`, num projeto Compose à parte;
- o gate: 1.000 Deliveries `sent`/s por réplica de `work`, medido no S2 depois de calibrado o `prefetch` no S1;
- os cenários de relatório S1 a S10 e o S1 no Redis, cada um ligado à constante ou ao atalho `ponytail:` que ele pode mudar;
- o registro em `docs/benchmarks/` da rodada que muda uma decisão.

O gate roda antes de Recipients, Templates e Flows. Se ele acusar o Postgres, o plano B do histórico é decidido antes de construir Flows sobre o worker ([Fatiamento final](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248)).

Quem usa: quem mantém o projeto, que decide pelas regras daqui se uma constante muda e se a `v2.0.0` pode sair, e quem contribui, que reproduz os números na própria máquina. Nada daqui roda no CI, salvo os testes dos scripts do `bench/` (`bench/*_test.sh`, só bash e awk), que o `make test` roda.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Publication**, **Direct message**, **Delivery**, **Attempt**, **Channel**, **Provider**, **Project**, **Event**, **Flow**, **Group**, **Delivery report**). Nenhum termo novo. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Plano de benchmark e metas de escala](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791), que fixa o método, os cenários e as regras de decisão;
- [Metodologia e ferramentas de benchmark para pipeline fila → envio](https://github.com/felipemaejima/message-dispatcher/issues/7), com a [pesquisa](https://github.com/felipemaejima/message-dispatcher/blob/research/benchmark-pipeline/docs/research/benchmark-pipeline.md);
- [Execução de Flow e fan-out de grupos grandes](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248) e [Agendamento e prioridade de envios](https://github.com/felipemaejima/message-dispatcher/issues/23#issuecomment-8126897641), para o S3, o S4 e o head-of-line da fila `bulk`;
- [Modelo do histórico e auditoria](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380), com o [ADR 0005](../adr/0005-outcome-history.md), para o S8 e o S9;
- [Garantias de entrega: retry, DLQ, idempotência e falha parcial](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529), para o S6 e o S7;
- [Status de entrega vindo dos Providers (webhooks)](https://github.com/felipemaejima/message-dispatcher/issues/22#issuecomment-8126285074), para o S10;
- [Topologia: API e worker juntos ou separados, e framework](https://github.com/felipemaejima/message-dispatcher/issues/11), para o plano B;
- [Kubernetes para dev e prod sem instalação no host](https://github.com/felipemaejima/message-dispatcher/issues/9) e [CI de pull request](https://github.com/felipemaejima/message-dispatcher/issues/26#issuecomment-8127708613), para o ambiente;
- as resoluções de [`channels`](https://github.com/felipemaejima/message-dispatcher/issues/30#issuecomment-8128800807), [`direct-message`](https://github.com/felipemaejima/message-dispatcher/issues/31#issuecomment-8129179492), [`delivery-guarantees`](https://github.com/felipemaejima/message-dispatcher/issues/32#issuecomment-8129825673) e [`telemetry`](https://github.com/felipemaejima/message-dispatcher/issues/33#issuecomment-8130072968).

## Tickets

Oito fatias. A primeira é a base. A segunda é o gate, e só ela bloqueia os épicos de `recipients-groups` e `templates`. A terceira, a quarta e a quinta dependem da segunda, porque usam o `prefetch` calibrado e o teto do S1, e são independentes entre si. As três últimas nasceram bloqueadas pelos épicos das áreas que medem, `flows`, `delivery-reports` e `redis-broker`, todos já na `main`:
1. **Harness e S1**: o overlay, o `bench/run.sh`, o `make bench`, a biblioteca de setup do k6, a pré-carga, o `report.sql`, as amostras, `bench/results/` e as docs. O S1 no perfil de referência.
2. **Calibração do `prefetch` e gate**: a varredura do `prefetch` no S1, os payloads de 1 KB, 64 KB e 1 MiB, o S2 com o veredito do gate, a curva a 50/70/90% do teto e os dois registros.
3. **Escala**: o S1 com 1, 2 e 4 réplicas.
4. **S5, S6 e S7**: n Channels e a calibração do semáforo, o custo do retry e a chegada acima do rate limit.
5. **S8 e S9**: o Postgres sob carga longa e as contagens de uma Publication de 2M Deliveries.
6. **S3 e S4**: Event → Flow, Group grande, tamanho do lote e head-of-line da `bulk`.
7. **S10**: envios e Delivery reports juntos.
8. **S1 no Redis**: o S1 com `BROKER=redis`, comparado ao S1 no RabbitMQ.

A tag `v2.0.0` só sai com o relatório completo: um registro em `docs/benchmarks/` para cada um dos oito tickets.

## Perfil de referência

Todo resultado cita estas condições, e cada uma tem padrão no `make bench`:
- réplica `work` com **2 vCPU e 1 GiB** (`WORKER_CPUS`, `WORKER_MEMORY`), em `WORKERS` réplicas (padrão 1);
- `api`, Postgres, RabbitMQ e k6 sem limite, mas medidos;
- Channel `fake` com `latency_ms` 100, `jitter_ms` 50 e `error_rate` 0;
- Channel sem `rate_limit` (ilimitado);
- 1 Channel por Delivery;
- o `prefetch` e o semáforo por Channel com o valor da `main` no commit medido;
- `LOG_LEVEL` `info`: o log por Delivery é `debug` ([`telemetry`](telemetry.md#níveis)) e derrubaria a medida.

## Ambiente

Um único host Docker, na máquina de quem roda, via Compose. Sem Kubernetes e fora do CI.

### `bench/compose.bench.yml`

O `make bench` empilha `-f compose.yml -f compose.<BROKER>.yml -f compose.dev.yml`, o `-f compose.<BROKER>.dev.yml` se existir e `-f bench/compose.bench.yml`, com `-p dispatcher-bench`: os arquivos do broker, como o `make up` ([`redis-broker`](redis-broker.md#compose)), com o overlay de bench por último, para que o `!reset` limpe também o management. Ele exporta as mesmas variáveis padrão que o `make up` exporta (senhas `app`, inclusive a `REDIS_PASSWORD`, o `BROKER`, `DISPATCHER_VERSION` `dev`, a `CREDENTIALS_KEY` de dev). Com `BROKER=redis`, o `bench/run.sh` sai com 2 antes de subir o projeto, um desvio registrado em [`redis-broker`](redis-broker.md#fatias): o overlay, a pré-carga e as amostras falam com o RabbitMQ, e o Redis chega com o [S1 no Redis](#s1-no-redis-ticket-8). Do overlay de dev ele herda o build do fonte, as credenciais `app`/`app` e o `FAKE_PROVIDER_ENABLED=true`. O overlay de bench:
- **projeto à parte**: o `-p dispatcher-bench` dá rede e volumes próprios. O `down -v` entre rodadas nunca toca os dados do `make up`;
- **sem porta publicada**: `ports: !reset []` em todos os serviços. O k6 e o `psql` rodam dentro da rede, então o bench não colide com a stack de dev. O `!reset` exige Docker Compose 2.24 ou mais novo, e o README diz isso;
- **`worker`**: `cpus: ${WORKER_CPUS:-2}`, `mem_limit: ${WORKER_MEMORY:-1g}` e `LOG_LEVEL: info` em `environment`, que vence o `.env` de quem roda;
- **`api`**: `LOG_LEVEL: info`;
- **`api` e `worker`**: `RABBITMQ_BROKER_URL` fixada no `rabbitmq` do projeto. Um `.env` que aponta um RabbitMQ gerenciado não desvia o bench, porque a pré-carga e as amostras falam com o RabbitMQ do projeto;
- **`postgres`**: `command: ["postgres", "-c", "shared_preload_libraries=pg_stat_statements,auto_explain"]`. Os dois módulos vêm na imagem oficial. O `pg_stat_statements` dá o tempo e o WAL de cada instrução, e o `auto_explain` fica desligado até o S9 o ligar. O custo dele, de poucos por cento, entra na medida e é declarado no registro;
- **`k6`**: `grafana/k6:2.4.0`, no profile `bench`, com `./bench` montado só leitura em `/bench` e `./bench/results` em `/results`. Roda por `docker compose run --rm`, com o uid de quem chama, como o Go do `Makefile`, para os arquivos saírem com o seu usuário. Fala com `http://api:8080` e `http://rabbitmq:15672`.

### `make bench`

```
make bench S=s2 WORKERS=1 WORKER_CPUS=2 WORKER_MEMORY=1g RATE=1000 RUNS=3
```

Um alvo só, que chama `bench/run.sh`. `S` é obrigatório, e no S8 também o `RATE`. Os demais têm os padrões do perfil de referência ou do cenário ([Cenários](#cenários)): `WORKERS`, `WORKER_CPUS`, `WORKER_MEMORY`, `RUNS` (3), `RATE` (Deliveries/s, nos cenários de chegada), `PRELOAD` (Publications, nos de drenagem) e `PAYLOAD` (`1k`, `64k` ou `1m`). No S2, `RATE` tem padrão 1.000, e `WARMUP` e `PLATEAU` encurtam um smoke ([S2](#s2-o-gate)). O S5, o S6 e o S7 têm os padrões próprios de [S5, S6 e S7](#s5-s6-e-s7). No S8, `RATE` é obrigatório (90% da taxa do gate, 900) e `PLATEAU` tem padrão 3.900. `INDEXES` (`all`, o padrão, ou `pk`) apaga com `pk` os três índices secundários de `deliveries` depois do `migrate` ([S8](#s8-e-s9)). Sem `S`, ou com um valor desconhecido, imprime os cenários e sai com 2. Nos cenários que usam `RATE` (S2, S6, S7 e S8), ele é um inteiro positivo sem zero à esquerda, conferido antes de subir o projeto; outro valor sai com 2.

### Uma rodada

O `bench/run.sh` repete `RUNS` vezes, cada uma do zero:
1. `down -v` do projeto `dispatcher-bench` e `up -d --build --wait`. Nos cenários de drenagem, o `worker` sobe com `--scale worker=0`. Nos de chegada, com `WORKERS`.
2. `CREATE EXTENSION IF NOT EXISTS pg_stat_statements` e, se o cenário pede, a semente SQL.
3. A Instance key, por `docker compose run --rm migrate instance-key create` ([`tenancy`](tenancy.md#subcomando-instance-key)), que o script passa ao k6 por env var.
4. O script do k6 do cenário. O `setup()`, de `bench/k6/lib.js`, monta o cenário **pela API real**: Project `bench`, Project key `admin`, os Channels `fake` do cenário (com `address_label` `email`) e, a partir do ticket 6, Template, Flow e membros do Group. Os Channels de cada cenário ficam num mapa do `lib.js`, pelo `S` que o script recebe: nome, `settings` e `rate_limit`. Um cenário fora do mapa ganha o Channel `fake` do perfil de referência.
5. **Drenagem**: com a fila carregada, o script confere que ela tem as `PRELOAD` mensagens e sobe `--scale worker=$WORKERS`.
6. **Amostras**, a cada 10 s, do início da carga até a fila esvaziar: `docker stats --no-stream` de todos os containers do projeto e `rabbitmqctl list_queues name messages messages_ready messages_unacknowledged`, por `docker compose exec`.
7. Fila vazia e sem mensagem em voo (`messages` 0 na fila e na sua `.bulk` somadas, o que inclui as não confirmadas e as em espera do retry): o `report.sql` e as leituras finais. O S6 é a exceção: ele espera 30 s depois da chegada e não espera a fila ([S6](#s5-s6-e-s7)). A contagem do `rabbitmqctl` atrasa uns segundos, então a conferência das `PRELOAD` mensagens do passo 5 espera por ela, com limite de 5 min. A espera pela fila vazia tem teto de 2 h, que cobre o maior cenário (o S7 drena 120.000 Deliveries a 100/s, com voltas de pelo menos 2 min, em uns 20 min depois da chegada; o S8 a 900/s fica perto de 0; o S2 com o `worker` a 0,1 CPU levaria uns 45 min), e a espera do `DELETE` do S8 ([S8](#s8-e-s9)) também tem teto de 2 h. No teto, o script aborta com a mensagem do que esperava, e a saída derruba o projeto.
8. **Validade**: `docker inspect` de cada `worker` confere `HostConfig.NanoCpus` e `HostConfig.Memory` contra `WORKER_CPUS` e `WORKER_MEMORY`, logo depois de subir, e o script aborta se não baterem. No fim, um `worker` com `State.OOMKilled` ou `RestartCount` > 0 marca a rodada como inválida.

No fim, o script imprime uma tabela com os números de cada rodada e a mediana de cada número, e a grava em `summary.txt`. Vale a mediana, das rodadas válidas. No S1, as colunas são `run`, `valid`, `sent` (Deliveries `sent`), `drain_s` (da primeira à última conclusão) e `sent_per_s` (a vazão de drenagem). A mediana de cada coluna é a das rodadas válidas com o valor, sem os `-`, como nos outros cenários. Um aviso sai quando `sent` difere de `PRELOAD`, porque uma rodada cujas mensagens caem na dead-letter também esvazia a fila. Ao sair, por erro ou não, o script derruba o projeto com `down -v`.

### Pré-carga

Os cenários de drenagem (S1, S3, S5) carregam a fila pela **fila direta**, antes de existir worker, com `bench/k6/preload.js`:
- `shared-iterations` com `PRELOAD` iterações, 20 VUs e `maxDuration` de 2 h (o padrão do k6, 10 min, cortaria a pré-carga calado). Cada uma monta o envelope v2 inteiro, como faria quem publica direto ([`direct-message`](direct-message.md#publication-o-envelope-v2)): `version` 2, `type`, `project` `bench`, um UUID v4 novo em `id` (os 16 bytes do `randomBytes` de `k6/crypto`, sem import remoto), `occurred_at` de agora, `content` no tamanho de `PAYLOAD` e o `to` do cenário, com Addresses `email` inline;
- publica pelo endpoint de publish do management, `POST /api/exchanges/%2F/amq.default/publish`, com `routing_key` igual a `MESSAGES_QUEUE`, `delivery_mode` 2, e confere `{"routed": true}`. O endpoint existe no RabbitMQ 4.3 da stack (confirmado no 4.3.9, no smoke do ticket 1), então o fallback pela API não foi preciso. Um `check` que falha reprova o threshold `checks` e a rodada aborta;
- o endpoint não serve para publicar em alta vazão, e não precisa: a pré-carga não é medida.

**Desvio**: o [Plano de benchmark](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791) pré-carregava o S1 com o RabbitMQ PerfTest. O `--help` da imagem `pivotalrabbitmq/perf-test` só oferece corpo de arquivos fixos (`-B`), JSON aleatório de um pool (`--json-body`, `--body-count`) ou bytes de um tamanho (`-s`). Não há como pôr um `id` único em cada mensagem. Um corpo repetido tem o mesmo (`project`, `id`, `occurred_at`), e o worker o trata como reentrega: `ack` sem escrever nada. Um JSON aleatório cai na dead-letter. Nos dois casos, o S1 não mediria nada. O k6, que já é o gerador do S2, monta o envelope em JS, e o PerfTest sai do benchmark. Se o endpoint de publish não existir no RabbitMQ 4.3, o ticket 1 pré-carrega pela API com o `worker` em 0 réplicas e registra a troca.

## Medida

As fontes são as do [Plano de benchmark](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791): o histórico, o summary do k6, `docker stats`, `pg_stat_user_tables` e a profundidade da fila. Somam-se o `pg_stat_statements` e o `auto_explain`, nativos do Postgres. O `/metrics` de [`telemetry`](telemetry.md) não é fonte: os números do gate saem do histórico.

### O que o `report.sql` calcula

Roda por `docker compose exec -T postgres psql -X -U app -d app -v project=bench < bench/sql/report.sql`, sobre `attempts` do Project `bench` (junta com `deliveries` em `id` e `occurred_at`, porque `attempts` não tem `project`). Os números que vão para o `summary.txt` saem em linhas `chave=valor` (`drain_per_s=…`); o resto, em tabelas. Com 0% de erro, cada Delivery `sent` tem exatamente uma Attempt `succeeded`, então a tabela `attempts` basta. A conclusão de uma Attempt é `started_at + duration_ms`.
- **Vazão de drenagem**: as Attempts `succeeded`, ordenadas pela conclusão, sem os primeiros e os últimos 10% (o aquecimento e a cauda). Vazão = 80% de N ÷ o intervalo entre a primeira e a última restantes. O corte por contagem vale para qualquer `PRELOAD`.
- **Vazão de chegada**: as Attempts `succeeded` concluídas no patamar ÷ a duração do patamar. O patamar vai de `min(occurred_at)` + aquecimento até + aquecimento + duração, com os dois em segundos nas variáveis `warmup` e `duration` do `psql`. Sem `duration`, como no S1, que não tem patamar, a vazão de chegada e a latência não rodam.
- **Latência ponta a ponta**: `started_at + duration_ms − occurred_at` das Attempts `succeeded` cuja `occurred_at` cai no patamar, com p50, p95, p99 e p99.9 (`percentile_cont`). É a mesma definição do `delivery_latency_seconds` de [`telemetry`](telemetry.md#histórico).
- **Attempts/s** (`attempts_per_s`, junto com a vazão de chegada): as Attempts de qualquer resultado concluídas no patamar ÷ a duração dele. Com erro, passa da vazão `sent`.
- **Por minuto** (S7, com `-v per_minute=1`): uma linha `minute=<aaaa-mm-ddThh:mm> <n>` por minuto UTC de conclusão, com as Attempts `succeeded` concluídas nele.
- **Postgres**: as 15 instruções de maior `total_exec_time` do `pg_stat_statements`, com `calls`, `mean_exec_time` e `wal_bytes`, e `pg_stat_user_tables` das partições de `deliveries` e `attempts` com alguma escrita (`n_tup_ins`, `n_tup_upd`, `n_tup_hot_upd`, `n_dead_tup`, `autovacuum_count`). As instruções do `Record` dão o custo da escrita em lote da Attempt `sending` antes do envio.

### Resultados

- **Brutos** em `bench/results/<aaaammddThhmmssZ>-<cenário>/run-<n>/`, fora do git (`.gitignore`): `params.txt` (commit, sujo ou não, parâmetros, os valores de `prefetch` e semáforo, e `docker info` com CPUs, memória, sistema e kernel), o summary do k6 em JSON (`handleSummary`), no S2, no S6 e no S7 o `k6.txt`, no S7 o `minutes.txt`, `stats.csv`, `queue.csv`, `limits.txt` (o `docker inspect`) e a saída do `report.sql`. O `summary.txt` fica na pasta do cenário.
- **Registro**: `docs/benchmarks/<aaaa-mm-dd>-<cenário>.md`, só para a rodada que muda ou confirma uma decisão, à mão a partir do `summary.txt`. Leva o hardware (o modelo da CPU, escrito à mão, e o `docker info`), o commit, os parâmetros, a tabela de números, as rodadas inválidas e a leitura: qual regra o número aciona e o que muda. O primeiro resultado de cada ticket sempre gera um registro, porque é ele que confirma ou muda a constante.
- **Cenário de relatório sem regra própria**: o registro traz os números e a leitura. Mudar uma constante ou um atalho com base neles exige uma issue com o registro.

## Cenários

| # | Cenário | Forma e padrões | Mede | Gate? |
|---|---|---|---|---|
| S1 | Direct message, drenagem | pré-carga de 1 Recipient × 1 Channel; `PRELOAD` 300.000 × `WORKERS` | teto de Deliveries `sent`/s da réplica; custo do `Record` | ✅ ≥ 1.000/s |
| S2 | Direct message, chegada pela API | k6 `constant-arrival-rate`, 1 Recipient × 1 Channel; `RATE` 1.000; 2 min de aquecimento e 10 min de patamar | o [critério do gate](#critério-do-gate) | ✅ |
| S3 | Event → Flow, `to` de 1 a 10, sem Group | drenagem, pré-carga de Events | custo do salto extra do `flow_batch` contra o S1 | relatório |
| S4 | Event → Group de 100k (1M como relatório) | drenagem de um Event | vazão do fan-out; lote de 100/500/1.000/5.000; `data` de 1 KB/64 KB/1 MiB repetido por lote; head-of-line | relatório |
| S5 | Direct message, 1 Recipient × 3 Channels | drenagem, 3 Channels `fake`; `PRELOAD` 100.000 × `WORKERS` | teto em Deliveries/s com uma goroutine por Channel; calibração do semáforo | relatório |
| S6 | `fake` com 10% de erro | como o S2, com `error_rate` 0,1 e 8 min de aquecimento | custo do caminho de retry | relatório |
| S7 | chegada acima do rate limit | Channel com `rate_limit` 100; Publications de 100 Recipients a 2/s (200 Deliveries/s) por 10 min, depois a drenagem | profundidade da fila; custo das voltas por `nack`; ociosidade do bucket | relatório |
| S8 | Postgres sob carga longa | como o S2, a 90% da taxa do gate (900/s), com `Idempotency-Key`, 65 min de patamar | tuplas mortas e HOT; WAL e tamanho dos índices; custo dos índices; o `DELETE` das chaves vencidas | relatório |
| S9 | Publication com 2M Deliveries | semente SQL | latência e plano das contagens de `GET /v1/publications/{id}` | relatório |
| S10 | envios e Delivery reports | 1.000 Deliveries `sent`/s mais 1.000 reports/s | o custo dos reports sobre o envio | relatório |

O S1 no Redis é o S1 com o broker trocado, como relatório comparativo.

### S1: drenagem

- O teto da réplica. O `PRELOAD` padrão dá uns 5 min de drenagem a 1.000/s por réplica. Quem espera um teto bem maior aumenta o `PRELOAD`, e o script avisa quando a drenagem durou menos de 2 min (uma rodada sem `drain_s` não avisa).
- Os payloads de 1 KB, 64 KB e 1 MiB (`PAYLOAD`) testam o teto de 1 MiB por Publication. No `1m`, o `html` ocupa o que cabe em 1 MiB menos 4 KiB, e o `PRELOAD` padrão cai para 2.000 × `WORKERS`, para a fila caber no disco.
- O `pg_stat_statements` mostra também a busca da Project key, que não aparece no S1, e a do cache de Channels, que deve ter poucas chamadas: um miss por réplica e por recarga ([`channels`](channels.md#cache-de-channels-do-worker)).

### S2: o gate

- `bench/k6/s2.js`: dois scenarios do k6, `warmup` (2 min) e `plateau` (10 min, `startTime` 2 min), os dois `constant-arrival-rate` a `RATE` Publications/s, cada uma com 1 Recipient × 1 Channel, sem `Idempotency-Key`.
- Os thresholds do k6 valem só no `plateau`: `dropped_iterations{scenario:plateau}` com `count==0` e `http_req_duration{scenario:plateau,expected_response:true}` com `p(99)<100`. Um threshold violado não interrompe a rodada: o script segue e coleta tudo. O k6 sai com 99 quando um threshold falha, e o `run.sh` aceita esse código (outro código aborta).
- O `content` tem o tamanho de `PAYLOAD`, como na pré-carga. Cada scenario pré-aloca `RATE`/4 VUs (no mínimo 100), o bastante para 250 ms de requisições em voo, e vai até `RATE` VUs. O k6 perde a iteração enquanto inicia um VU além dos pré-alocados (visto no 2.4.0), então uma API que segura mais de 250 ms de chegada já aparece em `dropped_iterations`. Cada VU custa uns 0,5 MiB no `1k`; uma API que leva mais de 1 s por requisição já reprova o gate, e mais VUs só disputariam a memória do host.
- `WARMUP` e `PLATEAU`, em segundos (padrão 120 e 600), só encurtam um smoke: o gate vale nos padrões, e o `summary.txt` avisa quando são outros. Com amostras a cada 10 s, um patamar abaixo de uns 40 s fica sem amostra da fila, e o critério da fila reprova.
- Depois da chegada, o script espera a fila esvaziar, como no S1: a latência das Attempts do patamar só fecha quando todas concluem.
- Fora do gate, a mesma rodada a 50%, 70% e 90% do teto do S1 (`RATE`) dá a curva de latência, como relatório.
- A prova de que o `summary.txt` reprova um `worker` que não dá conta é o S2 com `WORKER_CPUS=0.1`: os vereditos reprovam pela vazão, pela fila e pelo ponta a ponta. Com `0.5`, a previsão era reprovar, mas com o `prefetch` 400 eles aprovam, com o `worker` cravado no limite. As duas provas são smokes de 60 s de patamar e uma rodada ([registro do gate](../benchmarks/2026-12-29-s2.md)); com uma rodada, a linha `gate:` hoje sai `inconclusivo` ([Critério do gate](#critério-do-gate)), e a prova se lê nos vereditos por critério.

### Critério do gate

O S2 roda a 1.000 Deliveries/s numa réplica no perfil de referência. Aprova se as medianas de 3 rodadas atendem a tudo:

| Critério | Fonte | Regra |
|---|---|---|
| vazão | `report.sql` | Deliveries `sent`/s no patamar ≥ 99% de `RATE` |
| fila estável | `queue.csv` | `messages_ready` ≤ `RATE` (1 s de chegada) em toda amostra do patamar |
| modelo aberto | k6 | `dropped_iterations` = 0 no patamar |
| ponta a ponta | `report.sql` | p99 < 1 s |
| API | k6 | p99 do `202` < 100 ms |

- A vazão tem 1% de tolerância porque a contagem por janela corta Attempts nas bordas. A fila estável pega um déficit pequeno: 1% a menos acumula 6.000 mensagens em 10 min.
- O `summary.txt` traz o veredito de cada critério, por rodada e na mediana. As colunas: `run`, `valid`, `sent` (Deliveries `sent`), `sent_per_s` (a vazão de chegada no patamar), `ready_max` (o maior `messages_ready` da fila nas amostras do patamar, o mesmo intervalo do `report.sql`), `dropped` (o `dropped_iterations` do `plateau`), `p99_ms` (ponta a ponta) e `api_p99_ms` (o p99 do `http_req_duration` do `plateau`, nas respostas esperadas). Depois, um `pass` ou `fail` por critério (`throughput`, `queue`, `open_model`, `e2e`, `api`), e a linha `gate:` com o veredito das medianas: `aprovado`, ou `reprovado (<critérios>)` com os critérios que reprovam. Valor ausente (sem amostra, sem dado) sai `-` e reprova o critério. A mediana de cada coluna é a das rodadas válidas (uma válida sem o valor faz a mediana da coluna sair `-`), e o veredito da mediana se tira dela. Com menos de 3 rodadas válidas, nem aprova nem reprova: a linha sai `gate: inconclusivo (<n> rodada(s) valida(s); o gate vale na mediana de 3)`, e os vereditos da mediana continuam na tabela. Um aviso sai quando `sent` difere das Publications que a API aceitou com `202`.
- O k6 grava, além do summary em JSON, as três leituras do gate em `k6.txt` (`dropped`, `api_p99_ms`, `accepted`), para o script não depender de `jq`. O `report.sql` devolve o patamar em `plateau_from` e `plateau_to` (UTC, `aaaa-mm-ddThh:mm:ssZ`), que filtram o `queue.csv`.
- O limiar aperta se a folga se mostrar frouxa.

### Calibração do `prefetch` e do semáforo

O `prefetch` ([`direct-message`](direct-message.md#port-consumer-v2)) e o semáforo por Channel ([`delivery-guarantees`](delivery-guarantees.md#semáforo-por-channel)) são constantes do código, e continuam sendo: nenhuma env var nasce para eles.
- **Varredura**: numa branch, edita a constante, roda o cenário (o `make bench` constrói do fonte) e repete para cada valor. O valor vencedor vai para a `main` no PR do ticket, junto com o registro.
- **`prefetch`**, no ticket 2: o S1 com 100, 200, 400 e 800, com o semáforo igual ao `prefetch` em cada valor. Vence o menor `prefetch` cujo teto fica a até 5% do maior teto da varredura. Com o `fake` a 100 ms, 100 handlers dão pouco menos de 1.000/s, então o 100 de partida tende a não passar no gate.
- **Semáforo**, no ticket 4: o S1 e o S5 com o semáforo em ¼, ½ e 1 vez o `prefetch` calibrado. Vence o menor tamanho que mantém os dois tetos a pelo menos 95%. Com o `fake`, um semáforo menor só tira vazão. O que ele protege é o pool de conexões de um Provider real, então vale o menor que não custa.
- O PR que muda uma das duas atualiza a frase "**100** para começar" de `direct-message` ou `delivery-guarantees` com o valor novo e o link do registro.

### Escala rumo a 10.000+

- O S1 com `WORKERS` 1, 2 e 4, no mesmo host e com os mesmos limites por réplica.
- O registro traz a eficiência vazão(n) ÷ (n × vazão(1)) e nomeia o recurso compartilhado que satura primeiro: CPU do host, Postgres (CPU no `stats.csv`, instruções do `Record` no `pg_stat_statements`) ou RabbitMQ.
- Eficiência ≥ 80% até a saturação prova a escala horizontal.
- O [registro da escala](../benchmarks/2026-12-30-s1-scale.md) traz duas escalas, e a escala fica **inconclusiva neste host**. A 1 réplica mediu 2.429,0/s no início da refeita e 1.402,1/s no fim, 2 h depois, com a latência de flush do NVMe mais que dobrando no meio. Contra as duas referências de 1 réplica da refeita, a eficiência de n=2 vai de 62,1% a 107,6% (de 56,6% a 107,6% contra as da primeira escala também) e cruza os 80%; a de n=4 vai de 33,8% a 58,6% (até 59,3%), com a CPU do host no teto. A CPU do host chega ao teto em n=4, nas duas escalas, e o Postgres é o maior consumidor dela, sem teto próprio. Na refeita, o flush do NVMe compartilhado já fica ocupado desde n=1; o `iostat` não separa nele o Postgres do RabbitMQ.
- Decidir pede um host dedicado, réplicas intercaladas (1, 2, 4, 1, 2, 4…) e a temperatura e a frequência da CPU e do NVMe registradas junto com o `vmstat` e o `iostat`.
- **Decisão do mantenedor (2026-12-30)**: o plano B não é acionado. O recurso que satura primeiro é a CPU do host, compartilhada no mesmo laptop pelo Postgres, pelo RabbitMQ e pelas réplicas, e não o Postgres sozinho. A escala fica inconclusiva neste hardware, e vale refazer o S1 com 1, 2 e 4 réplicas num host dedicado.
- **Se o Postgres saturar no host dedicado (decisão do mantenedor, 2026-12-30)**, a ordem é: primeiro o `commit_delay` do Postgres, que é configuração; depois juntar Publications num commit, no adapter do Postgres, com cada handler esperando o próprio commit; só então o gravador separado. Um gravador separado opcional, ao lado do síncrono, foi descartado: o worker depende do `Record` síncrono para a leitura da reentrega, para a Attempt `sending` antes do Provider e para o ack depois da gravação ([`delivery-guarantees`](delivery-guarantees.md)), e dois caminhos de escrita dobrariam cada feature que toca o histórico. Para o gravador continuar barato de trocar, toda escrita do histórico, inclusive a de `flows`, passa pelo port `History`.
- Os 10.000/s reais ficam como relatório em hardware maior, quando houver um. Esse registro não entra na condição da `v2.0.0`.

### S5, S6 e S7

**CPU por Delivery `sent`** (S6 e S7, e a base do S2 que eles comparam): `bench/cpu.awk` lê o `stats.csv` de uma rodada, soma as réplicas do `worker` em cada amostra e devolve `worker_ms` e `postgres_ms`, os milissegundos de CPU por Delivery `sent`: a CPU média das amostras da janela × a duração da janela ÷ as Deliveries `sent` nela. Ele roda também sobre a pasta de uma rodada do S2 já feita, com o patamar do `report.txt`, então a base não pede rodada nova:

```
LC_ALL=C awk -F, -v from=<plateau_from> -v to=<plateau_to> -v secs=1 -v sent=<arrival_per_s> -f bench/cpu.awk run-1/stats.csv
```

Sem `from` e `to`, a janela são todas as amostras; sem `secs`, a duração é o número de amostras × 10 s. O teste: `bash bench/cpu_test.sh`, que o `make test` roda junto com os outros `bench/*_test.sh`.

- **S5** (`make bench S=s5`): drenagem, com 3 Channels `fake` iguais (`fake-a`, `fake-b`, `fake-c`, do perfil de referência) e cada Publication pré-carregada com 1 Recipient e conteúdo para os três. `PRELOAD` padrão 100.000 × `WORKERS`. O `1m` não roda no S5 (sai com 2): o conteúdo dos três passaria do teto de 1 MiB da Publication. Mede o teto em Deliveries/s com uma goroutine e um semáforo por Channel, contra o S1, e serve à calibração do semáforo. O `summary.txt` tem as colunas do S1, e o aviso de `sent` compara com 3 × `PRELOAD`.
- **S6** (`make bench S=s6`): o S2 (o mesmo `bench/k6/s2.js`) com o Channel `fake` em `error_rate` 0,1, `RATE` padrão 1.000, `WARMUP` padrão 480 e `PLATEAU` 600. O retry de [`delivery-guarantees`](delivery-guarantees.md) espera pelo menos 2 min, e a Publication espera 2 × (n − 1) min antes da Attempt n. O aquecimento de 8 min cobre a Attempt 2 (+2 min) e a 3 (+6 min). As seguintes somam 0,1% e ficam de fora. Mede Attempts/s e a CPU do `worker` e do Postgres por Delivery `sent`, contra o S2 na mesma `RATE`.
  - Todas as medidas são do patamar, então o script não espera a fila esvaziar: a cauda do retry (a Attempt 5 em +20 min, a 6 em +30 min) só alongaria a rodada. Ele espera 30 s depois da chegada, para as Attempts concluídas no patamar chegarem ao histórico, e roda o `report.sql`.
  - O `summary.txt` traz `run`, `valid`, `sent_per_s` (a vazão `sent` no patamar), `attempts_per_s` (as Attempts concluídas no patamar, por segundo; a 10% de erro, umas 1,11 × `RATE`), `worker_ms` e `postgres_ms` (a CPU por Delivery `sent` no patamar), e a mediana das válidas. Avisa quando `WARMUP` e `PLATEAU` não são 480 e 600. Um smoke precisa de `WARMUP` acima de 120 s, senão nenhum retry cai na carga.
- **S7**: o adiamento só acontece quando as Publications em voo reservam mais de 5 s de bucket. Com 1 Recipient por Publication, `prefetch` 400 e uma taxa de 500/s, isso nunca ocorre. Por isso o S7 usa Publications de 100 Recipients num Channel com `rate_limit` 100: cada uma reserva 1 s, e o `prefetch` já passa dos 5 s. A chegada (200 Deliveries/s) é o dobro da taxa, e todo `nack` espera pelo menos 2 min.
  - Mede a profundidade da fila (`messages`, que inclui as mensagens em espera) durante a chegada e a drenagem;
  - a vazão `sent`/s por minuto contra o `rate_limit`, que mostra se o bucket fica ocioso;
  - o custo das voltas, como CPU do `worker` e do Postgres por Delivery `sent`, contra o S2 a 100/s. Sem contar voltas: o adiamento não deixa linha no histórico, e o contador `deferred` é de `telemetry`.
  - O registro diz se o teto de 5 s e o atraso mínimo de 2 min seguram ([`delivery-guarantees`](delivery-guarantees.md#reserva-antes-da-primeira-transação)).
  - `make bench S=s7`: um Channel `fake` do perfil de referência com `rate_limit` 100; `bench/k6/s7.js` publica Direct messages de 100 Recipients (100 endereços distintos) em `constant-arrival-rate` por `PLATEAU` s (padrão 600), a `RATE` Deliveries/s (padrão 200, ou seja `RATE`/100 Publications/s). Sem aquecimento: `WARMUP` não vale no S7. Depois, o script espera a fila esvaziar (`messages` 0, com as mensagens em espera) e amostra até lá.
  - O `summary.txt` traz `run`, `valid`, `sent`, `drain_s` (da primeira à última conclusão), `sent_per_s` (a vazão de drenagem, sem os 10% das pontas, contra o `rate_limit`), `messages_max` (a maior `messages` das amostras), `worker_ms` e `postgres_ms` (a CPU por Delivery `sent` em todas as amostras da rodada), `accepted` (as Publications aceitas com `202`), e a mediana das válidas. Depois, por rodada, a tabela por minuto UTC (`minute`, `sent_per_s`, `messages_max`), também em `minutes.txt`: um minuto abaixo de 100 com a fila cheia é bucket ocioso. O primeiro e o último minuto são parciais. Avisa quando `sent` difere de 100 × as Publications aceitas (`accepted` no `k6.txt`) e quando `PLATEAU` não é 600.

### S8 e S9

- **S8**:
  - o S2 a 90% da taxa do gate (900/s), com um `Idempotency-Key` novo em cada `POST`, por 65 min de patamar, para que o primeiro tick horário do job caia sob carga;
  - **desvio**: a spec pedia 90% do teto do S1, que é de drenagem. A curva do S2 refeita com o host ocioso ([registro do gate](../benchmarks/2026-12-29-s2.md)) mostrou que, acima de 1.000/s, a vazão acompanha a chegada, mas a fila e a latência ponta a ponta reprovam pelas pausas periódicas da escrita do histórico. A 90% do teto do S1 (1.537/s), o S8 mediria o Postgres sob pausas, não em regime estável. A taxa passa a ser 90% da taxa do gate: `RATE=900`;
  - `bench/sql/s8-seed.sql` semeia 24 h de chaves vencidas (`RATE` × 86.400 linhas com mais de 24 h) em `idempotency_keys`. Só o tick as apaga, não o boot; o script semeia depois do boot do `worker`, de cuja linha `partitions maintained` tira a hora do tick, e antes do k6;
  - mede, no fim, `pg_stat_user_tables` (tuplas mortas e a taxa HOT, `n_tup_hot_upd` ÷ `n_tup_upd`), o tamanho dos índices de `deliveries` e `attempts`, o WAL por Delivery e, no `pg_stat_statements`, o `DELETE` das chaves vencidas. O p99 da API no minuto do tick, contra o resto do patamar, mostra se o `DELETE` em lotes pesa ([`delivery-guarantees`](delivery-guarantees.md#port-e-limpeza));
  - **custo dos índices na inserção**: o S1 de novo, com os três índices secundários de `deliveries` apagados (`INDEXES=pk`) depois do `migrate`. A diferença no teto e no tempo das instruções do `Record` é o custo.
- **S8, como roda**:
  - `bench/k6/s8.js` é o `s2.js` (os mesmos scenarios, thresholds, `setup()` e `k6.txt`) com um `Idempotency-Key` UUID v4 novo em cada `POST`, sobre o mesmo body. `RATE` não tem padrão: é 90% da taxa do gate, 900;
  - **a semente** grava as chaves num Project próprio, `bench-seed`, que ela mesma insere em `projects`: `idempotency_keys.project` tem FK para `projects`, e o Project `bench` só nasce no `setup()` do k6. O `DELETE` do job não filtra por Project. As chaves têm 36 caracteres, o tamanho de um UUID, mas em ordem (o número com zeros à esquerda), para a semente acrescentar no fim da PK em vez de espalhar; o `created_at` cobre as 24 h de 48 h a 24 h atrás (com 1 min de folga). Ela insere em lotes de 1M linhas, uma instrução e um commit cada, porque a FK enfileira um evento por linha até o fim da instrução. No fim, `VACUUM ANALYZE` e `CHECKPOINT`: chaves de 24 h reais já passaram pelo autovacuum, e a escrita da semente não vaza para a medida. As chaves em faixa própria da PK, e não intercaladas às do `bench`, mudam a limpeza do índice depois do `DELETE`, não o `DELETE`;
  - depois da semente, o script zera o `pg_stat_statements` (`pg_stat_statements_reset()`) e anota o `pg_current_wal_lsn()`;
  - **o tick**: o job horário conta uma hora do boot do `worker` (`time.NewTicker`), não do patamar. O script lê a hora da linha `partitions maintained` do boot no log do `worker` e passa ao k6 o tick, boot + 1 h. O k6 marca cada requisição com a tag `tick`, `yes` no minuto que começa no tick, e com `tick_min`, de 0 a 9, nos dez minutos desde ele: o `DELETE` pode passar do minuto. Se o patamar começaria depois do tick (semente longa demais), o script aborta antes do k6;
  - depois da chegada, se o tick já passou, o script espera a linha `partitions maintained` do tick no log do `worker`, que sai no fim do `DELETE` (ou a `partition job failed` ou `partition job gave up`, que voltam antes dele), antes do relatório. Com o patamar encurtado de um smoke, o tick não chega e as colunas dele saem `-`;
  - **as medidas**, por `bench/sql/s8-report.sql`, somadas ao `report.txt`: tuplas mortas (`n_dead_tup`) e taxa HOT (`n_tup_hot_upd` ÷ `n_tup_upd`) de `deliveries`, `attempts` e `idempotency_keys`, somadas as partições; o tamanho de cada índice de `deliveries` e `attempts`, somadas as partições; do `pg_stat_statements`, o `DELETE` das chaves vencidas (tempo, linhas e WAL, somados os lotes do tick); e o WAL por Delivery, o `wal_bytes` das instruções do `pg_stat_statements` sem o `DELETE` ÷ Deliveries `sent`, que conta as páginas inteiras depois de cada checkpoint, mas não o autovacuum. O `wal_total_mb`, a diferença do `pg_current_wal_lsn()` desde a semente, mostra o total, com o `DELETE` e o autovacuum;
  - o `summary.txt` traz por rodada e na mediana das válidas: `sent`, `sent_per_s` (a vazão de chegada no patamar), `api_p99_ms` (o do patamar inteiro), `tick_p99_ms` (o do minuto do tick), `rest_p99_ms` (o do patamar sem esse minuto), `delete_ms` (a soma dos lotes do `DELETE`), `deleted`, `wal_per_dlv` (bytes), `d_idx_mb` e `a_idx_mb` (índices de `deliveries` e `attempts`), `d_dead`, `a_dead`, `d_hot_pct` e `a_hot_pct`. Depois da tabela, a série do p99 da API em cada um dos dez minutos desde o tick, por rodada (`tick_min_p99_ms` do `k6.txt`, `-` sem requisição). Avisa quando o `DELETE` passou de 1 min (o minuto do tick não o cobre inteiro), quando o tick não caiu no patamar e quando `WARMUP` e `PLATEAU` não são 120 e 3.900. O `worker.log` e o `seed.txt` (a duração, as linhas e os bytes da semente) ficam na pasta da rodada.
- **S9**:
  - `bench/sql/s9-seed.sql` semeia via SQL uma Publication do Project `bench` com 2M Deliveries, com os `status` e `reason` distribuídos;
  - liga o `auto_explain` (`ALTER SYSTEM SET auto_explain.log_min_duration = 0` e `auto_explain.log_analyze = on`, mais `pg_reload_conf()`). Ele vale para as conexões que a `api` já tem abertas, sem reiniciá-la;
  - o k6 faz 20 `GET /v1/publications/{id}` em sequência, com p50 e p99. O plano da query real sai do `docker compose logs postgres`, sem cópia da query no `bench/`.
- **S9, como roda**:
  - **desvio**: a semente roda antes do k6, não depois do `setup()`. O histórico não tem FK para `projects`, então a Publication do Project `bench` pode existir antes do Project, e o que o `GET` lê não muda. Assim o k6 roda uma vez só. O `worker` sobe com o projeto, porque as partições nascem no boot dele;
  - o script sorteia o id da Publication e o passa à semente e ao k6 (`PUBLICATION`). Ela tem `type` `direct_message`, um `occurred_at` só para ela e as 2M Deliveries, no Channel `fake`: 90% `sent`, 3% `failed`/`attempts_exhausted`, 2% `failed`/`provider_rejected`, 2% `skipped`/`missing_address`, 1% `skipped`/`channel_not_configured`, 1,5% `retrying` e 0,5% `sending`. No fim, `VACUUM ANALYZE` da partição do dia, o que o autovacuum faria: sem ele, o plano dependeria da hora do autovacuum, e o primeiro `GET` pagaria os hint bits;
  - o `auto_explain` liga depois da semente. O k6 confere em cada `GET` o `200` e que as contagens somam o `recipient_count`;
  - o `summary.txt` traz por rodada e na mediana das válidas `ok` (os `GET` que passaram na conferência, de 20), `p50_ms` e `p99_ms`, e depois o plano da contagem da primeira rodada, o último que o `auto_explain` registrou. O `postgres.log` e o `seed.txt` (a duração da semente) ficam na pasta da rodada.

### S3 e S4 (ticket 6)

A forma do [Event](flows.md#na-fila), do [Flow](flows.md#flow) e do [`flow_batch`](flows.md#flow_batch) é a de `flows`, e a do Group, a de [`recipients-groups`](recipients-groups.md#group); o ticket a segue.
- **S3**: pré-carga de Events com `to` de 1 a 10 e sem Group, pela fila direta, para um Flow com um Channel `fake`. Mede o teto em Deliveries/s contra o S1. É o custo do salto extra de broker do `flow_batch`.
- **S4**:
  - o `setup()` cadastra um Group de 100k membros pela rota de membros em lote, com o `setupTimeout` do k6 aumentado. Um Event para ele é drenado, e o S4 mede a vazão do fan-out;
  - **lote**: a constante do tamanho do `flow_batch` varrida em 100, 500, 1.000 e 5.000, como na calibração;
  - **`data` repetido**: o `data` do Event em 1 KB, 64 KB e 1 MiB, com a vazão e o tamanho da fila `bulk` ([Execução de Flow](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248));
  - **head-of-line** ([Agendamento e prioridade](https://github.com/felipemaejima/message-dispatcher/issues/23#issuecomment-8126897641)): durante a drenagem de um Group de 1M num Channel sem limite, Events com `to` de 1 Recipient chegam pela API a 1/s na fila normal. A referência é o p99 ponta a ponta desses Events < 5 s;
  - o Group de 1M roda também sozinho, como relatório.

### S10 (ticket 7)

O gate não mede webhook, e o `fake` não emite reports ([Status de entrega](https://github.com/felipemaejima/message-dispatcher/issues/22#issuecomment-8126285074)). O S10 junta o S2 a 1.000/s com um gerador de 1.000 Delivery reports/s na rota de webhook, e mede o efeito dos reports sobre a vazão e a latência do envio. O gerador nasce com o ticket. A assinatura, o Channel que recebe os reports e a ligação com Deliveries existentes seguem [Para o S10](delivery-reports.md#para-o-s10).

### S1 no Redis (ticket 8)

O S1 com o broker trocado pela env var de `redis-broker`, como em [Para o S1 no Redis](redis-broker.md#para-o-s1-no-redis), com o perfil de referência, comparado ao S1 no RabbitMQ. O adapter Redis já está na `main`; falta o próprio ticket: hoje o `make bench` ainda recusa `BROKER=redis` e sai com 2 (ver [`make bench`](#make-bench)), e o ticket entrega o que [Para o S1 no Redis](redis-broker.md#para-o-s1-no-redis) lista.
- **Pré-carga**: o ticket começa pelo spike que confirma o `XADD` pelo `sendCommand` do módulo Redis do k6 ([Metodologia](https://github.com/felipemaejima/message-dispatcher/issues/7)). Se o `XADD` não funcionar, a pré-carga vai pela API com o `worker` em 0 réplicas, que publica pelo `Publisher` do broker configurado.
- A profundidade vem de `XINFO GROUPS` (`lag`), por `docker compose exec`.

## Constantes e atalhos que o benchmark decide

As constantes atuais valem até o primeiro resultado contrário.

| Constante ou atalho | Cenário | Regra |
|---|---|---|
| `prefetch` 400, calibrado ([registro](../benchmarks/2026-12-29-s1-prefetch.md); era 100) ([`direct-message`](direct-message.md#port-consumer-v2)) | S1 | o menor a até 5% do maior teto |
| semáforo por Channel 400, igual ao `prefetch`, calibrado ([registro](../benchmarks/2026-12-30-s5-semaphore.md); era 100) ([`delivery-guarantees`](delivery-guarantees.md#semáforo-por-channel)) | S1, S5 | o menor que mantém os tetos a ≥ 95% |
| 1 MiB por Publication | S1 (e S4) com 1 KB, 64 KB e 1 MiB | só cai se o `1m` derrubar a réplica: OOM ou restart |
| 1.000 Recipients por `flow_batch` | S4 | muda se outro tamanho der ≥ 20% mais vazão sem piorar o head-of-line |
| atalho inline para Event sem Group | S3 | entra se o S3 custar ≥ 20% da vazão do S1 |
| teto de 5 s no bucket e atraso mínimo de 2 min | S7 | sem regra própria |
| `DELETE` das chaves vencidas em lotes de 10.000, só no tick e fora do advisory lock | S8 | sem regra própria |
| uma transação por Publication; plano B, o gravador separado por fila de resultados ([Topologia](https://github.com/felipemaejima/message-dispatcher/issues/11)) | S1, S2, escala | o gate reprovado com o Postgres como recurso saturado, ou ele como o que satura primeiro na escala |
| contagem sob demanda em `GET /v1/publications/{id}` | S9 | sem regra própria |
| lookup da Project key por request ([`tenancy`](tenancy.md#middleware-de-autenticação)) | S2 | sem regra própria; o `pg_stat_statements` mostra a busca |
| miss concorrente do cache de Channels ([`channels`](channels.md#cache-de-channels-do-worker)) | S1, S2 | sem regra própria; o `pg_stat_statements` mostra as chamadas |
| 8 Attempts, atraso de 2 a 30 min, `delivery-limit` 20 | nenhum | não são calibrados: medem a tolerância a uma pane do Provider, não a vazão |

**Gate reprovado pelo Postgres**: o ticket 2 abre uma issue para decidir o plano B, com o registro, e ela bloqueia o épico de `flows`. Reprovado por outro recurso, o registro nomeia qual, e a correção entra como ticket do épico dono do código.

## `.gitignore`

Ganha `bench/results/`.

## Docs que mudam junto

- **`README.md`**: uma seção "Benchmark", com o `make bench`, os parâmetros e os padrões, o projeto `dispatcher-bench` à parte (e o aviso de que outra carga no host distorce a medida), o Docker Compose 2.24 como mínimo para o bench, onde ficam os brutos, o critério do gate e a regra dos registros em `docs/benchmarks/`. A tabela de comandos ganha o `make bench`.
- **`AGENTS.md`**: em **Toolchain**, o `make bench` leva dezenas de minutos e ocupa a máquina. Nunca rode sem o usuário pedir.
- **`.gitignore`**: como acima.
- **`docs/specs/foundation.md`**: "Compose" passa a apontar o overlay de bench para cá, e sai a linha de `benchmark` de "Fora desta spec".
- **`docs/specs/direct-message.md`**: o `prefetch` de "Port `Consumer` v2" aponta para a [calibração](#calibração-do-prefetch-e-do-semáforo) daqui, e os `ponytail:` de "uma transação por Publication" e da contagem sob demanda citam o cenário com o link.
- **`docs/specs/delivery-guarantees.md`**: "Semáforo por Channel" aponta para a calibração daqui, e a linha de `benchmark` de "Fora desta spec" aponta para cá.
- **`docs/specs/telemetry.md`**: a linha de `benchmark` de "Fora desta spec" aponta para cá.
- **`docs/specs/tenancy.md`** e **`docs/specs/channels.md`**: os `ponytail:` que esperam o benchmark citam o cenário com o link.
- **`docs/benchmarks/`**: nasce com o primeiro registro.

Sem mudança no `GLOSSARY.md`, nos ADRs, no `.env.example`, no `payload.json` nem no OpenAPI: não há termo novo, os parâmetros do bench são variáveis do `make`, não do serviço, e nenhuma rota muda.

## Fora desta spec

| O quê | Dono |
|---|---|
| O plano B do histórico, se o gate o acionar | issue aberta pelo ticket 2 |

Fora do v2: Prometheus e Grafana no bench, benchmark no CI, micro-benchmarks com `go test -bench` (só se um caso pedir) e o bench em Kubernetes.

## Critérios de aceite

- `make bench S=s1` num clone limpo, com ou sem a stack do `make up` no ar, sobe o projeto `dispatcher-bench` sem publicar nenhuma porta, pré-carrega a fila, drena e imprime a vazão de cada rodada e a mediana. Os dados do `make up` continuam lá depois.
- `bench/results/<…>-s1/` traz `summary.txt` e, por rodada, `params.txt`, o summary do k6, `stats.csv`, `queue.csv`, `limits.txt` e a saída do `report.sql`. O `git status` continua limpo.
- Com o `WORKER_CPUS` de uma réplica diferente do pedido (um overlay alterado à mão), o script aborta antes de medir. Um `worker` que reinicia durante a rodada a marca como inválida.
- `make bench` sem `S`, ou com um `S` desconhecido, lista os cenários e sai com 2.
- Uma mensagem pré-carregada pelo `preload.js` chega ao histórico como uma Delivery `sent`, e duas pré-cargas seguidas não geram ids repetidos.
- `make bench S=s2` imprime o veredito de cada critério do gate por rodada e na mediana. Com `WORKER_CPUS=0.1`, os vereditos reprovam pela vazão, pela fila e pelo ponta a ponta. Com `0.5` e o `prefetch` 400, eles aprovam, com o `worker` cravado no limite ([registro do gate](../benchmarks/2026-12-29-s2.md)). Com menos de 3 rodadas válidas, a linha `gate:` sai `inconclusivo`.
- Antes do épico de `recipients-groups` começar, `docs/benchmarks/` traz o registro da calibração do `prefetch` e o do gate, com hardware, commit, parâmetros e números, e o `prefetch` vencedor está na `main`.
- Cada ticket de cenário deixa o seu registro, e a `v2.0.0` só sai com os oito.
