# Multi-Project numa instância, isolado por coluna, com o broker como fronteira de confiança

Uma instância atende vários sistemas integrados. Cada um é um **Project**, e todo dado cadastrado ou registrado (templates, receptores, grupos, **Flows**, histórico) carrega o `project` e só é visível dentro dele. O isolamento é por coluna, num único banco e num único schema. Rejeitamos a alternativa de uma instância por sistema (single-tenant) porque incluir o Project depois que o histórico particionado e o payload v2 existirem é a migração mais cara do v2, e hoje custa uma coluna. Também rejeitamos um banco ou schema por Project, que multiplica migrations e conexões.

## Consequences

- **A fila não autentica.** Publicar direto no broker continua sendo um caminho oficial. Quem tem a credencial do broker pode afirmar qualquer `project` no payload, e o worker só valida que o Project existe. A credencial do broker equivale a acesso total, como a do Postgres. Rejeitamos um vhost ou usuário RabbitMQ por Project porque multiplica a infraestrutura e não tem equivalente limpo no Redis.
- **O Project entra em toda chave de deduplicação** (`project`, `id`, `occurred_at`), em que `id` é o da **Publication**, e na derivação do id da **Delivery**. Sem isso, um Project que reutiliza o `id` de outro faria o `ON CONFLICT DO NOTHING` descartar a Publication alheia.
- **O Project é um slug imutável.** É ele que vai no payload e nas chaves, então renomear não é possível.
- **Nada é compartilhado entre Projects**: não há template global, e o mesmo e-mail em dois Projects corresponde a dois receptores.
