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
Rota de entrega nomeada e configurada num **Project** (ex.: `email`, `resend`, `sendgrid`), ligada a exatamente um **Provider**, à configuração e às credenciais que ele exige, e ao rótulo de **Address** que lê. O nome é escolhido pelo **Project** e nunca muda; o serviço não sabe que meio (e-mail, SMS) há por trás dele.
_Avoid_: canal, meio, serviço, notifier

**Provider**:
O serviço externo que efetivamente entrega (ex.: Resend), e a integração com ele embutida no serviço, que sabe qual **Address**, qual conteúdo e qual configuração de **Channel** a entrega exige. Um **Channel** aponta para um **Provider**; vários **Channels** podem apontar para o mesmo.
_Avoid_: provedor, channel (quando se quer dizer o serviço), serviceName

**Publication**:
O que um sistema integrado publica para o serviço, pela API ou direto na fila: um **Event** ou uma **Direct message**. Cada **Delivery** nasce de exatamente uma **Publication**.
_Avoid_: mensagem, message, payload, job, request

**Event**:
Um fato ocorrido no sistema de quem integra, informado ao serviço com nome, dados e, se quiser, os **Recipients** (ex.: `nps.requested`).
_Avoid_: evento, flow, gatilho

**Flow**:
Regra cadastrada que reage a um **Event** enviando um **Template**, por todos os **Channels** dele, aos **Recipients** do **Event** e aos **Groups** que o **Flow** fixar, se fixar algum. Um **Event** pode acionar zero ou mais **Flows**.
_Avoid_: fluxo, event, workflow, automação

**Flow run**:
O acionamento de um **Flow** por um **Event**, com desfecho próprio: expandido para a audiência ou barrado antes de gerar qualquer **Delivery**.
_Avoid_: execução, disparo, trigger

**Recipient**:
A pessoa a quem um envio se dirige, conhecida pelos seus **Addresses** e, se cadastrada no **Project**, pelo identificador escolhido pelo sistema integrado.
_Avoid_: receptor, destinatário, subscriber, contact, user

**Address**:
O identificador de alguém sob um rótulo escolhido pelo **Project** (ex.: `email`, `phone`): o e-mail, o telefone. Um **Recipient** tem no máximo um **Address** por rótulo, e cada **Channel** lê um rótulo.
_Avoid_: contato, endereço, handle

**Group**:
Conjunto nomeado de **Recipients**, de membros explícitos. Um **Recipient** pode estar em vários **Groups**.
_Avoid_: grupo, lista, topic, segment, audience

**Template**:
Conteúdo cadastrado num **Project** que declara os **Channels** a que se aplica, com exatamente um conteúdo para cada um deles. Toda edição cria uma nova versão, que nunca muda, e cada **Delivery** de um **Flow** sabe por qual versão foi feita.
_Avoid_: modelo, layout

**Delivery**:
Uma comunicação para um **Recipient** por um **Channel**, com destino e desfecho próprios.
_Avoid_: envio, message, notification, send

**Attempt**:
Uma chamada ao **Provider** para realizar uma **Delivery**, com resultado próprio. Uma **Delivery** tem uma ou mais **Attempts** e um número máximo delas.
_Avoid_: tentativa, retry, try, envio

**Delivery report**:
Fato que um **Provider** informa sobre uma **Delivery** depois de aceitá-la: entregue, devolvida, recusada ou marcada como spam. Não muda o desfecho da **Delivery**, só se soma a ele.
_Avoid_: evento, webhook, status, callback, notificação

**Direct message**:
Pedido de envio que traz o conteúdo e os **Recipients** inline, sem **Template** nem **Flow**.
_Avoid_: mensagem direta, envio avulso, transactional
