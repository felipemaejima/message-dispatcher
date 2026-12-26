# message-dispatcher

Microsserviço self-hosted de comunicação multicanal: recebe pedidos de envio e os entrega pelos meios configurados.

## Language

**Canal**:
O meio pelo qual uma comunicação chega a alguém: e-mail, SMS, WhatsApp, push.
_Avoid_: serviço, notifier (quando se quer dizer o meio)

**Provedor**:
O serviço externo que efetivamente entrega num **Canal** (ex.: Resend para e-mail). Escolhido por configuração, invisível para quem pede o envio.
_Avoid_: canal (quando se quer dizer o serviço), serviceName

**Evento**:
Um fato ocorrido no sistema de quem integra, informado ao serviço com nome e dados (ex.: `nps.requested`).
_Avoid_: fluxo, gatilho

**Fluxo**:
Regra cadastrada que reage a um **Evento**, definindo quem recebe, por quais **Canais** e com qual template. Um **Evento** pode acionar zero ou mais **Fluxos**.
_Avoid_: evento, workflow, automação
