# Benchmark: S5 contra o S1 e a calibração do semáforo por Channel

Data: rodadas de 2026-12-30 05:28Z a 09:59Z (UTC). Ticket [#129](https://github.com/felipemaejima/message-dispatcher/issues/129), spec [`benchmark`](../specs/benchmark.md#s5-s6-e-s7).

O S5 (1 Recipient × 3 Channels `fake` iguais) contra o S1 (1 Recipient × 1 Channel), e a [calibração do semáforo](../specs/benchmark.md#calibração-do-prefetch-e-do-semáforo): o S1 e o S5 com o semáforo por Channel em ¼, ½ e 1 vez o `prefetch` calibrado em 400 ([registro](2026-12-29-s1-prefetch.md)), ou seja 100, 200 e 400.

## Hardware e host

- CPU: 13th Gen Intel(R) Core(TM) i5-13420H (`LC_ALL=C lscpu`), 12 CPUs lógicas em 8 núcleos físicos (4 P com 2 threads, 4 E); disco NVMe.
- `docker info`: `NCPU=12`, `MemTotal=7427661824` (6,9 GiB), `OS=Ubuntu 26.04.1 LTS`, `Kernel=7.0.0-48-generic`.
- `pg_test_fsync`, com o host ocioso, num volume Docker: `fdatasync` ~1.066 ops/s (0,94 ms).
- O Postgres roda com a configuração padrão da imagem `postgres:19`, mais as bibliotecas do bench. Ele e o RabbitMQ gravam em volumes Docker no mesmo NVMe.

Condições do host:
- **host ocioso**, na fila noturna do bench: o navegador fechado, os `crio-*` parados, nenhum outro agente. `MemAvailable` no início de cada cenário: 4.109 MB (S1, 400), 4.024 (S5, 400), 4.157 (S1, 200), 3.931 (S5, 200), 4.018 (S1, 100), 4.041 (S5, 100).
- **swap**: 1,58 a 1,74 GiB alocados (`swpd` do `vmstat`) nas janelas de drenagem, com escrita de 0 a 298 kB/s de média.
- **o S1 com 400 é o n=1 da [escala](2026-12-30-s1-scale.md)**, rodado às 05:28Z, duas horas antes dos outros cinco (07:49Z a 09:59Z), com o mesmo commit e o mesmo host ocioso.
- **a pré-carga como sonda do host**: a vazão do `preload.js` (`iterations` do `k6-summary.json`, Publications/s, a mesma carga de 300.000 no S1) sai de 1.694 a 1.840/s no S1 com 400, contra 1.339 a 1.487/s no S1 com 200 e 1.343 a 1.391/s no S1 com 100. Na janela do S1 com 400, o host estava mais rápido, e o teto dele (2.077,7/s) pode estar acima do que os outros cinco cenários teriam medido. O S5 com 400 não tem esse desvio: a pré-carga dele (1.251 a 1.358/s) fica na faixa do S5 com 200 e com 100 (1.273 a 1.407/s). A sensibilidade da regra a isso está na [leitura](#a-calibração-do-semáforo).
- **amostragem de 10 s**: o `docker stats`, a fila e o `vmstat -t 10` (`vmstat-night.log`, fora do git) são lidos a cada 10 s, então picos mais curtos podem não aparecer.

## Commit e parâmetros

| rodadas | commit | worktree | brutos (fora do git) |
|---|---|---|---|
| S1, semáforo 400 | `8974832fcf446facccf0cf96e9f8c0958078378c` | limpo | `bench/results/20261230T052843Z-s1/` |
| S5, semáforo 400 | `8974832` | limpo | `bench/results/20261230T074904Z-s5/` |
| S1, semáforo 200 | `8974832`, com `channelSlots` editado | **sujo** (`dirty=yes`) | `bench/results/20261230T081251Z-s1/` |
| S5, semáforo 200 | idem | **sujo** | `bench/results/20261230T083617Z-s5/` |
| S1, semáforo 100 | idem | **sujo** | `bench/results/20261230T090039Z-s1/` |
| S5, semáforo 100 | idem | **sujo** | `bench/results/20261230T092946Z-s5/` |

A calibração seguiu a spec: a fila noturna edita `channelSlots` em `internal/application/channel_cache.go` com `sed`, roda o S1 e o S5, e devolve o arquivo com `git checkout` no fim. Por isso o `dirty=yes` no 200 e no 100: o `params.txt` de cada rodada confirma `prefetch=400` e o `channelSlots` (400, 200 ou 100).

- Todas: `WORKERS=1 WORKER_CPUS=2 WORKER_MEMORY=1g RUNS=3 PAYLOAD=1k PRELOAD=300000`, perfil de referência (Channel `fake` com `latency_ms` 100, `jitter_ms` 50, `error_rate` 0, sem `rate_limit`, `LOG_LEVEL` `info`; `pg_stat_statements` ligado, `auto_explain` carregado e desligado). O `params.txt` traz também `WARMUP=120 PLATEAU=600`, que a drenagem não usa.
- S1: 1 Recipient × 1 Channel (`fake`), 300.000 Deliveries por rodada.
- S5: 1 Recipient × 3 Channels (`fake-a`, `fake-b`, `fake-c`), 900.000 Deliveries por rodada.
- **`PRELOAD` do S5**: 300.000, não o padrão de 100.000 × `WORKERS` da spec. Com o padrão, as 300.000 Deliveries drenariam em ~67 s a ~4.500/s, abaixo dos 2 min que o `summary.txt` pede ("aumente o PRELOAD"). Os três valores do semáforo usam o mesmo `PRELOAD`.

## Números

O `summary.txt` de cada cenário (a mediana é por coluna, das rodadas válidas). No S5, `sent_per_s` é em Deliveries/s:

| cenário | semáforo | run 1 | run 2 | run 3 | mediana `sent_per_s` | mediana `drain_s` | % do teto com 400 |
|---|---|---|---|---|---|---|---|
| S1 | 400 | 2.077,7 | 2.065,1 | 2.098,9 | **2.077,7** | 140,4 | 100% |
| S1 | 200 | 1.443,0 | 1.432,1 | 1.463,5 | **1.443,0** | 215,4 | **69,5%** |
| S1 | 100 | 950,4 | 945,8 | 948,1 | **948,1** | 316,3 | **45,6%** |
| S5 | 400 | 4.328,4 | 4.526,2 | 4.466,4 | **4.466,4** | 199,5 | 100% |
| S5 | 200 | 4.164,8 | 4.160,6 | 4.217,1 | **4.164,8** | 220,4 | **93,2%** |
| S5 | 100 | 2.735,7 | 2.795,3 | 2.690,5 | **2.735,7** | 330,7 | **61,3%** |

Toda rodada drenou tudo: `sent` de 300.000 no S1 e de 900.000 (3 × `PRELOAD`) no S5, sem aviso no `summary.txt`. A `messages.dead` ficou em 0 em todas.

### Rodadas inválidas

Nenhuma, nas 18 rodadas. O `limits.txt` de cada uma confere `NanoCpus` 2000000000 e `Memory` 1073741824 ao subir, e no fim `OOMKilled` `false` e `RestartCount` 0.

### S5 contra o S1 (semáforo 400)

| | S1 | S5 | S5 ÷ S1 |
|---|---|---|---|
| Deliveries/s (mediana) | 2.077,7 | 4.466,4 | 2,15× |
| Publications/s | 2.077,7 | 1.488,8 | 72% |
| tempo de cada Publication em voo (400 ÷ Publications/s) | ~193 ms | ~269 ms | +39% |
| `commit`/s (2 por Publication) | ~4.160 | ~2.980 | 72% |

- **Fila** (medido): em toda amostra da drenagem, nos seis cenários, `messages_unacknowledged` é exatamente 400 (mínimo = máximo), e `messages_ready` fica acima de 0 em toda amostra com mensagem em voo (mínimo de 18 a 10.252). A réplica segura o `prefetch` inteiro a drenagem toda.
- **Postgres** (rodada da mediana; S1: run 1, S5: run 3). O `Record` soma as três instruções dele, em duas transações por Publication (600.166 `commit` no S5):

| | execução do `Record` | por Delivery | por Publication | WAL do `Record` | WAL por Delivery | média: `deliveries` / `attempts` / `publications` | leitura de reentrega | HOT `attempts` / `deliveries` | busca de Channels |
|---|---|---|---|---|---|---|---|---|---|
| S1 | 80,2 s | 0,267 ms | 0,267 ms | 517,7 MB | ~1,7 KB | 0,079 / 0,039 / 0,030 ms | 0,007 ms | 82% / 95% | 315 |
| S5 | 137,2 s | 0,152 ms | 0,457 ms | 1.564,6 MB | ~1,7 KB | 0,132 / 0,079 / 0,036 ms | 0,020 ms | 56% / 79% | 399 |

Nas três rodadas do S5 com 400: 0,143 a 0,152 ms e ~1,7 a ~1,8 KB de WAL por Delivery. As instruções de `deliveries` e `attempts` levam 3 linhas por chamada no S5.

### CPU

Média (máximo) das amostras do `docker stats` na janela de drenagem (as amostras com mensagem em voo), em % de um núcleo, nas três rodadas; o limite do `worker` é 200%. CPU por Delivery `sent` de `bench/cpu.awk` na mesma janela (`from` = a primeira amostra com mensagem em voo, `to` = a última, `secs` = `drain_s`, `sent` = as Deliveries), por rodada:

| cenário | semáforo | `worker` | `postgres` | `rabbitmq` | `worker_ms` | `postgres_ms` | memória máx. do `worker` |
|---|---|---|---|---|---|---|---|
| S1 | 400 | 78 a 85% (99 a 101%) | 177 a 192% | 86 a 132% | 0,39 / 0,38 / 0,38 | 0,89 / 0,87 / 0,85 | 27 MiB |
| S1 | 200 | 52 a 60% (89 a 90%) | 111 a 126% | 84 a 118% | 0,39 / 0,39 / 0,39 | 0,83 / 0,82 / 0,85 | 26 a 34 MiB |
| S1 | 100 | 37 a 38% (49 a 54%) | 74 a 78% | 61 a 99% | 0,39 / 0,41 / 0,40 | 0,79 / 0,82 / 0,79 | 27 a 28 MiB |
| S5 | 400 | 67 a 76% (114 a 115%) | 146 a 167% | 81 a 94% | 0,16 / 0,15 / 0,15 | 0,35 / 0,33 / 0,34 | 36 MiB |
| S5 | 200 | 62 a 65% (101 a 107%) | 136 a 141% | 84 a 112% | 0,15 / 0,16 / 0,16 | 0,34 / 0,35 / 0,35 | 35 a 36 MiB |
| S5 | 100 | 42 a 43% (56 a 61%) | 86 a 89% | 50 a 104% | 0,16 / 0,16 / 0,16 | 0,32 / 0,33 / 0,31 | 36 a 41 MiB |

### Host

`vmstat` na janela de drenagem, média nas três rodadas (mínimo de `id`, máximo de `wa`):

| cenário | semáforo | `us` | `id` | `wa` | `b` | `bo` |
|---|---|---|---|---|---|---|
| S1 | 400 | 25 a 26% | 56 a 57% (mín. 49 a 52%) | 10,4 a 10,8% (máx. 12 a 13%) | 1,8 a 1,9 | 25 a 27 MB/s |
| S1 | 200 | 18% | 64 a 65% (mín. 56 a 57%) | 11,6 a 12,1% (máx. 14 a 16%) | 1,7 a 1,9 | 18 a 20 MB/s |
| S1 | 100 | 14% | 70% (mín. 67 a 68%) | 12,3 a 12,5% (máx. 14%) | 1,6 a 2,0 | 17 MB/s |
| S5 | 400 | 21 a 24% | 58 a 61% (mín. 47 a 49%) | 11,4 a 12,1% (máx. 14 a 18%) | 1,9 a 2,1 | 34 a 39 MB/s |
| S5 | 200 | 21% | 60 a 61% (mín. 51%) | 12,0 a 12,1% (máx. 15 a 16%) | 2,0 a 2,1 | 34 a 35 MB/s |
| S5 | 100 | 15 a 16% | 67 a 68% (mín. 60 a 65%) | 12,8 a 12,9% (máx. 16 a 17%) | 1,7 a 1,9 | 27 a 28 MB/s |

## Leitura

### O S5 contra o S1

- **Medido**: com 3 Channels, a réplica entrega **2,15 vezes** as Deliveries/s do S1 (4.466,4 contra 2.077,7/s), em **72%** das Publications/s (1.488,8 contra 2.077,7/s). A CPU por Delivery cai a ~40% da do S1, no `worker` (0,15 a 0,16 contra 0,38 a 0,39 ms) e no Postgres (0,33 a 0,35 contra 0,85 a 0,89 ms), e a execução do `Record` por Delivery a 57% (0,152 contra 0,267 ms). O WAL por Delivery fica igual (~1,7 KB).
- **Medido**: o `prefetch` fica cheio (400 em voo) com mensagens prontas, nenhum CPU satura (o `worker` com 67 a 76% de 200%, o host com 58 a 61% ocioso), e cada Publication fica ~269 ms em voo, contra ~193 ms no S1, com ~2.980 `commit`/s contra ~4.160.
- **Inferido**: o que segura as Publications/s do S5 é o tempo de cada uma em voo, não os `commit`. A Publication só termina quando os três Channels respondem: o máximo de três esperas do `fake` (100 ± 50 ms, uniforme) tem média de 125 ms, contra 100 ms de uma. A transação também leva três linhas, e as instruções de `deliveries` e `attempts` custam 1,7 a 2 vezes mais por chamada. As goroutines por Channel valem: o custo fixo de uma Publication (a leitura de reentrega, os `commit`, a mensagem do broker) se divide por três Deliveries.
- O HOT cai no S5 (56% em `attempts` e 79% em `deliveries`, contra 82% e 95%). Fica como relatório: nenhuma regra depende dele.

### A calibração do semáforo

**Regra**: vence o menor tamanho que mantém os tetos do S1 e do S5 a pelo menos 95%. A referência de cada teto é o semáforo em 400, o maior medido, igual ao `prefetch`.

- **Os limiares são 1.973,8/s no S1 e 4.243,1 Deliveries/s no S5.**
- **O 200 reprova nos dois**: o S1 fica em 69,5% (1.443,0/s) e o S5 em 93,2% (4.164,8/s; a melhor rodada, 4.217,1/s, dá 94,4%).
- **O 100 reprova nos dois**: 45,6% no S1 e 61,3% no S5.
- **Sensibilidade à referência do S1** (pela pré-carga, acima): contra o S1 com 400 da [varredura do `prefetch`](2026-12-29-s1-prefetch.md) (1.708,1/s, `bench/results/20261229T202920Z-s1/`, pré-carga de 1.385 a 1.530/s, com os `crio-*` no ar e o worktree sujo, a mesma constante), o 200 fica em 84,5% (1.443,0 ÷ 1.708,1) e o 100 em 55,5%. O 200 reprova também assim, e reprova no S5, cuja referência não tem o desvio. A regra dá o mesmo vencedor com qualquer das duas referências.
- **Vence o 400**: o semáforo fica igual ao `prefetch`. Ele já está na `main` desde a calibração do `prefetch` (`ed9ffbc`), e nada muda no código além do comentário que dizia "até a calibração". Nenhuma env var nasce.

Por que um semáforo menor custa tanto:
- *Medido*: com 1 Channel, a vazão acompanha o semáforo: 948,1/s com 100, 1.443,0/s com 200, 2.077,7/s com 400. O `messages_unacknowledged` fica em 400 nos três, e a CPU do `worker` e do Postgres por Delivery não muda (0,39 a 0,41 e 0,79 a 0,89 ms). A réplica faz o mesmo trabalho, só que mais devagar.
- *Inferido*: com o `fake` a ~100 ms, um semáforo de s vagas deixa passar no máximo ~s ÷ 0,1 s envios por segundo no Channel: ~1.000/s com 100, ~2.000/s com 200. O S1 com 100 fica em 95% desse teto. Os outros handlers seguram a mensagem esperando uma vaga. A 2.077,7/s, o S1 precisa em média de ~208 envios simultâneos no Channel, acima das 200 vagas.
- *Inferido*: no S5, cada Channel faz ~1.489 envios/s com 400, ~149 simultâneos em média. Com 200 vagas, só os picos acima da média esperam, e o S5 perde 6,8%. Com 100, o teto de ~1.000/s por Channel (~3.000/s nos três) segura, e o S5 fica em 2.735,7/s.
- Com o `fake`, o semáforo só tira vazão, como a spec previa. O que ele protege é o pool de conexões de um Provider real, e nenhum cenário mede isso. Num tamanho igual ao `prefetch`, ele não trava nada: cada Publication tem uma goroutine por Channel, que chama o `Send` em sequência, então nunca há mais de 400 chamadas no mesmo Channel.

### O que muda

- **O semáforo por Channel fica em 400, igual ao `prefetch`, agora calibrado.** A spec [`delivery-guarantees`](../specs/delivery-guarantees.md#semáforo-por-channel), a tabela [Constantes e atalhos](../specs/benchmark.md#constantes-e-atalhos-que-o-benchmark-decide) e o `ponytail:` do `channelSlots` (`internal/application/channel_cache.go`) apontam para este registro.

> **Nota (30/12, depois da escala refeita)**: o S1 de 1 réplica no mesmo commit deu 2.429,0/s às 10h27 e 1.402,1/s às 12h18, com o flush do NVMe ficando ~2,4 vezes mais lento entre as duas ([registro de escala](2026-12-30-s1-scale.md)). O host varia mais que a diferença medida aqui, e qualquer comparação de teto entre janelas diferentes deste registro fica sob essa ressalva.
