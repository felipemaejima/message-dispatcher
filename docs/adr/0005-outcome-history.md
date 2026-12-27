# O histórico guarda desfechos, não conteúdo, e o estado avança no lugar

O histórico registra o que aconteceu com cada **Publication**, **Flow run**, **Delivery** e **Attempt**, mas não o que foi enviado. Ele não guarda o conteúdo renderizado nem o `data`/`content` da Publication. Guarda o id da versão do **Template** e o valor do **Address** usado. Um HTML de ~50 KB × 86M Deliveries/dia daria ~4 TB/dia, contra 35–50 GB/dia só de desfechos. O estado da Delivery e o desfecho da Attempt são atualizados no lugar, só para a frente, e um estado final nunca muda. Rejeitamos o append-only estrito proposto pela pesquisa ("o estado é a última Attempt"): o ADR 0004 já grava a Attempt `sending` antes da chamada e o desfecho depois, e Deliveries puladas ou que falham antes do **Provider** não têm Attempt. Toda consulta de estado viraria `DISTINCT ON`.

## Consequences

- **Imutável para quem consulta.** A API não edita nem apaga histórico. Só a retenção remove.
- **O conteúdo de uma Direct message não pode ser reconstituído**, e o de um Flow só de forma aproximada, porque os `attributes` do **Recipient** podem ter mudado. Quem quiser reenviar publica de novo.
- **A retenção é da instância** (`HISTORY_RETENTION_DAYS`, padrão 30), não do **Project**: o `DROP` de partição diária corta todos os Projects de uma vez. A auditoria de cadastro fica fora das partições e não tem retenção.
- **Um Delivery report não muda o desfecho.** `sent` continua significando "aceito pelo Provider". O que o Provider informa depois (`delivered`, `bounced`, `complained`, `rejected`) preenche um timestamp próprio na Delivery, uma vez só (o primeiro vence), qualquer que seja o `status`, e nunca move o `status`. Assim, o worker continua sendo o único escritor do estado, e um report fora de ordem ou duplicado não desfaz nada.
- **Tuplas mortas a ~1k/s** são o custo do `UPDATE`. Elas são contidas com HOT (sem índice em `status`) e medidas no benchmark.
