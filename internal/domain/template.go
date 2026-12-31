package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	texttemplate "text/template"
	"text/template/parse"
	"time"
)

// Template is a version of a Template, as the API reads it: CreatedAt is the
// version's. Content maps each Channel's name to its content, field to source.
// A listing leaves Required and Content nil.
type Template struct {
	Project   string                       `json:"-"`
	Key       string                       `json:"key"`
	Version   int                          `json:"version"`
	Required  []string                     `json:"required"` // never nil in a version read whole
	Content   map[string]map[string]string `json:"content"`
	CreatedAt time.Time                    `json:"created_at"`
}

// SameContent says whether t and o carry the same content and required, which a
// PUT that changes nothing repeats.
func (t Template) SameContent(o Template) bool {
	return slices.Equal(t.Required, o.Required) && maps.EqualFunc(t.Content, o.Content, maps.Equal)
}

// TemplateRef names a version of a Template: what its audit_log rows carry.
type TemplateRef struct {
	Key     string `json:"key"`
	Version int    `json:"version"`
}

// requiredPath is a path a Template version may require in the data; the label
// of recipient.addresses follows ValidAddressLabel.
// ponytail: chave com ponto não é expressável no caminho; sintaxe de escape se alguém precisar.
var requiredPath = regexp.MustCompile(`^(?:data(?:\.[^.\x00]+)+|recipient\.external_id|recipient\.attributes(?:\.[^.\x00]+)+|recipient\.addresses\.[a-z][a-z0-9_]{0,63})$`)

// CheckRequired returns, as required[i], each path out of the rule (pattern)
// and each repetition of an earlier one (unique); nil when none is. Over
// MaxItems paths, it is required max alone.
func CheckRequired(required []string) FieldErrors {
	if len(required) > MaxItems {
		return FieldErrors{{Field: "required", Rule: "max"}}
	}
	var errs FieldErrors
	seen := make(map[string]bool, len(required))
	for i, path := range required {
		switch {
		case !requiredPath.MatchString(path):
			errs = append(errs, FieldError{Field: fmt.Sprintf("required[%d]", i), Rule: "pattern"})
		case seen[path]:
			errs = append(errs, FieldError{Field: fmt.Sprintf("required[%d]", i), Rule: "unique"})
		}
		seen[path] = true
	}
	return errs
}

// The structural rules of a Template's content.
const (
	MaxTemplateSource = 64 << 10 // bytes per field
	MaxRangeNesting   = 2
	MaxRenderedField  = 1 << 20 // bytes a field renders to
)

// CompiledContent is a Channel's content of a Template, compiled: one template
// per field, run with missingkey=error.
type CompiledContent struct {
	fields map[string]compiledField
}

type compiledField struct {
	kind     FieldKind
	template interface{ Execute(io.Writer, any) error }
}

// CompileContent compiles a Channel's content of a Template against the content
// fields its Provider declares and returns every error at once, its Field the
// field's name: first the declarative check, the Direct message's, then each
// declared field the structural rules refuse (too_large, syntax, forbidden,
// escape), in the declared order. A syntax or escape error carries the
// compiler's message.
func CompileContent(content map[string]string, fields []Field) (CompiledContent, FieldErrors) {
	errs := checkContent(fields, content)
	compiled := CompiledContent{fields: map[string]compiledField{}}
	for _, f := range fields {
		source, ok := content[f.Name]
		if !ok || slices.ContainsFunc(errs, func(e FieldError) bool { return e.Field == f.Name }) {
			continue
		}
		t, err := compileField(f, source)
		if err != nil {
			errs = append(errs, *err)
			continue
		}
		compiled.fields[f.Name] = compiledField{f.Kind, t}
	}
	if errs != nil {
		return CompiledContent{}, errs
	}
	return compiled, nil
}

// compileField runs the structural rules on the author's source, then compiles
// what is executed: for html, the source with the Outlook lids swapped. The
// rules parse it with text/template, as html/template does: it adds nothing
// before the first execution.
func compileField(f Field, source string) (interface{ Execute(io.Writer, any) error }, *FieldError) {
	broken := func(rule string, err error) *FieldError {
		e := FieldError{Field: f.Name, Rule: rule}
		if err != nil {
			e.Message = err.Error()
		}
		return &e
	}
	if len(source) > MaxTemplateSource {
		return nil, broken("too_large", nil)
	}
	original, err := texttemplate.New(f.Name).Option("missingkey=error").Parse(source)
	if err != nil {
		return nil, broken("syntax", err)
	}
	if len(original.Templates()) > 1 || forbidden(original.Tree.Root) {
		return nil, broken("forbidden", nil)
	}
	if f.Kind != KindHTML {
		original.Funcs(texttemplate.FuncMap{rangeFunc: rangeGuard})
		guardRanges(original.Tree)
		return original, nil
	}
	t, err := htmltemplate.New(f.Name).Option("missingkey=error").Funcs(htmltemplate.FuncMap{lidFunc: lid, rangeFunc: rangeGuard}).
		Parse(withLids(source, original.Tree.Root))
	if err != nil {
		return nil, broken("syntax", err)
	}
	guardRanges(t.Tree) // before the first execution, which escapes the tree
	// html/template only escapes on the first execution; any other error (a key
	// the empty data lacks) is not the author's.
	var escape *htmltemplate.Error
	if err := t.Execute(io.Discard, map[string]any{}); errors.As(err, &escape) {
		return nil, broken("escape", err)
	}
	return t, nil
}

// walk calls visit on n and, while visit returns true, on each node under it,
// depth first in source order, with the number of range bodies around the
// node: the else of a range is outside its body.
func walk(n parse.Node, ranges int, visit func(n parse.Node, ranges int) bool) {
	if l, ok := n.(*parse.ListNode); ok && l == nil { // a missing else
		return
	}
	if !visit(n, ranges) {
		return
	}
	var branch *parse.BranchNode
	body := ranges
	switch n := n.(type) {
	case *parse.ListNode:
		for _, c := range n.Nodes {
			walk(c, ranges, visit)
		}
	case *parse.ActionNode:
		walk(n.Pipe, ranges, visit)
	case *parse.PipeNode:
		for _, c := range n.Cmds {
			for _, a := range c.Args {
				walk(a, ranges, visit)
			}
		}
	case *parse.ChainNode:
		walk(n.Node, ranges, visit)
	case *parse.IfNode:
		branch = &n.BranchNode
	case *parse.WithNode:
		branch = &n.BranchNode
	case *parse.RangeNode:
		branch, body = &n.BranchNode, ranges+1
	}
	if branch != nil {
		walk(branch.Pipe, ranges, visit)
		walk(branch.List, body, visit)
		walk(branch.ElseList, ranges, visit)
	}
}

// forbidden says whether the tree under root holds what the content may not:
// template, call, a range over anything but a chain of fields, or more range
// runs than MaxItems^MaxRangeNesting (see runs): a nested pair, or MaxItems
// ranges side by side.
func forbidden(root *parse.ListNode) bool {
	bad := false
	walk(root, 0, func(n parse.Node, ranges int) bool {
		switch n := n.(type) {
		case *parse.IdentifierNode:
			bad = bad || n.Ident == "call"
		case *parse.TemplateNode:
			bad = true
		case *parse.RangeNode:
			// deeper, one body alone runs past the budget, and runs would overflow
			bad = bad || ranges == MaxRangeNesting || !fieldChain(n.Pipe)
		}
		return true
	})
	return bad || runs(root) > pow(MaxItems, MaxRangeNesting)
}

// runs is how many times, at most, the bodies of the innermost ranges under n
// run, each range iterating up to MaxItems elements: a range runs its body's
// count MaxItems times, or its else's count, which runs instead.
// ponytail: os dois ramos de um if somam, embora só um rode; max se alguém bater no teto com eles.
func runs(n parse.Node) int {
	total := 0
	walk(n, 0, func(n parse.Node, _ int) bool {
		r, ok := n.(*parse.RangeNode)
		if ok {
			total += max(MaxItems*max(1, runs(r.List)), runs(r.ElseList))
		}
		return !ok
	})
	return total
}

func pow(base, exp int) int {
	out := 1
	for range exp {
		out *= base
	}
	return out
}

// fieldChain says whether a range's pipeline is only a chain of fields: .,
// .data.items, $.data.items or $item.tags; never a lone variable, a literal or
// a function's result, for since Go 1.22 range takes an integer.
func fieldChain(p *parse.PipeNode) bool {
	if len(p.Cmds) != 1 || len(p.Cmds[0].Args) != 1 {
		return false
	}
	switch a := p.Cmds[0].Args[0].(type) {
	case *parse.DotNode, *parse.FieldNode:
		return true
	case *parse.VariableNode:
		return len(a.Ident) > 1
	}
	return false
}

// rangeFunc is the internal function guardRanges puts in front of each
// range's pipeline: as with lidFunc, the author's source never reaches it.
const rangeFunc = "rangeGuard"

// rangeGuard refuses a number to range over: since Go 1.22 range iterates an
// integer, and {{range .data.n}}{{end}} with a huge n would spin without output,
// past both the output cap and the cap on elements.
func rangeGuard(v any) (any, error) {
	if r := reflect.ValueOf(v); r.CanInt() || r.CanUint() {
		return nil, errors.New("range over a number")
	}
	return v, nil
}

// guardRanges puts rangeFunc in front of the pipeline of each range of tree,
// a single field chain by the structural rules.
func guardRanges(tree *parse.Tree) {
	walk(tree.Root, 0, func(n parse.Node, _ int) bool {
		if r, ok := n.(*parse.RangeNode); ok {
			cmd := r.Pipe.Cmds[0]
			cmd.Args = []parse.Node{parse.NewIdentifier(rangeFunc).SetTree(tree).SetPos(cmd.Args[0].Position()), cmd.Args[0]}
		}
		return true
	})
}

// outlookLid is a lid of an Outlook conditional comment: <!--[if …]>, maybe
// followed by <!--> or the empty comment <!-- -->, and <![endif]-->, maybe
// preceded by <!--. The condition holds no braces nor angle brackets, so a lid
// never wraps an action.
var outlookLid = regexp.MustCompile(`<!--\[if [^\]{}<>]+\]>(?:<!-->|<!--\s*-->)?|(?:<!--)?<!\[endif\]-->`)

// lidFunc is the internal function each lid becomes: the author's source never
// reaches it, for it is checked without it, and an unknown function is syntax.
const lidFunc = "outlookLid"

func lid(text string) htmltemplate.HTML { return htmltemplate.HTML(text) }

// withLids is source with each lid in its text, outside the actions, swapped for
// a call that emits it as is: html/template strips every comment, and the lids
// are what Outlook needs. What a lid wraps stays source, escaped by context.
func withLids(source string, root *parse.ListNode) string {
	var texts []*parse.TextNode // in source order, as walk visits them
	walk(root, 0, func(n parse.Node, _ int) bool {
		if t, ok := n.(*parse.TextNode); ok {
			texts = append(texts, t)
		}
		return true
	})
	var out strings.Builder
	at := 0
	for _, t := range texts {
		for _, m := range outlookLid.FindAllIndex(t.Text, -1) {
			start, end := int(t.Pos)+m[0], int(t.Pos)+m[1]
			out.WriteString(source[at:start])
			out.WriteString("{{" + lidFunc + " " + strconv.Quote(source[start:end]) + "}}")
			at = end
		}
	}
	out.WriteString(source[at:])
	return out.String()
}

// TemplateRecipient is what a template sees of a Recipient: its Addresses and
// attributes as the caller resolved them for this send.
type TemplateRecipient struct {
	ExternalID string // "" when absent
	Addresses  map[string]string
	Attributes map[string]any
}

// TemplateData is the only shape a template sees: {"data": …, "recipient":
// {"external_id"?, "attributes", "addresses"}}, in new maps.
func TemplateData(data map[string]any, recipient TemplateRecipient) map[string]any {
	addresses := make(map[string]any, len(recipient.Addresses))
	for label, a := range recipient.Addresses {
		addresses[label] = a
	}
	r := map[string]any{"attributes": templateValue(recipient.Attributes), "addresses": addresses}
	if recipient.ExternalID != "" {
		r["external_id"] = recipient.ExternalID
	}
	return map[string]any{"data": templateValue(data), "recipient": r}
}

// templateValue is a copy of v, JSON as decoded into any with UseNumber, with
// each json.Number an int64 when it is an integer that fits, a float64 if not.
func templateValue(v any) any {
	switch v := v.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, _ := v.Float64() // past float64 (1e400), ±Inf
		return f
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = templateValue(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = templateValue(e)
		}
		return out
	}
	return v
}

// MissingPaths returns the paths of required that data, from TemplateData,
// lacks: a segment absent, a null value or a segment before the last that is
// not an object. An empty string is there.
func MissingPaths(required []string, data map[string]any) []string {
	var missing []string
	for _, path := range required {
		var v any = data
		for segment := range strings.SplitSeq(path, ".") {
			object, _ := v.(map[string]any)
			v = object[segment] // nil when v is not an object
		}
		if v == nil {
			missing = append(missing, path)
		}
	}
	return missing
}

// ErrRender is a content that does not render on the data given.
var ErrRender = errors.New("render failed")

// Render runs each field of the content on data, from TemplateData, with CR
// and LF removed from line fields. A missing key, an output over
// MaxRenderedField or any other error of the engine is ErrRender, bare: the
// engine's message carries values of the data.
func (c CompiledContent) Render(data map[string]any) (map[string]string, error) {
	out := make(map[string]string, len(c.fields))
	for name, f := range c.fields {
		w := cappedWriter{left: MaxRenderedField}
		if err := f.template.Execute(&w, data); err != nil {
			return nil, ErrRender
		}
		out[name] = w.b.String()
		if f.kind == KindLine {
			out[name] = lineBreaks.Replace(out[name])
		}
	}
	return out, nil
}

// cappedWriter refuses to grow past left bytes. Builder is a field, not
// embedded, so its WriteString does not bypass the cap.
type cappedWriter struct {
	b    strings.Builder
	left int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if len(p) > w.left {
		return 0, ErrRender
	}
	w.left -= len(p)
	return w.b.Write(p)
}
