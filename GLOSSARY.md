# message-dispatcher

Microsserviço self-hosted de comunicação multicanal: recebe pedidos de envio e os entrega pelos meios configurados.

## Language

**Project**:
Espaço isolado de um sistema integrado dentro de uma instância: tudo o que é cadastrado ou registrado (templates, receptores, grupos, **Flows**, histórico) pertence a exatamente um **Project**, e nada é compartilhado entre **Projects**.
_Avoid_: projeto, tenant, workspace, ambiente, conta

**Project key**:
Credencial de um sistema integrado, presa a um único **Project**, com exatamente um escopo: `publish` (publicar e acompanhar o que publicou), `manage` (gerir o cadastro e consultar o histórico) ou `admin` (os dois).
_Avoid_: token, API key (sem qualificar), chave de projeto

**Instance key**:
Credencial de quem opera a instância: cria **Projects** e emite ou revoga **Project keys**, sem acesso aos dados de nenhum **Project**.
_Avoid_: admin key, master key, root key

**Channel**:
O meio pelo qual uma comunicação chega a alguém: e-mail, SMS, WhatsApp, push.
_Avoid_: canal, serviço, notifier (quando se quer dizer o meio)

**Provider**:
O serviço externo que efetivamente entrega num **Channel** (ex.: Resend para e-mail). Escolhido por configuração, invisível para quem pede o envio.
_Avoid_: provedor, channel (quando se quer dizer o serviço), serviceName

**Event**:
Um fato ocorrido no sistema de quem integra, informado ao serviço com nome e dados (ex.: `nps.requested`).
_Avoid_: evento, flow, gatilho

**Flow**:
Regra cadastrada que reage a um **Event**, definindo quem recebe, por quais **Channels** e com qual template. Um **Event** pode acionar zero ou mais **Flows**.
_Avoid_: fluxo, event, workflow, automação
