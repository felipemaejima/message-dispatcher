# Credenciais de Channel cifradas na aplicação, com uma chave da instância

As credenciais de um **Channel** (a chave do **Provider**, um segredo de webhook) ficam no banco, geridas pela API (ADR 0002). Por isso são cifradas pela própria aplicação, com AES-256-GCM da stdlib, num blob por Channel: o objeto `credentials` inteiro, com nonce aleatório e o `project` + nome do Channel como dado associado (AAD). A chave é da instância, na env var `CREDENTIALS_KEY` (32 bytes em base64), obrigatória para `serve` e `work`. Rejeitamos o `pgcrypto`, porque a chave trafegaria no SQL e poderia cair em log ou em `pg_stat_statements`, e rejeitamos Vault ou KMS, porque são infraestrutura demais para um self-hosted em Compose.

## Consequences

- **Um dump do banco não expõe as credenciais**, e a AAD impede que quem tem acesso ao banco copie o blob de um Channel para outro ou de um Project para outro. Quem tem a `CREDENTIALS_KEY` e o banco tem tudo, como já acontece com a credencial do broker (ADR 0001).
- **A rotação é opcional e não tem id de chave por linha.** Com `CREDENTIALS_KEY_PREVIOUS` definida, a decifragem tenta a chave atual e, se a tag GCM falhar, a anterior. O subcomando `rotate-credentials` recifra tudo com a atual. Ninguém é obrigado a rotacionar.
- **Uma chave perdida ou trocada sem o procedimento não impede o boot.** As credenciais que nenhuma chave decifra deixam de valer: a **Delivery** daquele Channel termina `failed` com `channel_not_configured`, sai um log de erro sem o segredo, e um novo cadastro das `credentials` pela API resolve. Rejeitamos barrar o boot, porque um Project com a chave errada derrubaria todos os outros.
- **O segredo nunca volta pela API**, nem como máscara: a leitura traz só `credentials_updated_at`, e a auditoria o redige.
