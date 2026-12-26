# message-dispatcher

Microsserviço self-hosted de comunicação multicanal: recebe pedidos de envio e os entrega pelos meios configurados.

## Language

**Project**:
Espaço isolado de um sistema integrado dentro de uma instância: tudo o que é cadastrado ou registrado (**Templates**, **Recipients**, **Groups**, **Flows**, histórico) pertence a exatamente um **Project**, e nada é compartilhado entre **Projects**.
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
Um fato ocorrido no sistema de quem integra, informado ao serviço com nome, dados e, se quiser, os **Recipients** (ex.: `nps.requested`).
_Avoid_: evento, flow, gatilho

**Flow**:
Regra cadastrada que reage a um **Event** enviando um **Template**, por todos os **Channels** dele, aos **Recipients** do **Event** e aos **Groups** que o **Flow** fixar, se fixar algum. Um **Event** pode acionar zero ou mais **Flows**.
_Avoid_: fluxo, event, workflow, automação

**Recipient**:
A pessoa a quem um envio se dirige, conhecida pelos seus **Addresses** e, se cadastrada no **Project**, pelo identificador escolhido pelo sistema integrado.
_Avoid_: receptor, destinatário, subscriber, contact, user

**Address**:
O identificador de alguém num **Channel**: o e-mail, o telefone. Um **Recipient** tem no máximo um **Address** por **Channel**.
_Avoid_: contato, endereço, handle

**Group**:
Conjunto nomeado de **Recipients**, de membros explícitos. Um **Recipient** pode estar em vários **Groups**.
_Avoid_: grupo, lista, topic, segment, audience

**Template**:
Conteúdo cadastrado num **Project** que declara os **Channels** a que se aplica, com exatamente um conteúdo para cada um deles.
_Avoid_: modelo, layout

**Delivery**:
Uma comunicação para um **Recipient** por um **Channel**, com destino e desfecho próprios.
_Avoid_: envio, message, notification, send

**Direct message**:
Pedido de envio que traz o conteúdo e os **Recipients** inline, sem **Template** nem **Flow**.
_Avoid_: mensagem direta, envio avulso, transactional
