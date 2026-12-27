# Configuração de Project gerida pela API, pronta para uma UI futura

Toda a gestão do serviço vai ganhar uma UI: **Projects**, **Project keys** e **Instance keys**, cadastro, e também as credenciais de integração de cada **Channel** (as chaves dos **Providers**). A UI não entra no v2, mas o v2 é desenhado para ela. Por isso, o que um Project configura mora no banco e é gerido pela API, nunca só por env var ou arquivo, e a UI será apenas mais um cliente dessa API. Env vars ficam com a infraestrutura (banco, broker, segredo de cifragem) e com o bootstrap.

## Consequences

- **Credenciais de Provider saem das env vars.** Hoje `RESEND_API_KEY` e `EMAIL_FROM` são globais. No v2 passam a ser configuração por Project, gravada no banco e gerida pela API. Elas são cifradas como descreve o ADR 0006, e não há Channel padrão da instância: um Project sem Channels tem todas as Deliveries `failed` com `channel_not_configured`.
- **As Instance keys moram no banco**, apesar de nascerem por um subcomando de CLI (bootstrap e acesso de emergência). Assim a gestão delas pela API pode chegar junto com a UI, sem migração.
- **Login de humanos fica para o esforço da UI.** No v2 só há chaves de máquina.
