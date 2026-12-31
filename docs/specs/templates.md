# Spec: templates

Status: implementada

Nona das 12 specs do v2, depois de [`benchmark`](benchmark.md). Ela entrega o conteúdo cadastrado:
- o recurso **Template**, com um conteúdo por Channel, versões numeradas e imutáveis e soft delete;
- a validação no cadastro: os campos declarados pelo Provider, as regras estruturais do motor e os comentários condicionais do Outlook;
- o schema `required` opcional por versão;
- a renderização e a conferência do `required`, como funções provadas por testes unitários, e o cache de versões compiladas que o worker usa;
- a recusa (409) de apagar ou repontar um Channel que a versão atual de um Template declara;
- o teto de 1.000 elementos por array e chaves por objeto em `attributes`, que limita o custo de um `range` sobre dados de quem publica.

Quem usa: o sistema integrado, que cadastra Templates com uma Project key `manage` ou `admin`, e a UI futura, pela mesma API. A `publish` não alcança as rotas. Quem envia por um Template é o Flow, que chega com [`flows`](#fora-desta-spec): esta spec não envia nada, e tudo o que ela entrega se prova sem Flow.

Termos em [`GLOSSARY.md`](../../GLOSSARY.md) (**Template**, **Channel**, **Provider**, **Recipient**, **Address**, **Flow**, **Delivery**). Nenhum termo novo. Decisões de origem, no mapa [Mapa: message-dispatcher v2 multicanal self-hosted](https://github.com/felipemaejima/message-dispatcher/issues/1):
- [Templates: renderização, variáveis e variantes por Channel](https://github.com/felipemaejima/message-dispatcher/issues/15#issuecomment-8121902503), com a emenda de [numeração](https://github.com/felipemaejima/message-dispatcher/issues/15#issuecomment-8126023081) e a [pesquisa do motor de templates](https://github.com/felipemaejima/message-dispatcher/blob/research/motor-templates/docs/research/motor-templates.md);
- [Renderização: números nos dados, custo de range aninhado e ações em comentários do Outlook](https://github.com/felipemaejima/message-dispatcher/issues/57), para os números, o teto de elementos e as tampas dos comentários condicionais;
- [Modelo de domínio: receptor, grupo, template e Flow](https://github.com/felipemaejima/message-dispatcher/issues/10#issuecomment-8101426770);
- [Contrato da mensagem na fila v2: uma mensagem para n Channels](https://github.com/felipemaejima/message-dispatcher/issues/12#issuecomment-8103531761), com o [ADR 0003](../adr/0003-project-configured-channels.md);
- [Execução de Flow e fan-out de grupos grandes](https://github.com/felipemaejima/message-dispatcher/issues/14#issuecomment-8120754248) e [Modelo do histórico e auditoria](https://github.com/felipemaejima/message-dispatcher/issues/16#issuecomment-8122291380), com o [ADR 0005](../adr/0005-outcome-history.md);
- [Channels e credenciais de Provider por Project](https://github.com/felipemaejima/message-dispatcher/issues/19#issuecomment-8124735519), para o 409 do Channel;
- [Contrato da API HTTP: recursos, erros, paginação e OpenAPI](https://github.com/felipemaejima/message-dispatcher/issues/21#issuecomment-8125991421);
- [Fatiamento final: ordem das specs e épicos](https://github.com/felipemaejima/message-dispatcher/issues/27#issuecomment-8127851248) e as resoluções de [`channels`](https://github.com/felipemaejima/message-dispatcher/issues/30#issuecomment-8128800807) e de [`benchmark`](https://github.com/felipemaejima/message-dispatcher/issues/34#issuecomment-8130413516).

## Fatias

O épico começa depois do ticket do gate de [`benchmark`](benchmark.md), que o bloqueia. São quatro tickets:

1. **Templates**: a migration `007_templates.sql`, a compilação com a validação do cadastro (`domain.CompileContent`), a validação do `required`, as sete rotas, as linhas de auditoria e a parte do OpenAPI, do `problems.md` e do README que cabe a elas.
2. **Renderização**, bloqueado pelo 1: os dados do template, o `Render`, o `MissingPaths` e o cache de versões compiladas.
3. **Channel em uso**, bloqueado pelo 1: o 409 `in-use` ao apagar ou repontar um Channel.
4. **Teto de elementos**, bloqueado pelos tickets "Recipients" e "Direct message com cadastro" de [`recipients-groups`](recipients-groups.md#fatias), já na `main`: a função `domain.CheckItemLimit` e a sua conferência nos `attributes` do envelope, nas rotas de Recipient e no `save` da Direct message.

O 2, o 3 e o 4 são independentes entre si. Cada ticket atualiza as docs que muda (ver [Docs que mudam junto](#docs-que-mudam-junto)). O 2 entrega funções sem chamador no worker até `flows`, como o cache de Channels de [`channels`](channels.md#cache-de-channels-do-worker) esperou `direct-message`.

## Template

| Campo | Regra |
|---|---|
| `key` | obrigatória na criação, slug `^[a-z0-9-]{1,64}$`, pela mesma função do slug de Project, do nome de Channel e da `key` de Group. Única entre os Templates não apagados do Project, e imutável |
| `content` | objeto do nome do Channel para o conteúdo daquele Channel, com pelo menos 1 Channel. A chave segue a regra do nome de Channel. O conteúdo é um objeto do nome do campo para a fonte do template, sempre string. Um `null` no lugar do conteúdo de um Channel ou de uma fonte responde 400 com a regra `type` no caminho dele (`content.<channel>` ou `content.<channel>.<campo>`) |
| `required` | lista opcional de caminhos (ver [Schema `required`](#schema-required)), com padrão `[]` |

- **Leitura**: `{key, version, required, content, created_at}`, onde `created_at` é o da versão. `required` é sempre uma lista, nunca `null`, e `content` volta com as fontes como foram enviadas.
- **Um conteúdo por Channel declarado**, e o Flow envia por todos eles. Os campos de cada conteúdo são os que o Provider do Channel declara em `Fields().Content` ([`channels`](channels.md#fields-o-que-o-provider-declara)), e a UI os lê em `GET /v1/providers`.
- **O Channel precisa existir** no Project no cadastro, com um Provider registrado no processo.

### Versões

- **Numeradas e imutáveis**: 1, 2, 3… Toda edição cria uma versão nova com o conteúdo inteiro, inclusive a que só troca os Channels declarados ou o `required`.
- **A numeração é por (`project`, `key`) e nunca reinicia**: depois do soft delete de `welcome` v3, o próximo `welcome` nasce em v4. Assim todo par (`key`, `version`) é único para sempre no Project, e é ele que identifica uma versão no histórico, no lote do Flow e no cache.
- **Versões nunca são apagadas**: `GET /templates/{key}/versions/{n}` lê qualquer versão que já existiu sob a `key`, inclusive das encarnações apagadas. Um lote pendente sempre lê a sua versão, e a auditoria mostra o que foi enviado.
- **Sem versão quando nada muda**: um `PUT` com `content` e `required` iguais aos da versão atual responde 200 com ela, sem versão nova e sem linha de auditoria. Assim o `PUT` repetido por um retry do cliente não infla a numeração.

### Soft delete

Apagar um Template marca o Template como apagado: ele some das rotas de leitura, de `PUT` e da listagem, e a `key` fica livre para um Template novo, com outro id interno. As versões continuam legíveis por `GET /templates/{key}/versions/{n}`. Enquanto algum Flow citar o Template, o `DELETE` é recusado com 409 `in-use` e a extensão `flows` ([Template e Group em uso](flows.md#template-e-group-em-uso)).

## Validação no cadastro

O `POST` e o `PUT` compilam o conteúdo de cada Channel por `domain.CompileContent(content, fields)`, contra o `Fields().Content` do Provider **atual** do Channel. A mesma função roda no 409 de repontar ([Channel em uso](#channel-em-uso)) e roda de novo no envio, contra o Provider atual, quando `flows` a ligar. Ela devolve todos os erros de uma vez, cada um com o caminho e a regra: primeiro os da checagem declarativa (`required` na ordem declarada, `unknown` por nome), depois os estruturais dos campos declarados, na ordem declarada, com no máximo um erro por campo.

### Campos declarados

A checagem declarativa é a função que `direct-message` já usa no `content` da Direct message ([Checagem do conteúdo](direct-message.md#checagem-do-conteúdo)):
- campo não declarado: `unknown`;
- campo `required` ausente ou vazio: `required`.

Um Channel inexistente no Project, ou com Provider fora do registro, dá `unknown` no próprio Channel (`content.<channel>`), sem checar os campos dele.

### Regras estruturais

Valem sempre, para todo campo:

| Regra | `rule` |
|---|---|
| fonte de até **64 KiB** por campo | `too_large` |
| compila: `html/template` no `kind` `html`, `text/template` nos `kind` `text` e `line` | `syntax` |
| a árvore não tem `define`, `template` nem `block` | `forbidden` |
| o pipeline do `range` é uma cadeia de campos só (`.data.items`, `$.data.items`, `$item.tags` ou `.`), nunca uma variável sozinha, um literal ou o resultado de uma função, porque desde o Go 1.22 o `range` aceita inteiro | `forbidden` |
| o orçamento de `range`: cada `range` itera até 1.000 elementos (o [teto de elementos](#teto-de-elementos)), então o corpo de um `range` sem outro `range` dentro roda até 1.000^p vezes, onde p é a profundidade dele (o `range` de fora tem p = 1). A soma disso, sobre esses `range` mais internos do campo, não passa de 1.000^**2** | `forbidden` |
| funções: os builtins menos `call`, sem função própria. Uma função desconhecida já não compila (`syntax`), e `call` é recusado na árvore | `forbidden` / `syntax` |
| no `kind` `html`, uma execução de teste com dados vazios em `io.Discard` não dá erro de escape do `html/template` | `escape` |

- **`missingkey=error`** em todo template compilado, no cadastro e no envio.
- **A execução de teste** só existe para disparar o erro de escape, que o `html/template` só calcula na primeira execução. Um erro que não é `*template.Error` do `html/template`, como uma chave ausente nos dados vazios, é ignorado nela.
- **Status**: os erros vão no 422 `invalid-configuration`, com `errors[]` de [`foundation`](foundation.md#api-regras-gerais) (`{"field": "content.resend.html", "rule": "syntax"}`). As mensagens do compilador nos erros `syntax` e `escape` vão juntas no `detail`, uma por linha, com o caminho do campo. Elas trazem a linha e o trecho da fonte, que é do próprio autor e não é dado de Recipient.
- **O orçamento conta a quantidade, não só a profundidade**: um par aninhado custa 1.000 × 1.000, e 1.000 `range` planos custam 1.000 × 1.000 também. Os dois cabem; 1.001 `range` planos não, e um par aninhado já gasta o orçamento inteiro, então um par mais qualquer outro `range` no mesmo campo (dois pares, ou um par e um `range` plano) também não. Contar só a profundidade deixaria 1.600 cópias de um par aninhado caberem em 64 KiB, com cerca de 1,6 × 10⁹ iterações por campo. O `else` de um `range` conta na profundidade de fora e no lugar do corpo, porque roda quando o corpo não roda: o `range` custa o maior dos dois. Os dois ramos de um `if` ou `with` somam. `// ponytail: os dois ramos de um if somam, embora só um rode; max se alguém bater no teto com eles.`
- Os números (64 KiB, o expoente 2 do orçamento) são constantes de `internal/domain`.

### Comentários condicionais do Outlook

O `html/template` remove todo comentário HTML, inclusive o `<!--[if mso]>…<![endif]-->` de que o e-mail depende no Outlook. Por isso, no `kind` `html`:
- **Só as tampas saem literais**. Uma tampa de abertura é `<!--[if …]>`, opcionalmente seguida de `<!-->` (`<!--[if !mso]><!-->`) ou do comentário vazio `<!-- -->`, com espaço em branco opcional dentro (`<!--[if !mso]><!-- -->`). Uma tampa de fechamento é `<![endif]-->`, opcionalmente precedida de `<!--` (`<!--<![endif]-->`). Cada tampa é trocada por uma emissão `template.HTML` com o texto exato do autor.
- **O miolo é renderizado** como o resto do HTML, com o escape por contexto do `html/template`. Assim o `href` dinâmico do botão VML do Outlook funciona e é escapado como o de um `<a>`:

  ```html
  <!--[if mso]><v:roundrect href="{{.data.link}}">Pagar</v:roundrect><![endif]-->
  ```

  Com `link` = `javascript:alert(1)`, o `href` sai `#ZgotmplZ`, como fora do comentário. Emitir o comentário inteiro literal entregaria `{{.data.link}}` cru ao Outlook, e recusar ações dentro dele impediria o botão dinâmico.
- **O miolo é fonte**: passa pelas mesmas regras estruturais e pelo mesmo `missingkey=error`.
- **A condição de uma tampa** não tem `]`, `{`, `}`, `<` nem `>`. Assim `<!--[if {{.data.c}}]>` não é tampa, a fonte nunca sai crua como `template.HTML`, e o comentário que ela abre não fecha: 422 `escape`.
- **A troca é do compilador**, depois das regras estruturais rodarem sobre a fonte original, com uma função interna que a fonte do autor não alcança. O cadastro guarda e devolve a fonte original.
- Os outros comentários continuam sendo removidos.

### Schema `required`

Lista opcional de caminhos que a versão exige nos dados, sem tipos e sem JSON Schema, para não trazer uma lib nova à fronteira de confiança:

```json
"required": ["data.order_id", "data.customer.name", "recipient.attributes.first_name"]
```

- **Caminhos aceitos**: `data.<k>(.<k>)*`, `recipient.external_id`, `recipient.attributes.<k>(.<k>)*` e `recipient.addresses.<rótulo>`, com o rótulo na regra de `address_label` de [`channels`](channels.md#channel). Cada `<k>` é um segmento não vazio, sem ponto e sem NUL. `// ponytail: chave com ponto não é expressável no caminho; sintaxe de escape se alguém precisar.`
- Caminho fora dessa forma, ou repetido, responde 400 com o `field` `required[i]`.
- **Até 1.000 caminhos**, o mesmo teto dos outros: acima, 400 com o `field` `required` e a regra `max`, sem conferir cada caminho.
- **A API não confere o schema** contra dados: ela não resolve Flows, e quem publica direto na fila não passa por ela. Não há conferência cruzada entre a árvore do template e o schema no v2.
- O que o schema faz no envio está em [Renderização](#renderização).

## Renderização

Esta seção é entregue como funções de `internal/domain` e um cache em `internal/application`, provados por testes unitários. Quem as chama é o handler do `flow_batch` de `flows`, por Recipient × Channel, logo antes de gravar a Attempt `sending`. Uma renderização que falha não cria Attempt.

### Dados do template

`domain.TemplateData(data, recipient)` monta o único formato que um template enxerga. O `recipient` é um `domain.TemplateRecipient{ExternalID, Addresses, Attributes}`, já com a regra de Address e a mescla dos `attributes` que `flows` aplica no lote:

```json
{"data": {…},
 "recipient": {"external_id": "u1", "attributes": {…}, "addresses": {"email": "a@b.com"}}}
```

- **`.data`**: o `data` do Event, inteiro.
- **`.recipient.attributes`** e **`.recipient.addresses`** (por rótulo, como em `{{.recipient.addresses.email}}`): sempre presentes, mesmo que vazios.
- **`.recipient.external_id`**: presente quando o Recipient tem um.
- Nome, id e `occurred_at` do Event ficam de fora até alguém pedir.
- **Mapas, não structs**: `map[string]any`, para que `.data`/`.recipient` funcionem em minúsculas e o `missingkey=error` valha em todo nível.
- **Números**: quem decodifica o `data` e os `attributes` usa `UseNumber`, e o `TemplateData` troca cada `json.Number` por `int64` quando o texto é um inteiro que cabe nele, e por `float64` no resto. Os dois extremos falham em casos comuns:

  | Template | `float64` | `json.Number` | inteiro → `int64` |
  |---|---|---|---|
  | `{{.data.id}}` com `1234567` | `1.234567e+06` | `1234567` | `1234567` |
  | `{{if .data.zero}}` com `0` | falso | verdadeiro | falso |
  | `{{eq .data.n 3}}` | erro | erro | `true` |
  | `{{gt .data.a .data.b}}` com 9 e 100 | `false` | `true` (texto) | `false` |
  | `{{printf "%.2f" .data.price}}` com 19.9 | `19.90` | `%!f(…)` | `19.90` |

  Um inteiro acima de `int64` cai para `float64`. `printf "%.2f"` sobre um valor inteiro dá `%!f(int64=…)`, o que o autor vê no próprio teste.
- **Cópia**: o `TemplateData` monta mapas e listas novos e não muda o `data` nem os `attributes` que recebe, porque o `data` é decodificado uma vez por lote e serve a todos os Recipients.

### `Render`

`CompiledContent.Render(data)` executa cada campo do conteúdo e devolve `map[string]string`:
- **Saída**: um writer com teto de **1 MiB** por campo. Estourar interrompe a execução com erro.
- **`line`**: CR e LF removidos depois de renderizar, contra injeção de cabeçalho, como a Direct message já faz ([`direct-message`](direct-message.md#checagem-do-conteúdo)).
- **`range` sobre número**: desde o Go 1.22, o `range` itera um inteiro, e os números inteiros dos dados viram `int64`. Sem guarda, `{{range .data.n}}{{end}}` com `n` enorme giraria sem saída, sem tocar o teto de 1 MiB nem o [teto de elementos](#teto-de-elementos). O compilador põe no pipeline de cada `range`, depois das regras estruturais e como as tampas do Outlook, uma função interna que a fonte do autor não alcança e que recusa um número: `ErrRender`.
- **Erro**: uma chave ausente (pelo `missingkey=error`), o teto estourado, um `range` sobre número ou qualquer outro erro de execução devolvem `domain.ErrRender`, sem a mensagem do motor, que traz valores dos dados. `flows` o grava como `failed` com `render_failed`, sem retry: é a classe de falha definitiva do [ADR 0004](../adr/0004-application-owned-retry.md).
- **Valor opcional**: `{{with index .data "x"}}…{{end}}`. O `index` de uma chave ausente devolve o valor zero, sem erro, e o `with` pula o bloco. Renderizar vazio por padrão foi rejeitado, porque no `map[string]any` uma chave ausente sairia como `<no value>`.
- O teto de 1 MiB é constante de `internal/domain`.

### `MissingPaths`

`domain.MissingPaths(required, data)` devolve os caminhos do `required` que faltam nos dados do template. Falta um caminho quando um segmento não existe, quando o valor é `null`, ou quando um segmento intermediário não é objeto. Uma string vazia conta como presente.

`flows` a chama em dois momentos:
- os caminhos `data.*` na expansão, por Flow: se falta algum, aquele Flow não emite nenhum lote e vira um Flow run `blocked`;
- os caminhos `recipient.*` no lote, por Delivery, antes de renderizar: se falta algum, só aquela Delivery fica `skipped` com `missing_data`.

### Cache de versões compiladas

- Um cache em memória por réplica do `work`, com a chave (`project`, `key`, `version`, nome do Channel, Provider) e o `CompiledContent` como valor. A versão é imutável, então o cache não expira nem invalida.
- O Provider entra na chave porque o envio compila contra o Provider **atual** do Channel: um Channel repontado depois da expansão recompila, e a checagem declarativa roda de novo contra o Provider novo.
- O cache recebe o registro de Providers e só o nome do Provider: os campos contra os quais compila vêm do registro, então a chave e a compilação nunca descasam. Um Provider fora do registro dá `unknown` no próprio Channel, como no cadastro.
- Uma checagem que falha também fica no cache, para não recompilar a cada Delivery. `flows` a grava como `failed` com `invalid_content` naquele Channel.
- Cada chave compila uma vez, mesmo sob envios concorrentes, e a compilação de uma chave não espera a de outra.
- `// ponytail: cache sem teto; versões acumulam enquanto o processo vive. LRU se a memória do work crescer com o número de versões enviadas.`
- O `serve` não usa o cache: ele compila uma vez por escrita.

## Teto de elementos

Nenhum array e nenhum objeto, em qualquer profundidade, passa de **1.000** elementos ou chaves. A função `domain.CheckItemLimit(value, at)` devolve o caminho da violação, colado a `at` (o caminho do próprio valor), com a regra `too_many_items`.

- **O caminho** é o `at` seguido do caminho dentro do valor: nada para o próprio valor, depois `.chave` e `[i]`. Nos `attributes` de um Recipient, um objeto de 1.001 chaves na raiz dá `to[0].attributes` (ou `attributes` nas rotas de Recipient), e um array de 1.001 em `tags` dá `to[0].attributes.tags`.
- **Só a primeira violação**, em profundidade e por chave em ordem de bytes. As chaves são dados de quem publica, sem teto de tamanho, e cada caminho repete as chaves acima dele: listar todas as violações faria uma chave de 500 KiB sobre 250 arrays estourados virar ~100 MB de `errors[]` no 400 e na linha de `rejected_publications`. Com uma só, o caminho nunca passa do tamanho do próprio valor. Uma regra `nul` ou `range` (`domain.AttributesRule`) nos mesmos `attributes` vem sozinha, sem a conferência do teto, porque um NUL numa chave iria para o caminho.

- **Por quê**: o `range` itera arrays e mapas, e o `text/template` não aceita `context` nem gancho por iteração. Medido no Go 1.26: 16 ns por iteração vazia. Dois `range` aninhados sobre um array de 500 mil elementos (cabe em 1 MiB) levariam cerca de 1 h de CPU por Delivery, sem escrever nada, então o teto de saída não os para. Com o teto e o [orçamento de `range`](#regras-estruturais), o pior caso cai para 1.000 × 1.000 iterações, cerca de 16 ms por campo, custo que o autor escolhe e que o benchmark mede. A garantia vale para o que entra depois do teto: um Recipient gravado antes dele pode continuar acima, porque o teto só é conferido quando o patch traz `attributes` (ver abaixo), até um `PATCH` ou `save` com `attributes`. `flows` renderiza sobre esses dados como estão, com o custo de um `range` sobre eles fora do pior caso acima.
- **Onde é conferido**, sempre na entrada, para que tudo o que é gravado ou enfileirado já respeite o teto:

| Entrada | Recusa |
|---|---|
| `attributes` de cada Recipient do `to` de uma Publication | 400 `validation` na API; dead-letter `invalid` na fila, pela validação do envelope |
| `attributes` do `POST` de Recipient, que não tem merge, e o resultado do merge no `PATCH` | 400 `validation`, sem escrita |
| resultado do merge do `save` da Direct message, no worker (passo 4a de [`recipients-groups`](recipients-groups.md#worker-a-direct-message-com-o-cadastro)) | a transação do `Save` é desfeita, a Publication vai para a dead-letter `invalid` com a linha em `rejected_publications` e o `field` `to[i].attributes`, antes de qualquer Delivery gravada |
| `data` do [Event](flows.md#na-fila), na API e na fila, e o resultado do merge do `save` do Event, na expansão | a mesma regra: 400 `validation` na API e dead-letter `invalid` na fila com o caminho em `detail`; no `save`, a transação desfeita e a dead-letter `invalid` com o `field` `to[i].attributes`, sem linha de `publications` ([`flows`](flows.md#ordem)) |

- **O merge conta, não só o patch**: um array no patch substitui o atual inteiro, mas um objeto mescla. 900 chaves gravadas mais 200 novas passam sozinhas e somam 1.100.
- **O merge roda sob o lock**, no adapter e no fake (ver [Merge sob lock](recipients-groups.md#merge-sob-lock)), então a conferência do resultado também: é `domain.RegisteredRecipient.Patched` que a faz, para os quatro chamadores (o `Patch` e o `Save` de cada implementação do port).
- **Só quando o patch traz `attributes`**: um `PATCH` ou `save` só de `addresses` não confere o teto, para que um Recipient gravado antes do teto, com mais de 1.000 chaves, não fique sem poder trocar um Address nem derrube toda Publication que o salva. Um patch de `attributes` sobre ele precisa deixar o resultado dentro do teto.
- **Ordem no `PATCH`**: o 400 do teto precisa da linha, então vem depois do 404 do Recipient inexistente e nunca junto dos 400 que só leem o patch (rótulo e valor de Address, `nul`, `range`), que vêm antes do 404.
- **Uma Publication inteira por um Recipient**: um cadastro que estoura no `save` derruba a Publication, e não só o `save` daquele Recipient. Assim o teto continua sendo uma garantia do que está gravado, e quem integra vê a recusa em `rejected_publications`. O erro aponta o primeiro Recipient que estoura, por `external_id` em ordem de bytes (a ordem do lock), na sua posição `i` do `to`.
- O 1.000 é constante de `internal/domain`, o mesmo número dos outros tetos (Recipients por Publication, lote, membros).

## Channel em uso

Troca o "Nesta spec, apagar e repontar não têm condição" de [`channels`](channels.md#rotas):
- **`DELETE /channels/{name}`** é recusado com 409 `in-use` enquanto a versão **atual** de algum Template não apagado declarar o Channel. Versões antigas não contam.
- **Repontar** (`PATCH` que troca o `provider`) é recusado com 409 `in-use` se a versão atual de algum Template não apagado que declara o Channel não passa em `domain.CompileContent` contra o Provider novo.
- A extensão **`templates`** lista as `key` desses Templates, em ordem asc: no `DELETE`, todos os que declaram o Channel; no repontar, só os que não passam no Provider novo. Nada é gravado.
- **Ordem**: o 409 vem por último, depois do 404 do Channel e, no repontar, dos 400 e 422 do `PATCH` ([`channels`](channels.md#rotas)). Assim o Provider novo já está no registro quando a compilação roda.
- O port `Templates` ganha a leitura das versões atuais, de Templates não apagados, que declaram um Channel.
- **Sem trava entre os dois recursos**: um `PUT` de Template e um `DELETE` ou repontar do Channel ao mesmo tempo podem deixar uma versão atual que o Channel não serve. O envio revalida contra o Channel e o Provider atuais de qualquer forma, e a Delivery termina `channel_not_configured` ou `invalid_content`. `// ponytail: sem trava entre Template e Channel; FOR UPDATE no Channel e FOR KEY SHARE na escrita do Template se a corrida aparecer.`

## Rotas

Todas sob `/v1`, com as regras gerais de [`foundation`](foundation.md#api-regras-gerais) e o middleware de [`tenancy`](tenancy.md#middleware-de-autenticação). Só as chaves `manage` e `admin` alcançam estas rotas. A `publish` não lê nem a lista.

| Rota | Resposta |
|---|---|
| `POST /templates` | 201 com a versão criada e `Location: /v1/templates/{key}`; 409 se a `key` já existe num Template não apagado do Project |
| `GET /templates` | página de Templates não apagados do Project, por `key` asc, com `{key, version, created_at}` da versão atual |
| `GET /templates/{key}` | a versão atual |
| `PUT /templates/{key}` | 200 com a versão nova, ou com a atual se nada mudou |
| `DELETE /templates/{key}` | 204; 409 `in-use` enquanto algum Flow o citar ([`flows`](flows.md#template-e-group-em-uso)) |
| `GET /templates/{key}/versions` | página das versões do Template não apagado, por `version` asc, com `{key, version, created_at}` |
| `GET /templates/{key}/versions/{n}` | a versão `n`, de qualquer encarnação |

- **Corpos**: `POST /templates` recebe `{key, content, required}`, e `PUT /templates/{key}` recebe `{content, required}`. O `required` pode ser omitido. A `key` não é campo do `PUT`, então mandá-la responde 400 como campo desconhecido.
- **`POST` depois de um soft delete**: cria um Template novo, com a versão seguinte à maior que a `key` já teve.
- **`PUT` numa `key` sem Template não apagado**: 404. Criar é sempre `POST`.
- **Listagens sem `content`**: um Template pode ter vários campos de até 64 KiB, e uma página de 500 com o conteúdo inteiro passaria de dezenas de MiB. O conteúdo vem só na leitura de uma versão.
- **404**: Template inexistente ou apagado no Project da chave, inclusive quando a `key` existe em outro Project; em `/versions/{n}`, a versão que nunca existiu sob a `key`. Um `{n}` que não é inteiro positivo responde 404, porque não pode existir.

### Status

| Caso | Status | `type` |
|---|---|---|
| forma; `key` ou nome de Channel fora da regra; `content` vazio, que não é objeto ou com fonte que não é string (`null` incluído); fonte com o caractere NUL (`control`), que o `jsonb` não guarda; caminho do `required` fora da regra ou repetido; `required` acima de 1.000 caminhos; campo desconhecido | 400 | `validation` |
| chave `publish` | 403 | `forbidden` |
| Template ou versão inexistente | 404 | `not-found` |
| `key` já existe num Template não apagado | 409 | `already-exists` |
| Channel apagado ou repontado com Template que o declara ([Channel em uso](#channel-em-uso)); Template citado por Flow, no `DELETE` ([`flows`](flows.md#template-e-group-em-uso)) | 409 | `in-use` |
| body acima de 1 MiB | 413 | `payload-too-large` |
| Channel inexistente ou com Provider fora do registro; campo não declarado ou obrigatório ausente; `too_large`, `syntax`, `forbidden`, `escape` | 422 | `invalid-configuration` |

- **Regras do 400**: `pattern` (`key`, nome de Channel em `content.<channel>`, caminho em `required[i]`), `min` (`content` vazio ou ausente), `control` (`content.<channel>.<campo>` com NUL), `unique` (o segundo caminho repetido em `required[i]`), `max` (`required` acima de 1.000 caminhos), `type` (`null` no lugar do conteúdo de um Channel, em `content.<channel>`, ou de uma fonte, em `content.<channel>.<campo>`), `json` (forma, como `content` que não é objeto ou fonte que não é string nem `null`) e `unknown` (campo desconhecido).
- **O `null` vem sozinho**: ele é visto na leitura do corpo, como o `json`, antes das outras regras do 400.
- **Ordem**: os 400 vêm antes dos 422 da compilação. No `PUT`, a `key` sem Template não apagado responde 404 depois do 400 e do 422 do corpo, e uma `key` da rota fora da regra é 404 sem ir ao banco.

## Postgres

**Migration `007_templates.sql`** (ticket 1). O `005` e o `006` são as duas de `recipients-groups`, já na `main`: o goose recusa por padrão aplicar uma migration de número menor que a última aplicada, então `templates` entra depois delas:
- `templates`: `id` bigint identity PK, `project` (FK para `projects`), `key` text `COLLATE "C"` com `check` do formato, `current_version` int, `created_at` e `deleted_at` nulo. Índice único parcial (`project`, `key`) `WHERE deleted_at IS NULL`.
- `template_versions`: `project`, `key` (`COLLATE "C"`), `version` int, `template_id` (FK para `templates`), `required` text[] `not null default '{}'`, `content` jsonb e `created_at`. Chave primária (`project`, `key`, `version`), e um índice (`template_id`, `version`) para a listagem de versões.

- **O id interno** separa as encarnações de uma `key`. É ele que o Flow cita em `flows`, e um Template recriado com a mesma `key` tem outro id. Ele não aparece na API.
- **`COLLATE "C"`**: a ordem da listagem e do cursor é a dos bytes, a mesma em qualquer locale do banco. Num locale como `en_US`, o hífen seria ignorado na ordenação.
- **Sem índice em `content`**: a leitura do [Channel em uso](#channel-em-uso) filtra por `content ? $channel` nas versões atuais de um Project, que são poucas. `// ponytail: filtro sem índice em content; índice GIN se um Project tiver milhares de Templates.`

### Numeração sob concorrência

- **`POST`**, uma transação: `INSERT` em `templates` (o índice parcial recusa uma `key` viva com 409, inclusive quando dois `POST` concorrem), a versão `coalesce(max(version), 0) + 1` sobre (`project`, `key`) em `template_versions`, o `current_version` e a linha de auditoria.
- **`PUT`**, uma transação: `SELECT … FOR UPDATE` do Template não apagado (sem linha, 404), a comparação com a versão atual, o `INSERT` da versão `current_version + 1`, o `UPDATE` do `current_version` e a linha de auditoria. Dois `PUT` concorrentes ganham versões seguidas, sem buraco e sem repetição.
- **`DELETE`**, uma transação: `SELECT … FOR UPDATE`, `deleted_at = now()` e a linha de auditoria.

### Port

Em `internal/ports`, implementado em `internal/providers/postgres/`:
- **`Templates`**: criar, ler a versão atual, listar, criar versão e apagar (as escritas com a entrada de auditoria), listar versões, ler uma versão de qualquer encarnação, e a leitura do [Channel em uso](#channel-em-uso).

O fake em memória dos testes unitários faz as vezes da segunda implementação.

## Auditoria

Cada escrita de Template pela API grava a sua linha no `audit_log`, pelo mecanismo de [`tenancy`](tenancy.md#audit_log):

| `resource_type` | `resource_id` | `action` | `before` / `after` |
|---|---|---|---|
| `template` | `key` | `create` | `before` nulo; `after` `{key, version}` |
| `template` | `key` | `update` | `{key, version}` da versão anterior e da nova |
| `template` | `key` | `delete` | `before` `{key, version}` da versão atual; `after` nulo |

- **Só a referência da versão**: as versões nunca são apagadas, então `GET /templates/{key}/versions/{n}` mostra o conteúdo exato de qualquer linha. Copiar fontes de até 64 KiB por campo em cada linha duplicaria o que já está guardado para sempre.
- O 409 do Channel em uso não grava linha, porque nada foi escrito.

## OpenAPI e erros

- **`docs/api/openapi.yaml`**: os paths das sete rotas, com `security` `bearer`, e o 409 `in-use` em `DELETE` e `PATCH /channels/{name}`.
- **`docs/api/problems.md`**:
  - ganha `in-use` (409): o recurso é citado por outro e a operação o deixaria sem serviço. Uma extensão nomeia quem cita (`templates` aqui, `flows` em `flows`), e nada foi gravado;
  - `invalid-configuration` passa a citar também o conteúdo de Template (Channel, campos do Provider, regras estruturais e escape).

## Log

Nada de novo. Fonte de template, `data`, `attributes`, Address e conteúdo renderizado nunca entram em log ([`telemetry`](telemetry.md)). Uma falha de renderização entra só como o `reason` da Delivery, em `flows`.

## `.env.example`

Nenhuma variável nova.

## Docs que mudam junto

- **`README.md`**:
  - ticket 1: o que é um Template, o conteúdo por Channel a partir de `GET /v1/providers`, as versões e a numeração que não reinicia, o soft delete, as regras estruturais e os comentários condicionais do Outlook;
  - ticket 2: os dados disponíveis (`.data`, `.recipient.*`), o `{{with index .data "x"}}…{{end}}` para valor opcional, o schema `required` e o que acontece no envio quando falta um caminho, que vale a partir de `flows`.
- **`docs/specs/channels.md`** (ticket 3): em [Rotas](channels.md#rotas), o "Nesta spec, apagar e repontar não têm condição" passa a apontar para [Channel em uso](#channel-em-uso), a tabela de Status ganha o 409 `in-use`, e as duas linhas de `templates` saem de "Fora desta spec".
- **`docs/specs/direct-message.md`** (ticket 1): a [Checagem do conteúdo](direct-message.md#checagem-do-conteúdo) passa a dizer que a função declarativa é a mesma que `domain.CompileContent` usa no cadastro do Template.
- **`docs/specs/recipients-groups.md`**:
  - ticket 2: a linha de `.recipient.attributes`/`.recipient.addresses` em "Fora desta spec" aponta para os [Dados do template](#dados-do-template), e fica com `flows` só a leitura no lote;
  - ticket 4: a tabela de Recipient e o [Merge Patch](recipients-groups.md#merge-patch) citam o teto sobre o resultado, a tabela de Status ganha o 400 `too_many_items`, o "Sem teto para `attributes`" passa a dizer que só o tamanho total fica sem teto próprio, e o passo 4a do worker ganha a recusa da Publication.
- **`docs/specs/direct-message.md`** (ticket 4): na [Publication](direct-message.md#publication-o-envelope-v2), os `attributes` do Recipient ganham o teto de elementos, e a validação estrutural dos critérios de aceite o cita.
- **`README.md`** (ticket 4): o teto de 1.000 elementos por array e chaves por objeto em `attributes`, e a recusa da Publication quando o `save` o estoura.
- **`docs/api/openapi.yaml`** e **`docs/api/problems.md`**: como acima.

## Fora desta spec

| O quê | Spec dona |
|---|---|
| Chamar a renderização no `flow_batch`, revalidar no envio contra o Provider atual e ligar o cache no `work` | `flows` |
| Os `reason` `invalid_content` (Template), `render_failed` e `missing_data` nas Deliveries de Flow | `flows` |
| A versão do Template em `deliveries` | `flows` |
| Decodificar o `data` do lote e os `attributes` lidos no lote com `UseNumber`, antes do `TemplateData` | `flows` |
| Template e Flow no `setup()` do k6 dos cenários de Event → Flow | `benchmark` |

Fora do v2: MJML, preview de Template, tipos ou JSON Schema no `required`, conferência cruzada entre a árvore e o `required`, funções próprias e templates reutilizáveis (`define`/`template`/`block`).

## Critérios de aceite

- Com uma chave `manage` e um Channel `fake`, `POST /v1/templates` com `subject` e `html` para esse Channel responde 201 com `version` 1 e `Location: /v1/templates/{key}`. Um `PUT` com outro `html` responde 200 com `version` 2, e `GET /v1/templates/{key}/versions` lista 1 e 2. Repetir o mesmo `PUT` responde 200 com `version` 2, sem nova linha de auditoria.
- Depois de `DELETE /v1/templates/{key}`, o `GET` da `key` responde 404 e `GET /v1/templates/{key}/versions/2` ainda devolve a versão 2. Um `POST` com a mesma `key` responde 201 com `version` 3, e `GET /v1/templates/{key}/versions` lista só a 3.
- `DELETE /v1/channels/{name}` com um Template cuja versão atual declara o Channel responde 409 `in-use`, com a `key` em `templates`. Depois do soft delete do Template, responde 204.
- Os testes unitários provam, com os fakes em memória:
  - 403 para chave `publish` em `/v1/templates`;
  - 400 em `key` fora da regra, em `content` vazio, em fonte que não é string, em `null` como conteúdo de um Channel (`content.email` `type`) ou como fonte (`content.email.subject` e `content.email.text` `type`), em `key` no `PUT`, em caminho do `required` fora da regra (`order_id`, `data.`, `recipient.addresses.E-mail`) ou repetido, e em `required` de 1.001 caminhos (`required` `max`);
  - 422 com o `field` e a `rule` de cada caso: Channel inexistente, Provider fora do registro, campo não declarado, `subject` ausente, fonte de 64 KiB + 1 byte, `{{define "x"}}`, `{{block "x" .}}`, `{{template "x"}}`, `{{call .data.f}}`, `{{range 10}}`, `{{$n := 5}}{{range $n}}`, três `range` aninhados, três pares de `range` aninhados, 1.001 `range` planos, função desconhecida, e `<a href="{{.data.u}}` (escape);
  - `{{range .data.items}}{{range .tags}}…{{end}}{{end}}`, 1.000 `range` planos e `{{with index .data "x"}}…{{end}}` aceitos;
  - 409 em `key` repetida no Project, a mesma `key` aceita em outro Project, e 404 ao ler um Template ou uma versão de outro Project;
  - 409 `in-use` ao repontar um Channel para um Provider de teste cujos campos a versão atual não atende, e 200 quando atende;
  - a renderização: `.data`, `.recipient.external_id`, `.recipient.attributes` e `.recipient.addresses`; `ErrRender` numa chave ausente e acima de 1 MiB de saída; CR/LF removidos de um campo `line`; `<b>` escapado e `javascript:` trocado por `#ZgotmplZ` num campo `html`; os números: `1234567` e `12345678901234567` saem iguais, `if` de `0` é falso, `eq .data.n 3` é verdadeiro, `gt` de 9 e 100 é falso, um decimal com `printf "%.2f"` sai com duas casas, e `range` sobre um número dos dados dá `ErrRender`;
  - os comentários: as tampas de `<!--[if mso]>…<![endif]-->` e do par `<!--[if !mso]><!-->`…`<!--<![endif]-->`, inclusive na forma `<!--[if !mso]><!-- -->`, saem literais, o miolo é renderizado e escapado (`{{.data.link}}` com `javascript:alert(1)` dentro do `<!--[if mso]>` sai `#ZgotmplZ`), um `{{call .data.f}}` no miolo é recusado no cadastro, e um `<!-- nota -->` comum some;
  - o teto: `CheckItemLimit` aceita 1.000 elementos e 1.000 chaves e recusa 1.001 de cada, também aninhados, com o caminho da violação; 400 no `PATCH` cujo merge passa de 1.000 chaves num objeto; dead-letter `invalid` de uma Direct message com `attributes` acima do teto no `to`; e um `save` que estoura só depois do merge recusa a Publication sem gravar Delivery nem mudar o Recipient;
  - o `MissingPaths`: chave ausente, `null` e intermediário que não é objeto faltam, e string vazia não falta;
  - o cache: a mesma chave compila uma vez, e outro Provider para o mesmo Channel recompila e repete a checagem declarativa;
  - as linhas de auditoria de cada escrita, e nenhuma no `PUT` sem mudança.
- O teste de integração do adapter Postgres prova:
  - dois `PUT` concorrentes geram versões seguidas, sem buraco e sem repetição;
  - dois `POST` concorrentes com a mesma `key` dão um 201 e um 409;
  - a numeração continua depois do soft delete;
  - a escrita e a sua linha de `audit_log` entram juntas ou não entram;
  - a listagem por `key` segue a ordem dos bytes.
- `make ci` passa, inclusive o `sqlc generate` sem diff e o drift do OpenAPI com as rotas novas.
