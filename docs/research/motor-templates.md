# Motor de templates multicanal em Go

Pesquisa do ticket #8 (mapa #1). Pergunta: que motor usar para templates cadastrados pelo usuário (não confiáveis) e renderizados em HTML de e-mail, texto de SMS/WhatsApp e push, a 1k–10k envios/s.

## Resposta

**Recomendação: stdlib.** `html/template` no corpo HTML do e-mail, `text/template` no assunto, no SMS/WhatsApp e no push. O template é compilado uma vez no cadastro e o `*Template` fica em cache por id+versão. Isso só vale **com uma camada de validação no cadastro**, e essa camada é obrigatória com qualquer motor. MJML fica fora da decisão do motor: é uma compilação de layout feita no cadastro, fora do caminho quente (ver abaixo).

Critérios que decidiram, em ordem: (1) a linguagem permite trabalho que não depende do tamanho dos dados, e dá para barrar isso no cadastro? (2) o que o modelo de ameaça do próprio projeto promete; (3) manutenção. Aqui está a fronteira de confiança do serviço, por isso "menos dependências" não foi o critério principal: a stdlib venceu nos três critérios acima.

| | `html/template` + `text/template` (stdlib) | Liquid (`osteele/liquid` v1.9.2) | Mustache (`cbroglie/mustache` v1.4.2) | Handlebars (`raymond`) |
|---|---|---|---|---|
| Modelo de ameaça declarado | "template authors are trusted" [1] | Diz o que não é seguro; sem limites de CPU, memória ou tempo [4] | Nenhum documentado [6] | Nenhum documentado [7] |
| Trabalho sem limite | `{{range 1000000000}}` é aceito (range sobre inteiro) [3]; loops aninhados explodem | `(1..N)`, sem limites [4]; loops aninhados explodem | Não há loop sobre inteiro, mas seções aninhadas explodem (120 bytes levaram 3–5 s, medido) | Não medido |
| Acesso a arquivo | Nenhum: `{{template}}` só referencia templates definidos | `include`/`render` restritos à raiz e sem caminho absoluto [4] | **`ParseString` lê qualquer arquivo via partial** (`{{> /etc/hostname}}`, medido) [8] | Não avaliado |
| Funções e métodos | Builtins sobrescrevíveis via `Funcs` [9]; com dados `map[string]any` vindos de JSON não há método nem func para chamar | Métodos de struct são chamáveis [5] | Chama métodos dos objetos [6] | Helpers registráveis [7] |
| Escape por contexto | **Contextual**: HTML, CSS, JS e URI [1]; `href="javascript:…"` vira `#ZgotmplZ` (medido) | Escape HTML opcional (`SetAutoEscapeReplacer`), não contextual [5] | Escape HTML por padrão, não contextual; `EscapeFunc` por template [10] | Escape HTML por padrão [7] |
| Validação no cadastro | `Parse` + AST público (`text/template/parse`) [11] + `missingkey=error` [2]; o escape só roda no 1º `Execute`, então é preciso uma execução de teste [12] | `ParseString` + `StrictVariables` [5] | `Parse` + `AllowMissingVariables=false`, que é **global do pacote** [8] | `strict` não implementado [7] |
| Concorrência | Execução paralela documentada como segura [1] | Não documentada; o `-race` local não achou corrida | Não documentada; o `-race` local não achou corrida | Não documentada; o `-race` local não achou corrida |
| Perf (render, 1 núcleo) | html 5,3 µs, text 2,6 µs | 3,7 µs (4,9 µs com autoescape) | 2,7 µs | 9,0 µs |
| Manutenção | stdlib | Projeto pequeno (366★) [4] | 513★, Releases vazia [6] | `aymerick/raymond` **arquivado** em jun/2025 [7]; fork `mailgun/raymond/v2` com última versão v2.0.48 (nov/2022) [13] |
| Familiaridade | Baixa (`{{.recipient.name}}`) | **Alta**: Shopify, Braze [14] | Média: Postmark usa Mustachio [15] | Alta: SendGrid [16] |

Leitura do quadro:

- **Nenhum motor é seguro sem validação.** Os três permitem renderizações de segundos a partir de um template minúsculo. Nenhum aceita `context.Context`. O `FRender` do Liquid só verifica cancelamento quando escreve saída [4], então um loop vazio não pode ser interrompido. Só a stdlib expõe a AST como API pública [11], e isso permite barrar no cadastro o range sobre inteiro e o aninhamento profundo.
- **Só `html/template` faz escape por contexto.** Os outros só fazem escape de HTML, e uma URL `javascript:` vinda do payload passaria.
- **Performance não decide.** 1–9 µs por render significa que 10k envios/s custam no máximo ~10% de um núcleo, qualquer que seja o motor.
- **Familiaridade é o custo aceito.** Liquid seria o mais familiar, mas no port Go o escape é opcional e não contextual, ele tem os mesmos problemas de DoS e é mais uma dependência na fronteira de confiança.

### Camada de validação (com qualquer motor; insumo para o spec)

No cadastro:
1. Limite de tamanho do fonte.
2. `Parse` com `Option("missingkey=error")` [2].
3. Percorrer a AST [11]. Rejeitar `define`/`template`/`block`: a recursão só para em 100 000 níveis [17] e permite ramificação exponencial. Rejeitar `range` cuja pipeline não seja uma cadeia de campos (isso barra `range 1000000000`). Limitar a profundidade de `range` aninhado. Usar uma allowlist de funções e sobrescrever `call` via `Funcs` [9].
4. Execução de teste (`Execute` com payload de exemplo em `io.Discard`). É o que dispara os erros de escape do `html/template` [12] e de chave ausente.

No envio:
5. Um writer com teto de bytes. Um erro de escrita interrompe a execução [12]. O `printf` já limita a largura a 1e6 [18].
6. Assunto: remover CR/LF (injeção de cabeçalho). Isso não é escape HTML. Os canais de texto não levam escape HTML.

### MJML (exige Node?)

- **A implementação oficial é Node** (`npm install mjml`, CLI ou `mjml2html`). A documentação não lista nenhum port Go [19].
- Opções em Go: `Boostport/mjml-go` compila o MJML para wasm e roda no wazero, **sem Node em runtime**. Leva 35–170 ms por compilação, contra 2–9 ms no Node, e ignora `<mj-include>` [20]. `gomjml` é um port nativo "in active development" e sem releases [21].
- Encaixe: MJML → HTML **no cadastro**, e esse HTML vira o template do `html/template`. A documentação do MJML recomenda rodar o motor de templates depois da renderização MJML [19]. Os 35–170 ms ficam fora do caminho quente.
- **Armadilha:** o `html/template` remove comentários HTML [12], incluindo `<!--[if mso]>…<![endif]-->`, dos quais o HTML de e-mail depende para o Outlook (medido). A proposta para mudar isso está aberta desde 2022 [22]. A saída documentada é injetar o comentário como `template.HTML` [12], por exemplo trocando cada comentário no cadastro por uma função que devolve o texto literal do autor. Isso não dá ao autor nada que ele já não tenha. Validar no spec.
- Adotar MJML é uma decisão separada. Não bloqueia a escolha do motor.

## Evidências

### Fontes

1. `html/template`, Security Model, contextos e Execute: https://pkg.go.dev/html/template ("This package assumes that template authors are trusted, that Execute's data parameter is not"; "This package understands HTML, CSS, JavaScript, and URIs"; "A template may be executed safely in parallel").
2. `text/template`, Option `missingkey=error` ("Execution stops immediately with an error"), builtins, invocação de métodos sobre dot, ausência de limite de execução: https://pkg.go.dev/text/template
3. `range` aceita "array, slice, map, iter.Seq, iter.Seq2, integer or channel": https://github.com/golang/go/blob/go1.26.0/src/text/template/doc.go
4. Liquid: README (sem limites embutidos; o `FRender` limita a saída e verifica cancelamento cooperativo; 366★): https://github.com/osteele/liquid. SECURITY.md ("does not impose limits on iterations, assignments, output size, or execution time"; "A template can reveal any value reachable from its bindings"; o `FRender` "does not provide a hard execution deadline"; HTML escaping desligado por padrão; `include`/`render` rejeitam caminho absoluto): https://github.com/osteele/liquid/blob/main/SECURITY.md
5. Liquid API (`SetAutoEscapeReplacer`, `StrictVariables`, `UnregisterTag`, `FRender`; métodos de struct acessíveis como `value.Func`): https://pkg.go.dev/github.com/osteele/liquid
6. Mustache README (escape HTML pela regra oficial; "supports calling methods on objects"; partials por `FileProvider`/`StaticProvider`; 513★): https://github.com/cbroglie/mustache
7. raymond README (arquivado em 19/jun/2025; "By default, the result of a mustache expression is HTML escaped"; `strict` não implementado): https://github.com/aymerick/raymond
8. `ParseString` → `ParseStringRaw` monta um `FileProvider{Paths: []string{os.Getenv("CWD"), " "}}`, e o `FileProvider.Get` faz `os.Open(path.Join(p, name+e))`. `AllowMissingVariables = true` é uma variável do pacote: https://github.com/cbroglie/mustache/blob/master/mustache.go e https://github.com/cbroglie/mustache/blob/master/partials.go
9. `findFunction` consulta `tmpl.execFuncs[name]` antes de `builtinFuncs()`, então `Funcs` sobrescreve builtins: https://github.com/golang/go/blob/go1.26.0/src/text/template/funcs.go
10. Mustache API (`EscapeFunc`, `Template.Escape`, `ParseStringPartials`): https://pkg.go.dev/github.com/cbroglie/mustache
11. AST pública: https://pkg.go.dev/text/template/parse
12. `html/template`: "Comments are stripped from output, except for those passed in via the [HTML], [CSS], and [JS] types" (https://github.com/golang/go/blob/go1.26.0/src/html/template/doc.go). `Execute` chama `t.escape()` antes de executar, e "If an error occurs executing the template or writing its output, execution stops" (https://github.com/golang/go/blob/go1.26.0/src/html/template/template.go).
13. `mailgun/raymond/v2` v2.0.48, publicada em 3/nov/2022: https://pkg.go.dev/github.com/mailgun/raymond/v2
14. Braze: "Liquid is an open-source template language created by Shopify and used by Braze": https://www.braze.com/docs/user_guide/personalization_and_dynamic_content/liquid/overview/
15. Postmark: "Postmark Templates use a very simple, yet very powerful, language called Mustachio": https://postmarkapp.com/support/article/1077-template-syntax
16. SendGrid: "Dynamic Transactional Templates and Marketing Campaigns designs support the Handlebars templating language": https://www.twilio.com/docs/sendgrid/for-developers/sending-email/using-handlebars
17. `maxExecDepth` = 100000 ("only practically reached by accidentally recursive template invocations"): https://github.com/golang/go/blob/go1.26.0/src/text/template/exec.go
18. `fmt.tooLarge`: largura e precisão limitadas a 1e6: https://github.com/golang/go/blob/go1.26.0/src/fmt/print.go
19. Documentação do MJML (instalação via npm, uso por Node/CLI, ports da comunidade sem Go, "Prefer running your templating engine after MJML rendering"): https://documentation.mjml.io/
20. mjml-go (Javy → wasm → wazero, "deployed as a single Go binary", benchmarks contra o Node, pool de 1–10 instâncias, `<mj-include>` ignorado): https://github.com/boostport/mjml-go
21. gomjml (alvo MJML 4.15.3, "in active development", Releases vazia): https://github.com/preslavrachev/gomjml
22. Proposta aberta "html/template: allow output of some html comments": https://github.com/golang/go/issues/54380

### Medições locais (sem URL; reproduzíveis)

Ambiente: container `golang:1.26`, Intel i5-13420H, `osteele/liquid` v1.9.2, `cbroglie/mustache` v1.4.2, `mailgun/raymond/v2` v2.0.48. Execuções sem `-race`.

- **Render** de um template pequeno (saudação + 3 campos + `range` de 3 itens + `if`) com dados `map[string]any`, ns/op com 1 e 4 núcleos: html/template 5329/1544; text/template 2570/706; Liquid 3746/1083 (com `render.HtmlEscaper`: 4927/1359); Mustache 2681/756; raymond 8981/2551.
- **Loop vazio de 1e7 iterações:** `{{range 10000000}}{{end}}` levou 207 ms no html/template. `{% for i in (1..10000000) %}{% endfor %}` levou 1,40 s no Liquid. Os dois parseiam sem erro.
- **Aninhamento:** 6 níveis sobre uma lista de 20 itens (20⁶ ≈ 6,4e7). Mustache `{{#items}}`×6 (120 bytes) levou 3,2–5,1 s; html/template `{{range $.items}}`×6 (144 bytes) levou 1,3 s.
- **Leitura de arquivo:** `mustache.ParseString("[{{> /etc/hostname}}]")` renderizou o hostname do container. Com `ParseStringPartials(..., &mustache.StaticProvider{})` a saída foi `[]`.
- **Contexto e comentários:** o html/template com `<!--[if mso]><table><tr><td><![endif]--><p>{{.n}}</p><a href="{{.u}}">x</a>`, `n="<b>"` e `u="javascript:alert(1)"` gerou `<p>&lt;b&gt;</p><a href="#ZgotmplZ">x</a>`. O comentário MSO sumiu.
- **Concorrência:** benchmarks `RunParallel` com `-race -cpu 8` no Liquid, no Mustache e no raymond não acusaram corrida. Isso não é garantia documentada.
