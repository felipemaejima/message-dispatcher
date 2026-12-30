# O `save` da Publication sobrescreve o cadastro, sem auditoria

O `save` de um Recipient numa Publication é o caminho em lote para cadastrar Recipients ([`recipients-groups`](../specs/recipients-groups.md#worker-a-direct-message-com-o-cadastro)): um upsert por Merge Patch, que cria o que falta e mescla `addresses` e `attributes` sobre o que já existe. Ele roda no worker, e a fila não autentica, então não há uma Project key para registrar como ator, e o `save` fica fora do `audit_log` ([`tenancy`](../specs/tenancy.md#audit_log)). Mantemos assim, sabendo que uma chave `publish` passa a poder trocar o Address de um Recipient já cadastrado. Rejeitamos o `save` só acrescentar (criar o que falta e preencher rótulos vazios), porque o sistema integrado perderia o jeito de atualizar um Address pela Publication e passaria a precisar de uma chave `manage` só para isso.

## Consequences

- **Uma chave `publish` vazada desvia envios futuros.** Com `{"external_id": "u1", "addresses": {"email": "atacante@x.com"}, "save": true}`, todo envio a `u1` que lê o cadastro (a Direct message sem Address inline, e os Flows e Groups de `flows`) vai para o Address trocado, e continua indo depois que a chave é revogada, até um `PATCH` corrigir.
- **Não há rastro de quem trocou.** O `audit_log` não tem a linha; a única pista é a Publication com `save` no histórico de Deliveries.
- **Regra operacional**: uma chave `publish` só vai para sistemas de confiança, no mesmo nível de quem gere o cadastro. Um serviço que só precisa publicar sem cadastrar continua com a `publish`, porque ela já manda qualquer conteúdo para qualquer Address inline; o que o `save` acrescenta é a persistência.
- **Se a rastreabilidade pesar**, o passo seguinte é uma linha no `audit_log` com o worker como ator e o id da Publication como origem, sem mudar o contrato do `save`.
