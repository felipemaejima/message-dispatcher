# Channel é uma rota configurada pelo Project, e o core não conhece o meio

Um **Channel** não é o meio (e-mail, SMS). É uma rota de entrega com nome livre, configurada por cada **Project** e ligada a exatamente um **Provider** e às credenciais dele. Um Project pode ter um único Channel `email` ou ter `resend` e `sendgrid` lado a lado, para distribuir por custo. Quem publica escolhe o Channel pelo nome. O core trata o conteúdo e o **Address** como opacos: quem sabe o que uma entrega exige (`subject`, `html`, um e-mail válido) é a integração do Provider, e cada Channel lê um Address por um rótulo do Project (`email`, `phone`). Rejeitamos a alternativa óbvia, uma lista fixa de meios no código com o Provider escolhido por configuração e invisível para quem publica, porque ela impede dois Providers do mesmo meio num Project e obriga o core a conhecer cada meio.

## Consequences

- **O nome do Channel é dado do Project, não do código.** Um nome bem formado mas não configurado não invalida a **Publication**: só faz falhar a **Delivery** daquele Channel, como integração não configurada.
- **A validação do conteúdo sai do core.** No Template, ela acontece no cadastro, contra o Provider do Channel, e de novo no envio, contra o Provider atual, porque o Channel pode ter sido repontado. Na Direct message, acontece no worker, e uma recusa faz falhar só a Delivery daquele Channel.
- **O Address é indexado por rótulo, não por Channel.** Assim, trocar `sendgrid` por `resend` não deixa o cadastro de Recipients sem Address.
- **Escolher o Channel é papel de quem publica.** O serviço não roteia sozinho por peso, fallback ou custo no v2.
- **Trocar de Provider ou de conta é repontar o Channel.** Quem opera troca o Provider ou as credenciais do Channel, e nem os Templates nem quem publica mudam. É esse o failover do v2: manual, valendo no worker em até 30 s. Para refazer uma entrega por outro Channel, quem integra consulta no histórico a Delivery `failed`, ou a que tem `bounced_at`/`rejected_at`, e publica uma Direct message, ou um Event próprio cujo Flow usa só o Channel reserva. Republicar o Event original duplicaria o que já saiu.
