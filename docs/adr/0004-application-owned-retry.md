# O retry é decidido pela aplicação, por Delivery, e o broker só dá o atraso

A unidade na fila é a **Publication** inteira, mas a falha acontece por **Delivery**. Por isso, quem decide se uma Delivery é tentada de novo é a aplicação, que conta as **Attempts** de cada Delivery no histórico. O broker só decide *quando* a Publication volta. Na nova entrega, o worker relê no histórico o estado das Deliveries, pelos ids determinísticos, e refaz só as que não chegaram a um estado final. Antes de chamar o Provider, a aplicação grava a Attempt como `sending`, e a idempotência é dela, sem depender da chave de idempotência do Provider. Rejeitamos três alternativas óbvias:
- deixar tudo na policy do broker (`delivery-limit`, delayed retry), porque o contador dele é por Publication e o Redis Streams não tem nada disso;
- republicar só as Deliveries que falharam, porque isso cria um segundo formato de mensagem na fila;
- retry em processo, porque segura o worker.

## Consequences

- **O handler do port `Consumer` devolve um desfecho**: `ack`, `retry(causa)` ou `dead_letter(motivo)`. A causa do `retry` é a nova Attempt, o adiamento por rate limit ou a pane de Postgres, e cada uma tem tratamento próprio no broker. Cada adapter implementa o atraso do seu jeito: delayed retry das quorum queues no RabbitMQ 4.3+, sorted set no Redis.
- **O `delivery-limit` do broker é só uma rede de proteção contra poison message**, e não o limite de retry. Ele precisa de folga acima do máximo de Attempts.
- **At-least-once, não exactly-once.** Uma Delivery que ficou em `sending` sem desfecho (por crash ou timeout) é reenviada, e só nessa janela pode duplicar. Há uma segunda janela: um crash na expansão de um Event pode reemitir lotes, e dois lotes com a mesma Delivery processados ao mesmo tempo enviam duas vezes. Quando o Provider aceita, o id da Delivery vai como chave de idempotência dele, como camada extra.
- **O fan-out é a exceção ao formato único.** Um Event não é entregue direto: o worker só o expande em lotes internos (`flow_batch`, um Flow e até 1.000 Recipients cada), na mesma fila, e cada lote segue as regras acima como se fosse uma Publication. A recusa a um segundo formato vale para o retry. Um Group grande precisa do lote para que o retry e o rate limit atuem sobre um pedaço, e não sobre o Group inteiro.
- **O `delivery_report` também viaja na mesma fila, mas não é Publication.** A API o publica ao receber um **Delivery report** de um Provider. Ele não gera Delivery nem Attempt, e o handler só grava o report e dá `ack`, ou `retry` por pane de Postgres. A regra do formato único continua valendo para o retry.
- **Uma Delivery que esgota as Attempts termina `failed` no histórico**, e a Publication recebe ack. A dead-letter fica só para Publication inválida e para poison.
- **Uma pane de Postgres não gasta Attempt nem `delivery-limit`**: o worker para de consumir (`basic.cancel`) e devolve o que tem em mãos com `basic.nack` com requeue, que desde o RabbitMQ 4.3 não incrementa o `delivery-count`. Fechar o canal ou a conexão incrementaria.
- **Adiar por rate limit não é falha**: a Publication adiada volta por `basic.nack`, sem gastar Attempt nem `delivery-limit`, e espera enquanto a sobrecarga durar. Se o adiamento contasse, uma sobrecarga longa mandaria Publications válidas para a dead-letter como poison.
