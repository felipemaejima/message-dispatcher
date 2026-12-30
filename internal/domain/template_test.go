package domain

import (
	"reflect"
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
		`{{range .data.a}}{{range .b}}{{range .c}}x{{end}}{{end}}{{end}}`: "forbidden",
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
