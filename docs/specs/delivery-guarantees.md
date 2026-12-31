# Spec: delivery-guarantees

Status: implementada

Quinta das 12 specs do v2, depois de [`direct-message`](direct-message.md). Ela troca os interinos de `direct-message` pelas garantias do [ADR 0004](../adr/0004-application-owned-retry.md):
- o desfecho `retry(causa)` do handler e a topologia com delayed retry e `delivery-limit` explícito;
- o retry por Delivery: 8 Attempts, o status `retrying` e o máximo de Attempts próprio do Provider;
- a pausa do consumo numa pane de Postgres;
- o rate limit por Channel, com o adiamento acima de 5 s;
- o `Idempotency-Key` em `POST /v1/direct-messages`.

Quem usa: o sistema integrado, que publica com uma Project key `publish` ou `admin` e refaz um POST sem medo de duplicar, e quem gere o Project com `manage`, que define a taxa de cada Channel e vê no histórico as Deliveries em `retrying`. Quem opera a instância vê a fila crescer numa sobrecarga e o worker pausar numa pane de Postgres.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Publication**, **Delivery**, **Attempt**, **Channel**, **Provider**). Nenhum termo novo. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Garantias de entrega: retry, DLQ, idempotência e falha parcial](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529), com o [ADR 0004](../adr/0004-application-owned-retry.md), e a [pesquisa de Redis Streams vs RabbitMQ](https://github.com/felipemaejima/message-dispatcher/blob/research/redis-streams-vs-rabbitmq/docs/research/redis-streams-vs-rabbitmq.md);
- [Channels e credenciais de Provider por Project](https://github.com/felipemaejima/message-dispatcher/issues/19#issuecomment-8124735519), para a taxa no cadastro do Channel;
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421), para o `Idempotency-Key`;
- [Contrato de telemetria: logs, métricas, tracing e health de API e worker](https://github.com/felipemaejima/message-dispatcher/issues/20#issuecomment-8125158539), para a causa do `retry` e os níveis de log;
- [Deploy: Compose em prod e Kubernetes opcional](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185) e [Plano de benchmark e metas de escala](https://github.com/felipemaejima/message-dispatcher/issues/17#issuecomment-8123390791);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e a [resolução de `direct-message`](https://github.com/felipemaejima/message-dispatcher/issues/31#issuecomment-8129179492).

## Tickets

Quatro fatias, nesta ordem. A primeira é a base das outras, e as três seguintes são independentes entre si:
1. **Retry por Delivery**: o desfecho `retry(attempt, n)`, os argumentos novos da fila, o status `retrying` e o máximo de Attempts do Provider.
2. **Pausa por pane de Postgres**: `retry(postgres)` e a retomada do consumo.
3. **Rate limit por Channel**: token bucket, reserva antes da primeira transação e `retry(rate_limit)`.
4. **`Idempotency-Key`**: a migration, o port e o fluxo na API.

## Desfechos do handler

### Port `Consumer`

A assinatura de [`direct-message`](direct-message.md#port-consumer-v2) não muda. O `domain.Outcome` ganha o `retry(causa)`, e o `requeue` fica para a sobra do SIGTERM e para a falha ao publicar um lote:

| Desfecho | Quando | RabbitMQ | `outcome` em `telemetry` |
|---|---|---|---|
| `ack` | todas as Deliveries estão finais | `basic.ack` | `ack` |
| `retry(attempt, n)` | ao menos uma Delivery foi para `retrying` nesta volta; `n` é o maior número de Attempt entre elas | `basic.reject` com requeue se `n` > `x-delivery-count`, senão `basic.nack` com requeue (ver [abaixo](#retryattempt-n-reject-ou-nack)) | `retry` |
| `retry(rate_limit)` | nenhuma Delivery foi para `retrying` e ao menos uma foi adiada pelo bucket | `basic.nack` com requeue | `deferred` |
| `retry(postgres)` | uma falha transitória de Postgres no handler; as demais vão para a dead-letter como `postgres_error` (ver [Pausa](#pausa-por-pane-de-postgres)) | `basic.nack` com requeue, e o consumo pausa | `requeued` |
| `requeue` | sobra do SIGTERM; ou, na expansão do Event, um lote que o broker não confirmou (confirm negativo, sem rota, timeout de 5 s no confirm), e a volta reexpande o Event inteiro ([`flows`](flows.md#ordem)) | `basic.nack` com requeue | `requeued` |
| `dead_letter(reason)` | como em `direct-message` | como em `direct-message` | `dead_letter` |

- **Precedência**, quando uma volta mistura casos: `retry(postgres)` > `retry(attempt, n)` > `retry(rate_limit)` > `requeue` > `ack`. Uma Delivery adiada numa volta que também teve `retrying` volta junto, com o atraso do `retry(attempt, n)`.
- Um desfecho por Publication: o broker devolve a mensagem inteira, e o worker relê o estado no histórico na volta seguinte, como em `direct-message`.
- **Por fila**: o adapter RabbitMQ consome a normal e a [`bulk`](flows.md#fila-bulk), cada uma no seu canal, e o desfecho se aplica no canal de onde a mensagem veio. O `reject` e o `nack` com requeue a devolvem à própria fila, com o delayed retry dela, e o `dead_letter` publica na `.dead`, única. O `retry(postgres)` em qualquer das duas pausa as duas.
- **`n` é neutro de broker**: o adapter RabbitMQ o compara com o `x-delivery-count`, e o adapter Redis calcula o atraso direto dele, como nos [Desfechos de `redis-broker`](redis-broker.md#desfechos).

### Topologia

A função de topologia de `direct-message`, chamada por `serve` e `work`, declara `MESSAGES_QUEUE` com quatro argumentos a mais:

| Argumento | Valor |
|---|---|
| `x-delayed-retry-type` | `all` |
| `x-delayed-retry-min` | `120000` (2 min) |
| `x-delayed-retry-max` | `1800000` (30 min) |
| `x-delivery-limit` | `20` |

- Os atrasos são constantes de `internal/domain` (`RetryMinDelay`, `RetryMaxDelay`), ao lado do máximo de 8 Attempts. O `delivery-limit` é constante do adapter RabbitMQ. A função recebe os três como parâmetro, para que o teste de integração use atrasos curtos.
- A `.dead` não muda.
- A `<MESSAGES_QUEUE>.bulk` de [`flows`](flows.md#topologia) é declarada com os mesmos argumentos, e o delayed retry e o `delivery-limit` valem por fila.
- **Argumentos mudam a fila**: um volume de dev com a fila declarada por `direct-message` precisa de `make down-v`. Não há release antes da `v2.0.0`.

### Delayed retry no RabbitMQ 4.3

Fatos confirmados na [doc das quorum queues](https://www.rabbitmq.com/docs/4.3/quorum-queues#delayed-retry) e no código do `rabbit_fifo` da 4.3:
- toda mensagem devolvida espera `min(min_delay × max(1, delivery-count), max_delay)` antes de voltar a ficar pronta. O `delivery-count` é o de depois do incremento;
- `basic.reject` com requeue incrementa o `delivery-count`; `basic.nack` com requeue não incrementa;
- com `all`, o `nack` também espera. Como o `delivery-count` tem piso 1 na conta, ele espera **pelo menos `min_delay`** (2 min), e mais numa Publication que já teve `reject`;
- a mensagem em espera fica na fila, fora do prefetch, e conta para os limites de tamanho da fila;
- o broker manda para a `.dead` (com `x-death` `delivery_limit`) a mensagem devolvida com `delivery-count` acima do `delivery-limit`.

Isso responde a pergunta que [Garantias de entrega](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529) deixou para a spec: o `nack` sob `all` recebe o `min_delay`, não atraso zero. E tem consequências que a resolução não citava, todas aceitas aqui:
- **todo `nack` espera pelo menos 2 min**: o adiamento por rate limit, a pausa por pane de Postgres, a sobra do SIGTERM e a Publication que volta porque o publish na `.dead` falhou;
- **um deploy atrasa em pelo menos 2 min** as Publications que cada `work` tinha em mãos (até o prefetch de 400 por réplica), além dos segundos de API fora já aceitos no [Deploy](https://github.com/felipemaejima/message-dispatcher/issues/18#issuecomment-8123900185);
- **um adiamento depois de `reject` espera mais que o mínimo**: `min_delay × delivery-count`.

A alternativa, `x-delayed-retry-type: failed`, devolveria o `nack` na hora e faria o adiamento por rate limit girar em laço quente enquanto a sobrecarga durasse.

### `retry(attempt, n)`: reject ou nack

O [ADR 0004](../adr/0004-application-owned-retry.md) mapeia o retry da aplicação para `basic.reject`. Aqui o adapter só dá `reject` quando `n` > `x-delivery-count` (ausente conta como 0), e dá `nack` no resto:
- **Por quê**: o `delivery-count` é por Publication, e as Attempts são por Delivery. O adiamento por rate limit escalona as Deliveries de um Channel em voltas diferentes, então, com `reject` sempre, cada Delivery escalonada somaria até 7 rejects. Uma Publication de 3 Recipients num Channel lento e instável passaria de 20 e iria para a `.dead` como poison, sem ser.
- **Garantia**: o `delivery-count` nunca passa do maior número de Attempt que já falhou, ou seja, 7 rejects no máximo, mais as quedas de conexão. Só um poison que derruba o worker 14 vezes vai para a `.dead`.
- **Atraso**: para uma Delivery sozinha, é o linear da resolução: 2, 4, …, 14 min, cerca de 1 h até o `failed`. Uma Delivery escalonada que falha a sua Attempt 1 depois de outra já ter chegado à 4 espera `2 × delivery-count` min, nunca menos que o linear dela.

## Retry por Delivery

### Máximo de Attempts

- O padrão é **8** por Delivery, constante de `internal/domain`.
- **O Provider pode impor um máximo menor**: a declaração `domain.ProviderFields` de [`channels`](channels.md#fields-o-que-o-provider-declara) ganha `MaxAttempts int`, com 0 significando o padrão. Não há interface nova: é um campo a mais na declaração que o `Notifier` já devolve.
- **Validação no boot**: a função de registro de Providers de `cmd/main.go` recusa um `MaxAttempts` fora de 0 a 8, e o processo não sobe. O teto de 8 mantém a folga sobre o `delivery-limit` calculada [acima](#retryattempt-n-reject-ou-nack).
- Vale o máximo do Provider **atual** do Channel, lido no cache a cada volta. Um Channel repontado para um Provider de máximo menor termina na volta seguinte as Deliveries que já passaram dele.
- O Resend, o `discord` e o `fake` declaram 0. O campo não aparece em `GET /v1/providers`.

### Status e classificação

A tabela de [Classificação do `Send`](direct-message.md#classificação-do-send) de `direct-message` troca o interino:

| Classe | Attempt | Delivery |
|---|---|---|
| sem erro | `succeeded` | `sent` |
| `permanent` | `permanent` | `failed`, `provider_rejected` |
| `transient` ou `rate_limited`, com Attempts restantes | `transient` ou `rate_limited` | `retrying`, sem `reason` |
| `transient` ou `rate_limited`, na última Attempt | `transient` ou `rate_limited` | `failed`, `attempts_exhausted` |

- Um 429 do Provider gasta uma Attempt como qualquer `transient`. O bucket nosso é que evita chegar nele.
- **Na volta**, uma Delivery em `retrying` ou `sending` ganha uma Attempt nova no primeiro toque. Com `attempt_count` igual ou acima do máximo, ela termina `failed` com `attempts_exhausted`, sem Attempt.
- Uma Delivery que esgota as Attempts não manda a Publication para a `.dead`: a Publication recebe `ack` quando todas estão finais. Quem quiser reenviar publica de novo.

## Pausa por pane de Postgres

Uma falha **transitória** de Postgres num dos quatro handlers do worker (`direct_message`, `event`, `flow_batch` e `delivery_report`) devolve `retry(postgres)`, que substitui o `requeue` imediato de `direct-message`. Qualquer outra falha de Postgres é um erro de dados e vai para a dead-letter (ver [Erro de dados](#erro-de-dados-postgres_error)): ela passa no `Ping`, e a pausa voltaria a encontrá-la a cada reentrega, para sempre.

### Transitório

O adapter Postgres marca o erro transitório com o sentinela `ports.ErrPostgresTransient`, testado por `errors.Is`, sem que tipo do pgx atravesse o port. Um helper do pacote `internal/providers/postgres` classifica o erro na saída de cada método que o worker chama (`Deliveries`, `Record`, `Reject`, `RecordReport`, `Project`, `SaveRecipients`, `RegisteredRecipients`, `ChannelsByName`, `EventFlows`, `FlowExists`, `TemplateVersion` e `Audience`), e devolve os demais erros como estão, com os sentinelas e os erros de domínio que o core já testa. É transitório:
- erro de conexão: `pgconn.ConnectError` (a senha recusada ou o banco ausente inclusive), o pool fechado, a conexão fechada pelo driver (`pgconn.ErrConnClosed`);
- erro de rede: um `net.Error`, e o `io.EOF` ou `io.ErrUnexpectedEOF` do servidor que caiu no meio da query;
- o contexto vencido (`context.DeadlineExceeded`), como o puddle o devolve ao esperar uma conexão do pool. Por `errors.Is`, um prazo vencido no meio da query conta igual;
- SQLSTATE das classes `08` (conexão), `53` (recursos: disco, memória, conexões) e `40` (deadlock e serialização), e `57P01`, `57P02` e `57P03` (desligamento e partida do servidor);
- o Recipient apagado entre o `INSERT` e o lock do `save` ([`recipients-groups`](recipients-groups.md#merge-sob-lock)), uma corrida como a da classe `40`: a reentrega refaz o `save`.

Fora da lista fica todo o resto, como uma constraint violada (`23505`), uma partição ausente, um `57014` (query cancelada) ou um valor que o adapter não consegue ler.

- **Worker antes do `migrate`**: sem as tabelas, o Postgres responde `42P01` (tabela inexistente), que não é transitório, e as mensagens consumidas vão para a `.dead` como `postgres_error`, em vez de pausar o worker. Aceito: a ordem é do deploy (o Compose sobe o `work` depois do `migrate`), e o `42P01` passa no `Ping`, então pausar giraria sem fim do mesmo jeito que um erro de dados. Depois do `migrate`, as mensagens voltam republicadas da `.dead` (o replay), como em [Erro de dados](#erro-de-dados-postgres_error).

### Erro de dados: `postgres_error`

- O handler devolve `dead_letter(postgres_error)`, com log `error` `postgres failed` contendo o erro, nunca o corpo. A decisão fica no ponto único por onde passam os quatro handlers, e os brokers não mudam: o `dead_letter` já é genérico nos dois adapters.
- Sem linha em `rejected_publications`, porque gravá-la também tocaria o Postgres. A métrica `rejected_publications_total` conta `postgres_error` ([`telemetry`](telemetry.md#consumer)).
- O histórico parcial da Publication fica como está. Quem corrige a causa e republica a mensagem da `.dead` retoma pela reentrega: as Deliveries finais não são enviadas de novo.

### A pausa

1. O adapter devolve a mensagem por `nack` e cancela o consumo (`basic.cancel`) das duas filas, a normal e a [`bulk`](flows.md#port-consumer). Como o `nack` não conta, a pane não gasta Attempt nem `delivery-limit`. Depois do último desfecho, o adapter espera **1 s** antes de fechar o channel, na pausa e no SIGTERM: fechar logo depois de muitos `nack` faz o broker devolver os que ele ainda não aplicou com incremento do `delivery-count` (conferido na 4.3 com o prefetch inteiro devolvido de uma vez, a partir do 33º; 20 ms já bastavam). `// ponytail: espera fixa, sem confirmação do broker; trocar por uma barreira se o RabbitMQ der uma.`
2. Os handlers em andamento terminam como no SIGTERM: o adapter cancela o contexto deles, e cada um deixa de chamar o Provider, espera as chamadas em andamento e grava a segunda transação, que devolve `retry(postgres)` de novo se o Postgres segue fora. As Deliveries que já tinham `sending` e não chegaram a ser chamadas gastam uma Attempt sem chamar o Provider, como no SIGTERM ([`direct-message`](direct-message.md#sigterm-no-work)): uma Attempt gasta numa pane é custo interno e limitado, enquanto chamar o Provider sem poder gravar o desfecho arrisca uma duplicata, que chega ao Recipient.
3. Quando o último desfecho é aplicado, `Consume` retorna `ports.ErrConsumerPaused`, um erro sentinela ao lado do port. Se o `ctx` também acabou (SIGTERM), ele retorna nil; se a conexão caiu antes de o consumo parar, o erro da conexão, e o `work` sai com 1 como em `direct-message`; uma queda depois disso não muda o retorno, e a chamada seguinte reconecta. Um `retry(postgres)` que chega depois de o consumo parar por outro motivo também conta, porque o adapter decide depois de esperar os handlers.
4. O `work` loga `error` uma vez, sonda o Postgres com `pool.Ping` a cada **5 s**, cada sonda com prazo de 5 s, e, quando ele responde, loga `info` e chama `Consume` de novo.

- Enquanto pausado, o [`/health`](telemetry.md#health) de `telemetry` responde 503, porque o consumer não está ativo. Um SIGTERM durante a pausa sai na hora, sem nada em mãos.
- A pausa vive no `work`, em `cmd/`, onde o pool já existe. O core não ganha interface.
- As Attempts `sending` de uma Publication que voltou depois de chamar o Provider são reenviadas na volta: é a janela de duplicata do [ADR 0004](../adr/0004-application-owned-retry.md).

## Rate limit por Channel

### Bucket

- Um `rate.Limiter` de `golang.org/x/time/rate` (dependência nova, decidida em [Garantias de entrega](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529)) por (`project`, `name`) do Channel, **por réplica**, com a taxa do `rate_limit` do Channel e **burst 1**. O burst 1 espaça os envios por igual e nunca passa da taxa em nenhuma janela.
- `rate_limit` nulo é ilimitado: sem limiter, sem espera.
- O limiter vive na entrada do cache de Channels de [`channels`](channels.md#cache-de-channels-do-worker), com o horário do último envio do Channel na réplica (ver [Envio](#reserva-antes-da-primeira-transação)). Na recarga, uma taxa nova é aplicada com `SetLimit` no limiter existente, sem recriá-lo. A recarga que acha a entrada varrida por outra chamada durante a sua query reaproveita o limiter, o último envio e o semáforo que ela viu antes da query. Uma entrada varrida antes de alguém a pedir leva o limiter junto, e a próxima carga começa com o bucket cheio. `// ponytail: uma terceira chamada que perdeu a entrada já varrida cria um limiter novo, ao lado do antigo ainda em uso; varredura que poupe o limiter em uso se o benchmark acusar.`
- **Teto**: N réplicas dão N × a taxa. O README diz isso, e quem cadastra divide a taxa do Provider pelo número de réplicas. `// ponytail: bucket por réplica; limitador global se o uso pedir.`

### Reserva antes da primeira transação

O adiamento não pode gastar Attempt, e `direct-message` grava a Attempt `sending` de toda a Publication antes de chamar o Provider. Por isso a decisão do bucket vem antes da primeira transação. A ordem de [`direct-message`](direct-message.md#ordem) muda assim:

6. **Primeiro toque**, como em `direct-message`, com o máximo de Attempts [acima](#máximo-de-attempts).
7. **Reserva** (novo): para cada Channel com limiter, as Deliveries que ganhariam Attempt, na ordem do `to`, reservam um token cada (`Reserve`). Se a espera de uma reserva passa de **5 s**, ela é cancelada (`Cancel`) e essa Delivery e as seguintes do Channel ficam **adiadas**: não ganham Attempt nesta volta. Uma Delivery nova adiada não ganha linha. Uma já existente fica como está.
8. **Primeira transação**, só com as Deliveries que não foram adiadas. Se ela falha, as reservas são canceladas, e o desfecho é `retry(postgres)`, ou `dead_letter(postgres_error)` num erro de dados.
9. **Envio**: a goroutine de cada Channel espera o horário de cada reserva, toma o [semáforo](#semáforo-por-channel) e espera o último envio do Channel na réplica mais 1/taxa antes de chamar o `Send`. Ler e avançar o último envio é um passo só, sob mutex. Assim um `Send` lento atrasa os seguintes, mesmo os de outra Publication, e eles nunca saem colados. A espera real pode então passar dos 5 s do teto, que vale só para a reserva.
10. **Segunda transação**, como em `direct-message`.
11. **Desfecho** pela [precedência](#port-consumer).

- **Sempre há progresso**: a ordem do `to` adia a cauda, então cada volta envia ao menos a primeira Delivery do Channel, a não ser que outras Publications já tenham reservado os próximos 5 s do bucket.
- **O `flow_batch` de `flows`** passa pela mesma ordem e pelo mesmo desfecho, com a renderização entre a reserva e a primeira transação ([`flows`](flows.md#ordem-1)).
- O adiamento não gera linha no histórico. Ele aparece como `deferred` nas [métricas do `Consumer`](telemetry.md#consumer) e num log `warn` com `project` e `channel`, um por Channel adiado em cada volta.
- **Cancelar da última para a primeira**: o `Cancel` do `x/time/rate` não devolve os tokens que outras reservas marcaram depois da cancelada. Por isso, quando a primeira transação falha, as reservas da Publication são canceladas na ordem inversa, e a volta seguinte acha o bucket como estava, menos o token de uma reserva cujo horário já passou: o `Cancel` não devolve esse token. É o caso da primeira reserva quando ela era de espera zero e o relógio andou até a falha; a volta seguinte espera então um intervalo a mais.
- **SIGTERM durante a espera**: a goroutine do Channel para de esperar e não chama o `Send`, como em qualquer Delivery ainda não chamada. As reservas dos envios que não acontecem são canceladas da última para a primeira, como na falha da primeira transação.
- **Custo de uma Publication grande num Channel lento**: cada volta envia cerca de 5 s de taxa e espera pelo menos 2 min. A 2 envios/s, 1.000 Recipients levam umas 90 voltas, mais de 3 h, contra uns 8 min no ritmo do bucket. Numa fila com outras Publications, as voltas se intercalam e o bucket não fica ocioso. O README traz a conta. `// ponytail: teto de 5 s e atraso mínimo de 2 min; o S7 recalibra.`

### Semáforo por Channel

- Um semáforo por (`project`, `name`) do Channel, **por réplica**, para que N Publications simultâneas não abram N conexões no mesmo Channel. A goroutine do Channel o toma antes de cada `Send` e o solta logo depois. A espera nele não conta para o teto de 5 s do bucket.
- O tamanho é uma constante, **400**, igual ao prefetch calibrado ([registro](../benchmarks/2026-12-29-s1-prefetch.md)), e é o vencedor da [calibração do semáforo](benchmark.md#calibração-do-prefetch-e-do-semáforo) no S1 e no S5 ([registro](../benchmarks/2026-12-30-s5-semaphore.md)): com 200, o S1 cai a 69,5% e o S5 a 93,2% do teto com 400 (`// ponytail:` no código). O gate do benchmark (fake a 100 ms, 1.000 Deliveries/s, 1 Channel) precisa de umas 100 chamadas simultâneas no mesmo Channel, e um valor menor o derrubaria.
- Vive na entrada do cache de Channels, ao lado do limiter, e some com ela na varredura.
- Num tamanho igual ao prefetch, ele não trava nada, porque cada Publication tem uma goroutine por Channel que chama o `Send` em sequência. Ele só passaria a valer abaixo do prefetch, o que a calibração rejeitou.

## `Idempotency-Key`

Em `POST /v1/direct-messages`, com a semântica de [Garantias de entrega](https://github.com/felipemaejima/message-dispatcher/issues/13#issuecomment-8108066529) e a forma do [Contrato da API HTTP](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421), que segue o draft IETF `httpapi-idempotency-key-header`. O mesmo mecanismo vale em [`POST /v1/events`](flows.md#post-v1events), com a impressão digital sobre o `type` `event`. As outras rotas ignoram o header.

### Header

- Opcional. De 1 a 255 caracteres ASCII imprimíveis (0x20–0x7E), sem `"` nem `\`. A forma do draft, uma String de Structured Fields entre aspas, tem as aspas removidas antes. A forma crua também vale.
- Fora da regra: 400 `validation`, com `field` `Idempotency-Key` e `rule` `pattern`, junto com os outros erros do body. O header vazio e o header repetido também estão fora da regra.
- O escopo é o Project da chave: a mesma chave em dois Projects são duas chaves.
- **Impressão digital**: SHA-256 do `type` da rota (`direct_message`), um `\x00` e os bytes crus do body. Um body com os mesmos campos em outra ordem é outro body.

### Migration `004_idempotency_keys.sql`

Tabela `idempotency_keys`, sem partição:

| Coluna | Tipo |
|---|---|
| `project` | texto, FK para `projects` |
| `key` | texto |
| `fingerprint` | bytea |
| `publication_id` | uuid |
| `occurred_at` | timestamptz |
| `locked_until` | timestamptz nulo |
| `created_at` | timestamptz |

PK (`project`, `key`) e índice em `created_at`. O body não é guardado: o replay remonta o objeto com o body que chega, que tem a mesma impressão digital.

### Fluxo na API

Depois da autenticação, da validação do body (400) e do carimbo candidato com o teste de 1 MiB (413), como em [`direct-message`](direct-message.md#api-post-v1direct-messages):
1. **Chave nova**: um `INSERT` com o carimbo candidato e `locked_until` = agora + 30 s. Um `ON CONFLICT` substitui a linha só se ela tem mais de 24 h. Inseriu: publica o objeto carimbado.
2. **Chave viva**: um `UPDATE` toma a trava (`locked_until` = agora + 30 s) se a impressão digital é igual e a trava está livre ou vencida, e devolve o `id` e o `occurred_at` guardados. Tomou: remonta o objeto com eles e publica de novo.
3. **Não tomou**: impressão digital diferente responde 422; igual, com a trava tomada, responde 409. Se a linha sumiu entre o `INSERT` e a leitura que separa os dois casos (o job a apagou na virada das 24 h), ninguém está publicando: o fluxo volta ao passo 1. A volta termina, porque a linha que entra no lugar é nova e o job só apaga as de mais de 24 h.
4. **Depois do publish**, com sucesso ou não, a trava é solta (`locked_until` nulo) só se o `locked_until` ainda é o que esta requisição gravou: uma requisição que demorou mais de 30 s não solta a trava que outra retomou depois de vencida. A soltura roda num contexto que sobrevive ao cliente que desistiu. Se soltar falha, a resposta não muda, o erro vai para a linha de log do request, e a trava vence sozinha em 30 s.

- O "agora" das 24 h e dos 30 s é o relógio do processo, passado ao port, como no job de partições.
- O objeto do replay, remontado com o carimbo guardado, é byte a byte o que o original publicou. O teste de 1 MiB roda no carimbo candidato, antes da tomada, e o `occurred_at` publicado tem largura fixa (6 casas de fração, ver o [Carimbo](direct-message.md#api-post-v1direct-messages)): o candidato pesa o mesmo que qualquer replay do mesmo body, então um body aceito nunca responde 413 no replay.
- `Idempotent-Replayed: true` só sai no 202: um replay cujo publish falha responde 503 sem ele.

| Caso | Status | `type` |
|---|---|---|
| chave nova, publicada | 202 `{id, occurred_at}` + `Location` | |
| replay com o mesmo body | 202 com o mesmo `{id, occurred_at}` + `Location` + `Idempotent-Replayed: true` | |
| mesma chave, body diferente | 422 | `idempotency-key-reused` |
| mesma chave em voo | 409 | `idempotency-key-in-flight` |
| header fora da regra | 400 | `validation` |
| falha ao publicar | 503 | `unavailable` |
| Postgres fora | 500 | `internal` |

- **O replay republica sempre**, mesmo quando o original foi publicado. O worker deduplica por (`project`, `id`, `occurred_at`) e pula as Deliveries finais. Assim, o replay do cliente faz o papel de relay, sem outbox: um publish que falhou ou ficou sem confirm é refeito com o mesmo `id`.
- **Replay com o original ainda em andamento**: o worker não sabe que a Publication é um replay.
  - Se a Delivery está em `sending` (a outra cópia ainda chama o Provider), ela ganha uma Attempt nova e pode sair duas vezes. É a janela de republicação concorrente já aceita em [`direct-message`](direct-message.md#ordem), com a chave de idempotência do Provider como camada extra.
  - Se a Delivery está em `retrying`, ela é tentada na hora, sem esperar o atraso, e as duas cópias seguem na fila até a Delivery ficar final. A segunda cópia que chega depois disso recebe `ack` sem escrever nada.
  - O README recomenda repetir o POST só depois de um 5xx ou de um timeout, não para "garantir".
- **Trava com prazo, não lock de linha**: a trava de 30 s sobrevive a uma queda do `serve` sem prender a chave por 24 h, e a API não segura uma conexão do pool durante o publish no broker. Os 30 s ficam acima do timeout de 5 s do confirm.
- **Validade**: a chave vale 24 h a partir da primeira requisição. O passo 1 trata uma linha mais velha como ausente, então um replay nunca carrega um `occurred_at` com mais de 24 h, e a janela do worker (`HISTORY_RETENTION_DAYS` ≥ 1) sempre o aceita.
- **Sem o header**, um retry do cliente pode duplicar. O README avisa e recomenda o header.

### Port e limpeza

- Port em `internal/ports`, implementado em `internal/providers/postgres/`, com o fake em memória dos testes unitários como segunda implementação. Ele toma a chave (passos 1 a 3, devolvendo o carimbo, se é replay, ou um dos dois erros de `internal/domain`) e solta a trava, recebendo o mesmo "agora" da tomada: o adapter recalcula dele o `locked_until` que gravou e só solta se ele ainda está na linha.
- O job de partições e retenção de [`direct-message`](direct-message.md#job-de-partições-e-retenção) apaga também as linhas com mais de 24 h, só no tick horário, nunca no boot: o `DELETE` só recupera espaço (o `INSERT` já sobrescreve uma linha vencida), e no boot ele atrasaria o consumo. Uma linha vencida vive então no máximo cerca de 26 h, sem efeito para o cliente.
- O `DELETE` é **em lotes** de 10.000 linhas, um commit por lote, escolhidas pelo índice `idempotency_keys_created_at`, até um lote apagar menos que 10.000. Assim, um dia de chaves acumuladas (~78M linhas a 900 publicações/s) não vira uma transação longa, que seguraria o vacuum das outras tabelas e jogaria uma rajada de WAL no disco. O `DELETE` de cada lote repete o filtro `created_at < agora − 24 h` sobre as linhas que escolheu, para não apagar uma chave que o `INSERT` sobrescreveu entre a escolha e o `DELETE`.
- Os lotes rodam depois das partições, para que uma falha neles não impeça a criação delas, e **fora do advisory lock**, que o job solta antes do primeiro lote: um `work` que sobe espera o lock no boot, e não deve esperar o fim de um acúmulo de chaves. Duas réplicas podem então apagar ao mesmo tempo, sem apagar nada a mais, mas sem dividir o trabalho: o lote da segunda espera as travas de linha do da primeira, pula as linhas que ela apagou e sai curto, e o laço da segunda para. Um lote em que o filtro externo poupa uma chave sobrescrita também sai curto e para o laço. Nos dois casos, o que sobrou fica para o tick seguinte.
- Uma falha num lote para o laço e vira o log `error` do tick, como as outras falhas dele. Os lotes já commitados ficam, e o tick seguinte continua de onde parou. O log `error` não traz a contagem desses lotes.
- A contagem vai na linha de log do tick: `idempotency_keys_deleted` em `partitions maintained` é o total dos lotes da rodada, e a linha sai também quando só ela é positiva.
- O `Idempotency-Key` não entra no `audit_log`, porque a publicação não é escrita de cadastro.

## Log

Campos e níveis de [`telemetry`](telemetry.md#log). Nesta spec:
- `info`: Delivery que vai para `retrying`, retomada do consumo depois da pausa;
- `warn`: adiamento por rate limit, com `project` e `channel`; Delivery `failed` por `attempts_exhausted`;
- `error`: pausa por pane de Postgres, uma vez por pausa.

Nunca entram em log o valor do `Idempotency-Key` nem a impressão digital.

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: em `POST /direct-messages`, o parâmetro de header `Idempotency-Key`, o header de resposta `Idempotent-Replayed` e as respostas 409 e 422.
- **`docs/api/problems.md`** ganha:
  - `idempotency-key-reused` (422): a chave já foi usada com outro body neste Project nas últimas 24 h;
  - `idempotency-key-in-flight` (409): outra requisição com a mesma chave ainda está publicando. Repita em alguns segundos.

## Docs que mudam junto

- **`README.md`**:
  - o retry: 8 Attempts, de 2 a 14 min, cerca de 1 h até o `failed`, e o status `retrying` no histórico;
  - o replay com o original em andamento, que pode duplicar ou adiantar uma Delivery em `retrying`;
  - o rate limit por Channel e por réplica (N réplicas = N × a taxa), o adiamento acima de 5 s, os 2 min mínimos de cada volta e a conta da Publication grande num Channel lento;
  - o `Idempotency-Key`: como usar, o replay com `Idempotent-Replayed`, o 409 e o 422. Sai o aviso de `direct-message` de que repetir um POST pode duplicar, e entra a recomendação do header;
  - a pausa do worker numa pane de Postgres, e o atraso de pelo menos 2 min para o que estava em mãos num deploy ou numa pane;
  - o `docker compose down -v` para um volume de dev com a fila antiga.
- **[ADR 0004](../adr/0004-application-owned-retry.md)**, uma emenda nas consequências:
  - sob `delayed-retry-type: all`, todo `nack` espera pelo menos `min_delay`, inclusive o adiamento, a pausa por Postgres e a sobra do SIGTERM;
  - o retry vira `reject` só quando o número da Attempt passa do `delivery-count`, e `nack` no resto, o que limita o `delivery-count` ao máximo de Attempts menos 1, mais as quedas.
- **`docs/specs/direct-message.md`**:
  - "Falha ao publicar": a frase "Sem `Idempotency-Key`, que chega com `delivery-guarantees`, a repetição pode duplicar" passa a apontar para o `Idempotency-Key` daqui;
  - "Topologia": o `delivery-limit` deixa de ser o padrão implícito e aponta para cá;
  - "Port `Consumer` v2": a tabela ganha o `retry(causa)`, e o parágrafo "`requeue` é o interino da pane de Postgres" vira uma linha dizendo que o `requeue` ficou só para o SIGTERM;
  - "Ordem": o `Reject` que falha e a falha de Postgres em qualquer passo devolvem `retry(postgres)`, sai o `ponytail:` do requeue imediato, a linha "`sending` achada na reentrega com 8 Attempts" passa a citar o máximo do Provider, e os passos 6 a 10 apontam para a ordem nova daqui, com a reserva;
  - "Attempts e o interino até `delivery-guarantees`" vira uma linha que aponta para cá;
  - "Classificação do `Send`": a tabela troca `attempts_exhausted` (interino) por `retrying`;
  - "SIGTERM no `work`": a sobra volta por `requeue`, que espera pelo menos 2 min;
  - "Fora desta spec": saem as três linhas de `delivery-guarantees`;
  - "Critérios de aceite": os itens da classificação, do `requeue` numa falha de Postgres e da reentrega com 8 Attempts passam a descrever o comportamento daqui.
- **`docs/specs/channels.md`**:
  - "Channel": "O token bucket que o aplica é de `delivery-guarantees`" aponta para cá;
  - "`Fields`": `domain.ProviderFields` ganha `MaxAttempts`;
  - "Cache de Channels do worker": a linha do mapa de token buckets aponta para cá, com burst 1 e só o `SetLimit`;
  - "Fora desta spec": sai a linha do token bucket e do máximo de Attempts.
- **`docs/specs/foundation.md`**:
  - "Fluxo v1 até `direct-message`": os argumentos `delivery-limit` e delayed retry apontam para cá;
  - "Fora desta spec": sai a linha "Retry, rate limit e `Idempotency-Key`".
- **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.

Sem mudança no `GLOSSARY.md`, no `.env.example` nem no `payload.json`: não há termo nem variável nova, e o envelope da fila não muda.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| Cenários S5, S6 e S7, calibração do prefetch e do semáforo, recalibração do teto de 5 s | [`benchmark`](benchmark.md) |

Fora do v2: limitador global entre réplicas, reprocessar a dead-letter pela API, guardar a resposta do POST para o replay e exactly-once.

## Critérios de aceite

- No `make up`, com um Channel `fake` com `error_rate` 1, uma Direct message deixa a Delivery em `retrying` com a Attempt 1 `transient`. Trocando o `error_rate` para 0 pelo `PATCH`, a Delivery chega a `sent` com 2 Attempts depois de uns 2 min.
- Com um Channel `fake` com `rate_limit` 1, uma Direct message com 20 Recipients sai em voltas: a primeira manda umas 6 Deliveries, e as outras saem nas voltas seguintes, sem Attempt gasta pelo adiamento.
- Dois `POST /v1/direct-messages` com o mesmo `Idempotency-Key` e o mesmo body devolvem o mesmo `id`, o segundo com `Idempotent-Replayed: true`, e, com o segundo enviado depois de as Deliveries do primeiro ficarem finais, cada Delivery tem uma Attempt só. Com outro body, a resposta é 422.
- Os testes unitários provam, com os fakes em memória:
  - a classificação: `transient` e `rate_limited` com Attempts restantes viram `retrying`, e na última viram `attempts_exhausted`;
  - o desfecho: `retry(attempt, n)` com o maior número de Attempt da volta, a precedência entre os casos, e `ack` quando tudo fica final;
  - o máximo do Provider: um `MaxAttempts` 3 termina a Delivery na terceira Attempt, um Channel repontado para ele termina na volta a Delivery que já passou de 3, e o registro recusa `MaxAttempts` 9 e -1;
  - a reserva: com `rate_limit`, a cauda além de 5 s fica adiada sem linha nem Attempt, a Delivery `retrying` adiada fica como está, a primeira transação que falha e o SIGTERM durante a espera cancelam as reservas, um `Send` lento não faz os seguintes saírem abaixo de 1/taxa, nem os de outra Publication, e o Channel sem `rate_limit` nunca espera;
  - a recarga do cache aplica uma taxa nova no limiter existente e o mantém quando outra chamada varre a entrada durante a query, e o semáforo limita as chamadas simultâneas a um Channel ao seu tamanho;
  - a pausa: a falha transitória de Postgres nos quatro handlers, inclusive a do `Reject`, devolve `retry(postgres)`, e qualquer outra devolve `dead_letter(postgres_error)`, com o log `error` sem o corpo;
  - o helper do adapter Postgres classifica como transitório cada SQLSTATE da lista, o erro de rede, o EOF, o `ConnectError`, o pool fechado e o contexto vencido, e devolve como estão um `23505` e um `57014`; e cada um dos doze métodos que o worker chama devolve com o sentinela o erro de um pool fechado, sem rede, para que um método sem o helper não troque a pane por dead-letters;
  - o `Idempotency-Key`: o header fora da regra dá 400, as aspas do draft são removidas, a mesma chave em outro Project é outra chave, e o replay publica o mesmo objeto;
  - o adapter RabbitMQ, com um canal falso: `retry(attempt, n)` vira `reject` com `n` > `x-delivery-count` e `nack` com `n` ≤ `x-delivery-count`.
- O teste de integração do adapter RabbitMQ, com atrasos curtos passados à função de topologia, prova que:
  - o `reject` volta depois do `min_delay` com `x-delivery-count` 1;
  - o `nack` de uma mensagem nova volta depois do `min_delay`, sem incrementar o `x-delivery-count`;
  - com um `delivery-limit` baixo, a mensagem que passa dele cai na `.dead`;
  - `retry(postgres)` faz o `Consume` retornar `ports.ErrConsumerPaused` depois de aplicar os desfechos em andamento, com os handlers cancelados como no SIGTERM, e a mensagem volta à fila sem contar no `delivery-count`; uma queda da conexão no consumo cancela os handlers e devolve o erro da conexão.
- O teste de integração do adapter Postgres de `Idempotency-Key` prova que duas tomadas simultâneas da mesma chave dão uma vitória e um em voo, que a trava vencida é retomada e que o `Release` da requisição que perdeu a trava não solta a da que a retomou, que a linha apagada no meio da tomada volta ao passo 1, que a linha com mais de 24 h é substituída, e que o job apaga só as linhas com mais de 24 h.
- O teste de integração do adapter Postgres prova que um erro de dados real (o `Record` de uma Publication sem partição) sai sem o sentinela, e o pool fechado sai com ele.
- `make ci` passa, inclusive o drift do OpenAPI.
