# Pesquisa: metodologia e ferramentas de benchmark para o pipeline fila → envio

Ticket: #7 (filho do mapa #1). Data: 2026-12-26.

**Pergunta.** Como medir de forma confiável o throughput e a latência de ponta a ponta de API → fila → worker → Provedor, de 1.000 a 10.000+ envios/s, tudo em Docker? Quais geradores de carga usar, como simular o Provedor, quais métricas coletar, quais armadilhas evitar, e se `go test -bench` serve para o núcleo.

## Resposta

**Ferramentas**

- **HTTP (API → fila): k6** (imagem `grafana/k6`) com executor `constant-arrival-rate` ou `ramping-arrival-rate`. É modelo aberto: a taxa de chegada não depende do tempo de resposta. Isso evita coordinated omission, e o k6 reporta `dropped_iterations` quando ele mesmo não consegue sustentar a taxa. [E1, E2, E4, E20]
- **Publicação direta na fila (isolar o worker)**:
  - **RabbitMQ: RabbitMQ PerfTest** (imagem `pivotalrabbitmq/perf-test`), a ferramenta oficial. Tem `--rate`, `--pmessages`, `--body` com o nosso JSON, `--predeclared` e `/metrics` Prometheus. O `xk6-amqp` está **arquivado e descontinuado desde jun/2026**, então fica de fora. [E5, E6]
  - **Redis Streams: k6 com `k6/x/redis`** (extensão oficial, resolvida automaticamente a partir do k6 v1.2). O cliente não tem método de stream, mas tem `sendCommand(command, args)` genérico, que serve para `XADD`. *Não verificado*: a doc não cita `XADD` explicitamente, então confirmar num spike. [E7, E8, E9]
- **vegeta** é uma alternativa sem script para HTTP a taxa constante, mas o k6 já cobre esse caso e ainda escreve no Redis. **ghz** é só gRPC: fora, a menos que a API vire gRPC. [E10, E11]

**Método em dois testes** (síntese desta pesquisa)

1. **Capacidade por réplica (teste de drenagem).** Pré-carregar N mensagens na fila (PerfTest `--pmessages N --rate 0`, ou um loop de `XADD`), subir **uma** réplica do worker com CPU/memória limitados (`deploy.resources.limits` no compose) e medir N ÷ tempo até o lag zerar. Como não há latência envolvida, não há coordinated omission. O resultado é o teto de envios/s da réplica, com o Provedor fake numa latência fixa. [E12]
2. **Latência sob carga (modelo aberto).** k6 em `constant-arrival-rate` pela API, a 50/70/90% do teto medido no passo 1, com patamar estável de vários minutos. Conta só o patamar e descarta a rampa. O critério de "sustenta X/s" é: envios/s no Provedor = taxa alvo, **lag da fila estável (sem crescer)** e `dropped_iterations` = 0.

**Provedor fake.** Um servidor HTTP pequeno em Go (stdlib `net/http`), num container próprio, que imita `POST /emails` do Resend e devolve `{"id": "..."}`. Latência e taxa de erro vêm de env vars (ex.: `FAKE_LATENCY_MS`, `FAKE_JITTER_MS`, `FAKE_ERROR_RATE`). O ponto-chave: **o SDK do Resend já lê `RESEND_BASE_URL`** (padrão `https://api.resend.com/`). Basta apontar o Notifier existente para o fake, sem tocar no núcleo e exercitando o caminho HTTP real. [E13]
- O fake também mede a **latência ponta a ponta**: o gerador grava o instante de criação no payload, num campo que chegue ao Provedor, e o fake registra `agora − criado_em` num histograma. Num único host Docker o relógio é o mesmo. Com mais de uma máquina, sincronizar via NTP, como o PerfTest exige. [E6]
- WireMock é a alternativa sem código: atraso lognormal/uniforme e falhas de conexão. Mas é JVM, não documenta limite de throughput e não calcula a latência ponta a ponta. Use só se o fake em Go se mostrar caro. [E14]

**Métricas**

- **envios/s sustentados**: contados no Provedor fake e cruzados com os acks do worker.
- **latência ponta a ponta** (criação → Provedor): p50/p95/p99/p99.9/máx. Nunca média nem desvio-padrão. [E15]
- **latência da API**: `http_req_duration`, separada da ponta a ponta.
- **taxa de erro**: `http_req_failed`, 5xx do fake, retries.
- **lag da fila**:
  - RabbitMQ: `rabbitmq_detailed_queue_messages_ready`/`_unacked` (plugin `rabbitmq_prometheus`, porta 15692, `/metrics/detailed?family=queue_coarse_metrics`), ou `make peek`.
  - Redis: `lag` e `pending` de `XINFO GROUPS`. [E16, E17]
- **CPU/mem por container**, inclusive do gerador: `docker stats --no-stream --format json`. [E18]
- **`dropped_iterations` do k6**: precisa ser 0, senão o teste mediu o gerador. [E4]

**Armadilhas**

1. **Coordinated omission**: um gerador em modelo fechado (VUs fixos, cada um esperando a resposta) desacelera junto com o sistema e esconde as paradas. Use arrival-rate e meça a latência a partir do instante *planejado* de envio, que é o que o wrk2 faz. [E1, E15, E19]
2. **Gargalo no gerador**: no mesmo host, gerador e sistema disputam CPU. Mantenha o k6 abaixo de ~80% de CPU, use `discardResponseBodies` e aumente `ulimit -n` e a faixa de portas efêmeras. Com `preAllocatedVUs` baixo demais, o k6 não atinge a taxa. Fixar `cpus` por container deixa "por réplica" com um significado definido. [E2, E3, E12]
3. **Aquecimento**: descarte a rampa (pools de conexão, GC, caches do broker) e só conte o patamar estável. Resultado de rodada única é ruído: repita a rodada.
4. **Pool HTTP do Go**: `DefaultMaxIdleConnsPerHost = 2`, e o SDK do Resend usa um `http.Client` padrão (timeout de 1 min, sem Transport próprio). Com centenas de envios concorrentes para um único host, as conexões vão girar (TIME_WAIT). Ajuste o Transport antes de culpar o broker. [E13, E21]
5. **Log por mensagem**: hoje `cmd/main.go` loga o corpo inteiro de cada mensagem. A 10k/s isso vira gargalo de I/O e falseia o resultado (observação do código).

**`go test -bench`**: sim, mas só para micro-benchmarks do núcleo (roteamento do Dispatcher, decode do payload, render de template), sem broker nem rede. Use `b.Loop()` (Go 1.24+, o repo usa 1.26), `-benchmem`/`b.ReportAllocs()` e compare com `benchstat` usando `-count` de 10 a 20, com rodadas intercaladas. Não substitui o teste de pipeline. [E22, E23]

**Sugestões para a spec (#17), fora do escopo desta pesquisa**:
- onde mora o fake (ex.: `cmd/fakeprovider`): é ferramenta de teste, não um Provedor do serviço, então não vai em `internal/providers/notifiers/`;
- um alvo `make bench`;
- um compose de benchmark com limites de CPU.

## Evidências

- **E1** k6, open vs closed model: no modelo fechado, um sistema lento derruba a taxa de chegada, "known as coordinated omission". Os executores de modelo aberto são `constant-arrival-rate` e `ramping-arrival-rate`. https://grafana.com/docs/k6/latest/using-k6/scenarios/concepts/open-vs-closed/
- **E2** k6, `constant-arrival-rate`: `preAllocatedVUs` baixo demais "will reduce the test duration at the desired rate". O k6 ajusta os VUs até `maxVUs`. https://grafana.com/docs/k6/latest/using-k6/scenarios/executors/constant-arrival-rate/
- **E3** k6, running large tests: deixar ≥20% de CPU ociosa no gerador, `discardResponseBodies`, `ulimit -n` e portas efêmeras. Uma instância chega a ~30–40k VUs, ou até 300k req/s em alguns casos. https://grafana.com/docs/k6/latest/testing-guides/running-large-tests/
- **E4** k6, metrics reference: `dropped_iterations` = "iterations that weren't started due to lack of VUs (for the arrival-rate executors)". Também define `http_req_duration` e `http_req_failed`. https://grafana.com/docs/k6/latest/using-k6/metrics/reference/
- **E5** xk6-amqp: "archived by the owner on Jun 5, 2026", "no maintainers available", "USE AT YOUR OWN RISK!". https://github.com/grafana/xk6-amqp
- **E6** RabbitMQ PerfTest: imagem `pivotalrabbitmq/perf-test`, `--rate` por produtor, `--pmessages`, `--body`/`--body-content-type`, `--predeclared`, `--metrics-prometheus`. Entre máquinas diferentes exige `--use-millis` e relógios sincronizados (NTP). https://perftest.rabbitmq.com/
- **E7** k6, Redis Client: import `k6/x/redis`. Tem métodos de chave/lista/hash/set e `sendCommand(command, args)`. "does not expose the whole Redis API". https://grafana.com/docs/k6/latest/javascript-api/k6-experimental/redis/client/
- **E8** k6, extensions explore: `xk6-redis` é oficial. Não há extensão AMQP/RabbitMQ listada. https://grafana.com/docs/k6/latest/extensions/explore/
- **E9** k6, run extensions: resolução automática exige k6 ≥ v1.2.0, só para extensões Official/Community. Alternativa: build via imagem `grafana/xk6`. https://grafana.com/docs/k6/latest/extensions/run/
- **E10** vegeta: "constant request rate". `-rate`, `-max-workers`, relatório com p50/90/95/99 e `hdrplot`. Diz evitar coordinated omission. https://github.com/tsenart/vegeta
- **E11** ghz: "Simple gRPC benchmarking and load testing tool". https://github.com/bojand/ghz
- **E12** Compose, `deploy.resources.limits` (`cpus`, `memory`). A doc não diz se o Compose fora do Swarm respeita esses limites: conferir com `docker inspect` no spike. https://docs.docker.com/reference/compose-file/deploy/
- **E13** resend-go v3.7.0 (versão no `go.mod`): `defaultBaseURL = getEnv("RESEND_BASE_URL", "https://api.resend.com/")` e `defaultHTTPClient = &http.Client{Timeout: time.Minute}`. Há também `NewCustomClient(httpClient, apiKey)`. https://raw.githubusercontent.com/resend/resend-go/v3.7.0/resend.go
- **E14** WireMock, simulating faults: atraso fixo, lognormal ("good approximation of long tailed latencies") e uniforme, mais as falhas `CONNECTION_RESET_BY_PEER` e similares. https://wiremock.org/docs/simulating-faults/
- **E15** Gil Tene, "How NOT to Measure Latency" (QCon SF 2015): o gerador que espera a resposta sub-representa as amostras lentas. Uma parada de 100 s vira uma única amostra. A correção é preencher os intervalos perdidos, como faz o HdrHistogram. https://videog.infoq.com/downloads/pdfdownloads/presentations/QConSF2015-GilTene-HowNOTtomeasureLatency.pdf. Discussão original: https://groups.google.com/g/mechanical-sympathy/c/icNZJejUHfE
- **E16** RabbitMQ Prometheus: `rabbitmq-plugins enable rabbitmq_prometheus`, porta 15692, `/metrics/detailed?family=queue_coarse_metrics` com `rabbitmq_detailed_queue_messages_ready`/`_unacked`. https://www.rabbitmq.com/docs/prometheus
- **E17** Redis `XINFO GROUPS`: `lag` = entradas ainda não entregues ao grupo, e `pending` = entregues sem ack. O `lag` pode vir NULL após `XDEL` ou trimming entre o último entregue e o fim do stream. https://redis.io/docs/latest/commands/xinfo-groups/
- **E18** `docker stats`: CPU %, MEM USAGE / LIMIT, `--no-stream`, `--format json`. https://docs.docker.com/reference/cli/docker/container/stats/
- **E19** wrk2: "measures response latency from the time the transmission should have occurred", com HdrHistogram. https://github.com/giltene/wrk2
- **E20** Imagem Docker do k6: `grafana/k6`. https://grafana.com/docs/k6/latest/set-up/install-k6/
- **E21** Go `net/http`: `const DefaultMaxIdleConnsPerHost = 2`. https://pkg.go.dev/net/http
- **E22** Go `testing`: `B.Loop` (Go 1.24) mantém o corpo vivo contra otimização e exclui setup e cleanup do tempo. "New benchmarks should prefer using B.Loop". `ReportAllocs` ≡ `-test.benchmem`. Também documenta `RunParallel`. https://pkg.go.dev/testing
- **E23** benchstat: "Each benchmark should be run at least 10 times" (de preferência 20), com rodadas intercaladas e em máquina ociosa. https://pkg.go.dev/golang.org/x/perf/cmd/benchstat
