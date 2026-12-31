package domain

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// mailContent is what a mail Provider declares as content.
var mailContent = []Field{
	{Name: "subject", Kind: KindLine, Required: true},
	{Name: "html", Kind: KindHTML, Required: true},
	{Name: "text", Kind: KindText},
}

// rules is errs as "field rule" pairs, without the compiler's messages.
func rules(errs FieldErrors) [][2]string {
	var out [][2]string
	for _, e := range errs {
		out = append(out, [2]string{e.Field, e.Rule})
	}
	return out
}

func TestProjectRegisteringATemplateSeesEveryUndeclaredAndMissingFieldAtOnce(t *testing.T) {
	_, errs := CompileContent(map[string]string{"subject": "", "zeta": "z", "alpha": "a"}, mailContent)

	want := [][2]string{{"subject", "required"}, {"html", "required"}, {"alpha", "unknown"}, {"zeta", "unknown"}}
	if got := rules(errs); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestProjectRegisteringATemplateWithTheDeclaredFieldsPasses(t *testing.T) {
	if _, errs := CompileContent(map[string]string{"subject": "Oi {{.data.name}}", "html": "<p>{{.data.name}}</p>"}, mailContent); errs != nil {
		t.Errorf("got %v, want no error", errs)
	}
}

func TestProjectRegisteringATemplateTheEngineRefusesSeesTheFieldAndTheRule(t *testing.T) {
	for source, rule := range map[string]string{
		strings.Repeat("a", 64<<10+1):                      "too_large",
		`{{.data.name`:                                     "syntax",
		`{{lower .data.name}}`:                             "syntax",
		`{{rangeGuard .data.n}}`:                           "syntax", // the internal function the compiler adds
		`{{define "x"}}oi{{end}}`:                          "forbidden",
		`{{block "x" .}}oi{{end}}`:                         "forbidden",
		`{{template "x"}}`:                                 "forbidden",
		`{{call .data.f}}`:                                 "forbidden",
		`{{if (call .data.f)}}x{{end}}`:                    "forbidden",
		`{{printf "%v" (call .data.f)}}`:                   "forbidden",
		`{{range .data.a}}{{else}}{{call .data.f}}{{end}}`: "forbidden",
		`{{range 10}}x{{end}}`:                             "forbidden",
		`{{$n := 5}}{{range $n}}x{{end}}`:                  "forbidden",
		`{{range $}}x{{end}}`:                              "forbidden",
		`{{range (index .data "x")}}x{{end}}`:              "forbidden",
		`{{range .data.a}}{{range .b}}{{range .c}}x{{end}}{{end}}{{end}}`:     "forbidden",
		strings.Repeat(`{{range .data.a}}{{range .data.a}}{{end}}{{end}}`, 3): "forbidden", // 3 × 1.000 × 1.000 iterations
		strings.Repeat(`{{range .data.a}}{{end}}`, MaxItems+1):                "forbidden",
		`{{range .data.a}}{{range .b}}{{end}}{{range .c}}{{end}}{{end}}`:      "forbidden",
	} {
		for _, field := range []string{"html", "text"} {
			content := map[string]string{"subject": "s", "html": "h", field: source}

			_, errs := CompileContent(content, mailContent)

			if got := rules(errs); !reflect.DeepEqual(got, [][2]string{{field, rule}}) {
				t.Errorf("%s %.40q: got %v, want %s %s", field, source, got, field, rule)
			}
		}
	}
}

func TestProjectRegisteringAnHTMLFieldThatEndsInsideAnAttributeSeesTheEscapeError(t *testing.T) {
	_, errs := CompileContent(map[string]string{"subject": "s", "html": `<a href="{{.data.u}}`}, mailContent)

	if got := rules(errs); !reflect.DeepEqual(got, [][2]string{{"html", "escape"}}) || errs[0].Message == "" {
		t.Errorf("got %v, want html escape with the compiler's message", errs)
	}
}

func TestProjectRegisteringASyntaxErrorSeesTheCompilersMessageWithTheLine(t *testing.T) {
	_, errs := CompileContent(map[string]string{"subject": "s", "html": "<p>\n{{.data.name</p>"}, mailContent)

	if len(errs) != 1 || !strings.Contains(errs[0].Message, "html:2") {
		t.Errorf("got %+v, want the syntax error naming html, line 2", errs)
	}
}

func TestProjectRegisteringNestedRangesAndOptionalValuesWithinTheRulesPasses(t *testing.T) {
	for _, source := range []string{
		`{{range .data.items}}{{range .tags}}{{.}}{{end}}{{end}}`,
		`{{range $i, $e := .data.items}}{{range $e.tags}}{{$i}}{{end}}{{end}}`,
		`{{range $.data.items}}{{range .}}x{{end}}{{end}}`,
		`{{with index .data "x"}}{{.}}{{end}}`,
		`{{range .data.a}}{{else}}{{range .data.b}}{{range .c}}x{{end}}{{end}}{{end}}`,
		`{{if eq (len .data.a) 3}}{{printf "%.2f" .data.price}}{{end}}`,
		strings.Repeat(`{{range .data.a}}{{end}}`, MaxItems), // 1.000 × 1.000 iterations, as a nested pair
		strings.Repeat("a", 64<<10),
	} {
		for _, field := range []string{"html", "text"} {
			if _, errs := CompileContent(map[string]string{"subject": "s", "html": "h", field: source}, mailContent); errs != nil {
				t.Errorf("%s %.40q: got %v, want no error", field, source, errs)
			}
		}
	}
}

func TestProjectRegisteringBrokenFieldsSeesTheDeclarativeErrorsThenEachBrokenFieldOnce(t *testing.T) {
	_, errs := CompileContent(map[string]string{"subject": "{{call .f}}", "html": "{{.x", "zeta": "z"}, mailContent)

	want := [][2]string{{"zeta", "unknown"}, {"subject", "forbidden"}, {"html", "syntax"}}
	if got := rules(errs); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// renderHTML compiles html as the html field and executes it on data.
func renderHTML(t *testing.T, html string, data map[string]any) string {
	t.Helper()
	compiled, errs := CompileContent(map[string]string{"subject": "s", "html": html}, mailContent)
	if errs != nil {
		t.Fatalf("%q: got %v, want it compiled", html, errs)
	}
	var out strings.Builder
	if err := compiled.fields["html"].template.Execute(&out, data); err != nil {
		t.Fatalf("%q: %v", html, err)
	}
	return out.String()
}

func TestRecipientOnOutlookGetsTheConditionalCommentLidsWithTheirContentEscaped(t *testing.T) {
	data := map[string]any{"data": map[string]any{"link": "javascript:alert(1)", "name": "<b>Ana</b>"}}
	for html, want := range map[string]string{
		`<!--[if mso]><v:roundrect href="{{.data.link}}">Pagar</v:roundrect><![endif]-->`: `<!--[if mso]><v:roundrect href="#ZgotmplZ">Pagar</v:roundrect><![endif]-->`,
		`<!--[if !mso]><!--><p>{{.data.name}}</p><!--<![endif]-->`:                        `<!--[if !mso]><!--><p>&lt;b&gt;Ana&lt;/b&gt;</p><!--<![endif]-->`,
		`{{if .data.name}}<!--[if gte mso 9]>x<![endif]-->{{end}}`:                        `<!--[if gte mso 9]>x<![endif]-->`,
		`<!--[if !mso]><!-- --><p>{{.data.name}}</p><!--<![endif]-->`:                     `<!--[if !mso]><!-- --><p>&lt;b&gt;Ana&lt;/b&gt;</p><!--<![endif]-->`,
		`<!--[if !mso]><!----><p>{{.data.name}}</p><!--<![endif]-->`:                      `<!--[if !mso]><!----><p>&lt;b&gt;Ana&lt;/b&gt;</p><!--<![endif]-->`,
		`<p>a</p><!-- nota -->`: `<p>a</p>`,
	} {
		if got := renderHTML(t, html, data); got != want {
			t.Errorf("%q: got %q, want %q", html, got, want)
		}
	}
}

func TestProjectRegisteringAConditionalCommentStillHasItsContentHeldByTheRules(t *testing.T) {
	for html, rule := range map[string]string{
		`<!--[if mso]>{{call .data.f}}<![endif]-->`: "forbidden",
		`<!--[if mso]>{{.data.f<![endif]-->`:        "syntax",
		`{{outlookLid "<script>"}}`:                 "syntax",
		`<!--[if {{.data.c}}]>x<![endif]-->`:        "escape", // no lid opens, so the comment never closes
	} {
		_, errs := CompileContent(map[string]string{"subject": "s", "html": html}, mailContent)

		if got := rules(errs); !reflect.DeepEqual(got, [][2]string{{"html", rule}}) {
			t.Errorf("%q: got %v, want html %s", html, got, rule)
		}
	}
}

func TestProjectDeclaringTheDataATemplateRequiresSeesEachPathOutOfTheRuleOrRepeated(t *testing.T) {
	got := CheckRequired([]string{"data.order_id", "data.customer.name", "recipient.external_id", "recipient.attributes.first_name",
		"recipient.attributes.a.b", "recipient.addresses.email", "order_id", "data.", "recipient.addresses.E-mail", "data.order_id",
		"recipient.attributes", "recipient.name", "data..x", "data.a\x00b", "recipient.addresses.e.f"})

	want := [][2]string{{"required[6]", "pattern"}, {"required[7]", "pattern"}, {"required[8]", "pattern"}, {"required[9]", "unique"},
		{"required[10]", "pattern"}, {"required[11]", "pattern"}, {"required[12]", "pattern"}, {"required[13]", "pattern"}, {"required[14]", "pattern"}}
	if !reflect.DeepEqual(rules(got), want) {
		t.Errorf("got %v, want %v", rules(got), want)
	}
}

func TestProjectDeclaringMoreThanAThousandRequiredPathsSeesOneMaxError(t *testing.T) {
	paths := make([]string, MaxItems+1)
	for i := range paths {
		paths[i] = "data.k" + strconv.Itoa(i)
	}

	if got := CheckRequired(paths[:MaxItems]); got != nil {
		t.Errorf("a thousand: got %v, want none", rules(got))
	}
	paths[0] = "order_id" // out of the rule, but past the cap no path is checked
	if got := rules(CheckRequired(paths)); !reflect.DeepEqual(got, [][2]string{{"required", "max"}}) {
		t.Errorf("a thousand and one: got %v, want required max", got)
	}
}

// render compiles content against mailContent and renders it on the template
// data of data and recipient.
func render(t *testing.T, content map[string]string, data map[string]any, recipient TemplateRecipient) (map[string]string, error) {
	t.Helper()
	compiled, errs := CompileContent(content, mailContent)
	if errs != nil {
		t.Fatalf("%q: got %v, want it compiled", content, errs)
	}
	return compiled.Render(TemplateData(data, recipient))
}

func TestRecipientGetsTheEventDataAndTheirOwnExternalIDAttributesAndAddresses(t *testing.T) {
	got, err := render(t, map[string]string{
		"subject": "Pedido {{.data.order_id}}",
		"html":    "<p>{{.recipient.attributes.first_name}} {{.recipient.external_id}}</p>",
		"text":    "{{.recipient.addresses.email}}",
	}, map[string]any{"order_id": "A1"}, TemplateRecipient{
		ExternalID: "u1", Attributes: map[string]any{"first_name": "Ana"}, Addresses: map[string]string{"email": "a@b.com"},
	})

	want := map[string]string{"subject": "Pedido A1", "html": "<p>Ana u1</p>", "text": "a@b.com"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
}

func TestRecipientWithoutExternalIDOrAttributesStillHasAttributesAndAddresses(t *testing.T) {
	data := TemplateData(map[string]any{}, TemplateRecipient{})

	want := map[string]any{"data": map[string]any{}, "recipient": map[string]any{"attributes": map[string]any{}, "addresses": map[string]any{}}}
	if !reflect.DeepEqual(data, want) {
		t.Errorf("got %v, want %v", data, want)
	}
}

func TestRecipientIsNotSentAContentWhoseDataLacksAKeyOrWhoseOutputPassesTheCap(t *testing.T) {
	for name, html := range map[string]string{
		"missing key":  "{{.data.absent}}",
		"over the cap": `{{range .data.items}}{{$.data.chunk}}{{end}}`,
	} {
		chunk := strings.Repeat("x", 1<<10)
		items := make([]any, MaxRenderedField/len(chunk)+1)
		data := map[string]any{"chunk": chunk, "items": items}

		if _, err := render(t, map[string]string{"subject": "s", "html": html}, data, TemplateRecipient{}); !errors.Is(err, ErrRender) {
			t.Errorf("%s: got %v, want ErrRender", name, err)
		}
	}
}

func TestRecipientGetsAContentOfExactlyTheCap(t *testing.T) {
	data := map[string]any{"chunk": strings.Repeat("x", MaxRenderedField)}

	got, err := render(t, map[string]string{"subject": "s", "text": "{{.data.chunk}}", "html": "h"}, data, TemplateRecipient{})
	if err != nil || len(got["text"]) != MaxRenderedField {
		t.Errorf("got %d bytes, %v; want %d", len(got["text"]), err, MaxRenderedField)
	}
}

func TestRecipientGetsALineFieldWithoutLineBreaksAndAnHTMLFieldEscaped(t *testing.T) {
	data := map[string]any{"name": "Ana\r\nBcc: x", "bold": "<b>x</b>", "link": "javascript:alert(1)"}

	got, err := render(t, map[string]string{
		"subject": "Oi {{.data.name}}",
		"html":    `<p>{{.data.bold}}</p><a href="{{.data.link}}">a</a>`,
		"text":    "{{.data.name}}",
	}, data, TemplateRecipient{})

	want := map[string]string{"subject": "Oi AnaBcc: x", "html": `<p>&lt;b&gt;x&lt;/b&gt;</p><a href="#ZgotmplZ">a</a>`, "text": "Ana\r\nBcc: x"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
}

func TestRecipientSeesTheNumbersOfTheDataAsThePublisherWroteThem(t *testing.T) {
	var data map[string]any
	d := json.NewDecoder(strings.NewReader(`{"id": 1234567, "big": 12345678901234567, "huge": 123456789012345678901234567890,
		"zero": 0, "n": 3, "a": 9, "b": 100, "price": 19.9, "list": [{"n": 2}]}`))
	d.UseNumber()
	if err := d.Decode(&data); err != nil {
		t.Fatal(err)
	}

	for text, want := range map[string]string{
		"{{.data.id}}":                           "1234567",
		"{{.data.big}}":                          "12345678901234567",
		"{{.data.huge}}":                         "1.2345678901234568e+29",
		"{{if .data.zero}}yes{{else}}no{{end}}":  "no",
		"{{eq .data.n 3}}":                       "true",
		"{{gt .data.a .data.b}}":                 "false",
		`{{printf "%.2f" .data.price}}`:          "19.90",
		"{{range .data.list}}{{eq .n 2}}{{end}}": "true",
	} {
		got, err := render(t, map[string]string{"subject": "s", "html": "h", "text": text}, data, TemplateRecipient{})
		if err != nil || got["text"] != want {
			t.Errorf("%s: got %q, %v; want %q", text, got["text"], err, want)
		}
	}
}

func TestRecipientIsNotSentAContentThatRangesOverANumberOfTheData(t *testing.T) {
	data := map[string]any{"n": json.Number("3"), "list": []any{json.Number("3")}}
	for _, content := range []map[string]string{
		{"subject": "s", "html": "{{range .data.n}}{{end}}"},
		{"subject": "s", "html": "h", "text": "{{range .data.list}}{{range .}}x{{end}}{{end}}"},
		{"subject": "{{range $i, $v := .data.n}}{{end}}", "html": "h"},
	} {
		if _, err := render(t, content, data, TemplateRecipient{}); !errors.Is(err, ErrRender) {
			t.Errorf("%q: got %v, want ErrRender", content, err)
		}
	}
}

func TestFlowSendingAVersionSeesWhichRequiredPathsTheDataLacks(t *testing.T) {
	data := TemplateData(map[string]any{"order_id": "", "customer": map[string]any{"name": nil}, "items": []any{map[string]any{"a": 1}}, "n": json.Number("1")},
		TemplateRecipient{Attributes: map[string]any{"first_name": "Ana"}, Addresses: map[string]string{"email": "a@b.com"}})

	got := MissingPaths([]string{"data.order_id", "data.absent", "data.customer.name", "data.items.a", "data.n.x", "data.absent.x",
		"recipient.external_id", "recipient.attributes.first_name", "recipient.addresses.email", "recipient.addresses.phone"}, data)

	want := []string{"data.absent", "data.customer.name", "data.items.a", "data.n.x", "data.absent.x", "recipient.external_id", "recipient.addresses.phone"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
