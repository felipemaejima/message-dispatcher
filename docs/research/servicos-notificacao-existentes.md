# Serviços de notificação self-hosted existentes: modelo de domínio e lições

Pesquisa do ticket [#5](https://github.com/felipemaejima/message-dispatcher/issues/5), filho do mapa #1. Fontes primárias: documentação oficial e código-fonte de Novu, Notifuse, listmonk e Dittofeed, mais o Apprise como contraponto sem estado. Consulta em 2026-12-26.

O `GLOSSARY.md` ainda não existe. Os termos da coluna "Nosso termo" vêm do mapa #1 (**Canal** ≠ **Provedor**, **Evento** ≠ **Fluxo**) e serão fixados no ticket #10. "Envio" aqui quer dizer uma mensagem, para um receptor, por um Canal.

## Resposta

### Mapa de conceitos

| Nosso termo | Novu | Notifuse | listmonk | Dittofeed |
|---|---|---|---|---|
| Receptor | Subscriber: `subscriberId` definido pelo cliente, `email`, `phone`, `deviceTokens`, `webhookUrl`, `data` livre | Contact: o e-mail **é** a identidade; `external_id` não é único | Subscriber: `email` UNIQUE, `attribs` JSONB, `status` enabled/disabled/blocklisted | User (via `identify`) |
| Grupo | Topic: `topicKey` imutável, assinaturas adicionadas via API | List (inscrição com status) + Segment (regras AND/OR, recalculado) | List (opt-in simples ou duplo) | Segment |
| Template | Conteúdo **por step**: cada step de Canal tem o seu | Template só de e-mail, versionado. A notificação mapeia Canal → template | Template `campaign`, `campaign_visual` ou `tx` | Um tipo de template por Canal (e-mail, SMS) |
| Evento | Trigger/Event: `name`, `to`, `payload`, `transactionId` | Chamada `transactional.send`, ou evento de timeline (para Automations) | Chamada `POST /api/tx` | Evento `track` |
| Fluxo | Workflow: steps de Canal + steps de ação (delay, digest), com condições | Transactional notification (1:1), Broadcast (lista) ou Automation (multi-step) | Campaign (para listas) | Journey |
| Canal | Channel: email, in-app, SMS, push, chat | `channel` (só `email` implementado) | Messenger: e-mail ou webhook externo | Canal (e-mail, SMS, push, webhook) |
| Provedor | Provider + Integration (instância com credenciais; uma primária por Canal para e-mail/SMS) | Email provider com papel *marketing* ou *transactional* | Servidor SMTP / messenger | Provider |
| Envio | Message (status próprio), filho de Notification (1 Evento × 1 Subscriber) | Linha em `message_history` (1 por mensagem, coluna `channel`) | **Nenhum registro** para transacional | Delivery |
| Histórico | Activity Feed / Notifications API + execution details | Logs → Messages | Só contadores de campanha | Deliveries |
| Opt-out | Preferências em 3 níveis + workflow `critical` | Status por lista (Active, Pending, Unsubscribed, Bounced, Complained) | Status da inscrição (`unsubscribed`) + `blocklisted` | (não verificado) |
| Idempotência | `transactionId` (dedup no processamento) + header `Idempotency-Key` | `external_id` único no histórico | (nenhuma) | (não verificado) |

### O que copiar

1. **Pai e filho no histórico.** Um registro por Evento × Receptor e, abaixo dele, um Envio por Canal com status próprio (Novu Notification → Message; Notifuse `message_history` com `channel`). É isso que torna a resposta a "o que aconteceu com esta mensagem?" confiável.
2. **Status de ciclo de vida explícito, com `skipped`.** O enum do Novu (`pending, sent, errored, skipped, canceled, merged, delivered, interacted`) cobre o caso em que falta o contato: o step de e-mail sem endereço vira `skipped` com o motivo `USER_MISSING_EMAIL`, e os outros steps seguem, porque são independentes. O Notifuse guarda um timestamp por evento do Provedor (`delivered_at`, `bounced_at`…), o que facilita absorver webhooks depois.
3. **Template com variante por Canal.** Nenhum dos quatro renderiza um corpo único para n Canais. Notifuse: `channels: map[Canal]{template_id, settings}` dentro da notificação. Novu: um template por step. Dittofeed: um tipo por Canal. O nosso "um template para n Canais" fica melhor como um template lógico com uma variante por Canal (decisão do #10).
4. **Receptor com identidade própria, separada dos contatos.** O `subscriberId` do Novu, com e-mail, telefone e tokens como atributos, serve ao multicanal. Notifuse e listmonk usam o e-mail como chave, e isso só funciona porque eles são, na prática, só e-mail.
5. **Upsert na hora do Evento, e envio sem cadastro.** No Novu e no Notifuse o objeto do receptor no Evento cria ou atualiza o cadastro. O modo `external` do listmonk envia para o endereço sem consultar a base. Isso mantém viva a mensagem direta ao lado dos Fluxos.
6. **Idempotência na borda da API.** O próprio Novu avisa que `transactionId` "is not a substitute for idempotency" e manda usar o header `Idempotency-Key`. O Notifuse resolve com `external_id` único na tabela de histórico.
7. **Canal ≠ Provedor, com credenciais por instância.** O Novu separa Channel, Provider e Integration. O Notifuse dá papéis aos Provedores (marketing/transacional). Os dois confirmam a distinção do nosso glossário.
8. **Flag `critical` que ignora o opt-out** (Novu), para mensagens como reset de senha, quando entrarem as preferências.

### O que evitar (complexidade que não precisamos agora)

1. **Motor de workflow com estado** (delay, digest, branches, A/B). Ele exige infraestrutura de execução durável: o Dittofeed sobe Temporal + Postgres + ClickHouse + MinIO, e o Novu, API + Worker + WS + Dashboard com MongoDB, Redis (com AOF) e S3. O nosso Fluxo pode ser um mapeamento sem estado: Evento → grupo + Canais + template.
2. **Preferências em 3 níveis** (padrão do workflow, global do receptor, por workflow × Canal). Para começar, basta opt-out por receptor (e por Canal, se preciso) + `critical`. O resto fica para o ticket de preferências.
3. **Recursos de marketing**: segmentos por regras recalculados, double opt-in, broadcasts com A/B, rastreio de abertura/clique, editor visual (Notifuse, listmonk, Dittofeed).
4. **Inbox in-app** com WebSocket e estados `read/seen` (Novu).
5. **Topics com condições JSON Logic e Context por assinatura** (Novu). Uma lista estática de membros já entrega o "grupo".
6. **Banco por workspace** (Notifuse cria um `notifuse_ws_*` para cada workspace). Tenancy fica para o ticket próprio.
7. **Canal via webhook sem retorno de status** (messenger do listmonk): o envio vira "fire and forget".

### Que dor eles resolvem que "fila → envio" não resolve

- **Audiência por nome**: quem publica diz "grupo X" ou "receptor 42" em vez de mandar endereços em toda mensagem (Topic, List).
- **Conteúdo fora do chamador**: templates editáveis e versionados (o Notifuse grava a versão usada em cada envio).
- **Multicanal com contato ausente tratado** (`skipped` por Canal, sem derrubar o resto).
- **Histórico consultável** por receptor e por mensagem, com status do Provedor. O contraexemplo é o listmonk: no transacional, uma falha só vai para o log (`a.log.Printf("error sending message ...")`) e não fica registro do envio. É exatamente o buraco do nosso serviço atual.
- **Opt-out e deduplicação** num lugar só.

## Evidências

### Novu (MIT + pastas enterprise com licença comercial)

- Subscriber: `subscriberId` único por ambiente, campos `email`, `phone`, `firstName`, `locale`, `data` livre, `deviceTokens` (máx. 100 por Canal) e `webhookUrl`. É criado na hora pelo objeto `to` do trigger, antes pela API ou em lote (500). https://docs.novu.co/platform/concepts/subscribers
- Workflow: identificador imutável. Os steps são independentes ("if one step fails, others can still succeed"). Há steps de Canal e de ação (delay, digest). Os templates são definidos por step. Os steps aceitam condições sobre o payload e o subscriber. https://docs.novu.co/platform/concepts/workflows
- Topic: `topicKey` único e imutável. Assinaturas via `POST /v2/topics/{topicKey}/subscriptions`, com condições JSON Logic e Context opcionais. O trigger aceita `to: {type: Topic}`. https://docs.novu.co/platform/concepts/topics
- Preferências: três níveis, "the most specific preference that defines a channel takes precedence". Workflows `critical` ignoram as preferências do subscriber. https://docs.novu.co/platform/concepts/preferences
- Notification é "the container for all activity triggered by a single event for a single user". Job é um step executado. Message é o conteúdo num Canal, com ID e status próprios. https://docs.novu.co/platform/concepts/notifications
- Channel, Provider e Integration ("your instance of that provider, configured with the necessary credentials"). E-mail e SMS têm uma integração primária. Push e chat usam todas as ativas em paralelo. https://docs.novu.co/platform/concepts/integrations
- Trigger: `name`, `to` (até 100), `payload`, `overrides`, `transactionId`, `actor`, `context`. O `transactionId` deduplica no processamento e "is not a substitute for idempotency". Para isso, usar `Idempotency-Key`. https://docs.novu.co/api-reference/events/trigger-event
- Enum de ciclo de vida: `pending, sent, errored, skipped, canceled, merged, delivered, interacted`. https://github.com/novuhq/novu/blob/next/packages/shared/src/entities/workflow-run/delivery-lifecycle-status.enum.ts
- E-mail sem endereço: registra `SUBSCRIBER_MISSING_EMAIL_ADDRESS` nos execution details e retorna `SKIPPED` / `USER_MISSING_EMAIL`. https://github.com/novuhq/novu/blob/next/apps/worker/src/app/workflow/usecases/send-message/send-message-email.usecase.ts
- Self-hosting: serviços API, Worker, WS e Dashboard. Exige Redis ("jobs that are lost from Redis are never delivered"), MongoDB e storage S3. A edição Community não tem webhooks de saída `message.*` nem RBAC. https://docs.novu.co/community/self-hosting-novu/overview
- Licença: arquivos `LICENSE-MIT` e `LICENSE-ENTERPRISE` na raiz. https://github.com/novuhq/novu

### Notifuse (Go + PostgreSQL; BSL 1.1 desde a v40, AGPL até a v39)

- Workspace é um tenant isolado. O contato é identificado pelo e-mail, e o `external_id` não é único. Cada contato tem um status por lista. Segmentos são regras recalculadas. O template é MJML + Liquid, versionado, e cada envio grava a versão. Três formas de envio: Broadcast, Transactional e Automation. A doc cobre só e-mail. Os Provedores têm papel marketing ou transactional. https://www.notifuse.com/docs/concepts/
- Envio transacional: `POST /api/transactional.send` com `notification.id`, `contact` (cria ou atualiza), `data` (não é salvo no contato), `channels` ("Must include 'email'") e `external_id` ("sent only once"). https://www.notifuse.com/docs/features/transactional-api/
- `TransactionalNotification.Channels` é `map[TransactionalChannel]ChannelTemplate{TemplateID, Settings}`. O único Canal definido é `email`. https://github.com/Notifuse/notifuse/blob/main/internal/domain/transactional.go
- `MessageHistory`: `external_id` (idempotência), `contact_email`, origem (`broadcast_id`/`automation_id`/`transactional_notification_id`), `template_id`, `channel` ("email, sms, push, etc."), um timestamp por evento (`sent_at`, `delivered_at`, `failed_at`, `opened_at`, `clicked_at`, `bounced_at`, `complained_at`, `unsubscribed_at`). https://github.com/Notifuse/notifuse/blob/main/internal/domain/message_history.go
- A fila fica no próprio Postgres: `EmailQueueEntry` com `status` (pending/processing/failed/paused), `priority`, `attempts`, `max_attempts`, `next_retry_at`, `last_error`. https://github.com/Notifuse/notifuse/blob/main/internal/domain/email_queue.go
- Stack: Go em camadas domain/service/repository/http, PostgreSQL 17+, Docker Compose, um banco por workspace (`notifuse_ws_*`). Credenciais de Provedor cifradas com `SECRET_KEY`. https://github.com/Notifuse/notifuse

### listmonk (Go + PostgreSQL, binário único, AGPL v3)

- Conceitos: subscriber (e-mail + nome + atributos JSON), list (opt-in simples ou duplo), status de inscrição `unconfirmed`/`confirmed`/`unsubscribed`, campaign para listas, template reutilizável, messenger para Canais fora do e-mail. https://listmonk.app/docs/concepts/
- Esquema: `subscribers.email TEXT NOT NULL UNIQUE`, `subscriber_status ('enabled','disabled','blocklisted')`, `template_type ('campaign','campaign_visual','tx')`. Não há tabela de mensagens enviadas, só `campaigns`, `campaign_views`, `link_clicks` e `bounces`. https://github.com/knadh/listmonk/blob/master/schema.sql
- `POST /api/tx`: `template_id` obrigatório, `data`, `messenger` (padrão `email`), `subscriber_mode` `default` (o receptor precisa existir), `fallback` ou `external` (sem consulta à base). https://listmonk.app/docs/apis/transactional/
- O handler transacional chama `manager.PushMessage(msg)` e, se falhar, só faz `a.log.Printf(...)`. Não grava o envio. https://github.com/knadh/listmonk/blob/master/cmd/tx.go
- Messenger: um POST JSON para um serviço externo, que deve responder `200 OK`. Endereços de outros Canais (telefone, token FCM) vivem nos `attribs` do subscriber. Não há retorno de status de entrega. https://listmonk.app/docs/messengers/
- Stack: Go + Vue, PostgreSQL como único datastore, binário único. https://github.com/knadh/listmonk

### Dittofeed

- Plataforma de engajamento omnichannel com Journeys (gatilho por evento, branches) e Broadcasts. https://docs.dittofeed.com/introduction
- "One template type is provider per channel" (e-mail e SMS), renderizado com Liquid sobre as propriedades do usuário. https://docs.dittofeed.com/resources/templates
- O compose "lite" sobe Temporal, Temporal UI, Postgres, ClickHouse e MinIO. https://github.com/dittofeed/dittofeed/blob/main/docker-compose.lite.yaml

### Apprise (contraponto sem estado)

- Uma URL por serviço (`mailto://`, `tgram://`, …) e tags para agrupar destinos. Não tem banco, receptores nem histórico: por padrão roda só em memória. Mostra o limite do modelo "fila → envio": roteia bem, mas não sabe responder o que foi entregue. https://github.com/caronc/apprise
