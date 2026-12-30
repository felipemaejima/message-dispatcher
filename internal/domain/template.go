package domain

import (
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io"
	"maps"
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
type Template struct {
	Project   string                       `json:"-"`
	Key       string                       `json:"key"`
	Version   int                          `json:"version"`
	Required  []string                     `json:"required"` // never nil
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
// and each repetition of an earlier one (unique); nil when none is.
func CheckRequired(required []string) FieldErrors {
	var errs FieldErrors
	for i, path := range required {
		switch {
		case !requiredPath.MatchString(path):
			errs = append(errs, FieldError{Field: fmt.Sprintf("required[%d]", i), Rule: "pattern"})
		case slices.Contains(required[:i], path):
			errs = append(errs, FieldError{Field: fmt.Sprintf("required[%d]", i), Rule: "unique"})
		}
	}
	return errs
}

// The structural rules of a Template's content.
const (
	MaxTemplateSource = 64 << 10 // bytes per field
	MaxRangeNesting   = 2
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
// what is executed: for html, the source with the Outlook lids swapped.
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
	if f.Kind != KindHTML {
		t, err := texttemplate.New(f.Name).Option("missingkey=error").Parse(source)
		if err != nil {
			return nil, broken("syntax", err)
		}
		if len(t.Templates()) > 1 || forbidden(t.Tree.Root, 0) {
			return nil, broken("forbidden", nil)
		}
		return t, nil
	}
	original, err := htmltemplate.New(f.Name).Option("missingkey=error").Parse(source)
	if err != nil {
		return nil, broken("syntax", err)
	}
	if len(original.Templates()) > 1 || forbidden(original.Tree.Root, 0) {
		return nil, broken("forbidden", nil)
	}
	t, err := htmltemplate.New(f.Name).Option("missingkey=error").Funcs(htmltemplate.FuncMap{lidFunc: lid}).
		Parse(withLids(source, original.Tree.Root))
	if err != nil {
		return nil, broken("syntax", err)
	}
	// html/template only escapes on the first execution; any other error (a key
	// the empty data lacks) is not the author's.
	var escape *htmltemplate.Error
	if err := t.Execute(io.Discard, map[string]any{}); errors.As(err, &escape) {
		return nil, broken("escape", err)
	}
	return t, nil
}

// forbidden says whether the tree under n holds what the content may not:
// template, call, a range over anything but a chain of fields, or more than
// MaxRangeNesting ranges nested; ranges is the nesting at n.
func forbidden(n parse.Node, ranges int) bool {
	any := func(nodes ...parse.Node) bool {
		return slices.ContainsFunc(nodes, func(n parse.Node) bool { return forbidden(n, ranges) })
	}
	switch n := n.(type) {
	case *parse.ListNode:
		return n != nil && any(n.Nodes...)
	case *parse.ActionNode:
		return forbidden(n.Pipe, ranges)
	case *parse.PipeNode:
		return n != nil && slices.ContainsFunc(n.Cmds, func(c *parse.CommandNode) bool { return any(c.Args...) })
	case *parse.ChainNode:
		return forbidden(n.Node, ranges)
	case *parse.IdentifierNode:
		return n.Ident == "call"
	case *parse.TemplateNode:
		return true
	case *parse.IfNode:
		return any(n.Pipe, n.List, n.ElseList)
	case *parse.WithNode:
		return any(n.Pipe, n.List, n.ElseList)
	case *parse.RangeNode:
		return ranges == MaxRangeNesting || !fieldChain(n.Pipe) || forbidden(n.List, ranges+1) || forbidden(n.ElseList, ranges)
	}
	return false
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

// outlookLid is a lid of an Outlook conditional comment: <!--[if …]>, maybe
// followed by <!-->, and <![endif]-->, maybe preceded by <!--. The condition
// holds no braces nor angle brackets, so a lid never wraps an action.
var outlookLid = regexp.MustCompile(`<!--\[if [^\]{}<>]+\]>(?:<!-->)?|(?:<!--)?<!\[endif\]-->`)

// lidFunc is the internal function each lid becomes: the author's source never
// reaches it, for it is checked without it, and an unknown function is syntax.
const lidFunc = "outlookLid"

func lid(text string) htmltemplate.HTML { return htmltemplate.HTML(text) }

// withLids is source with each lid in its text, outside the actions, swapped for
// a call that emits it as is: html/template strips every comment, and the lids
// are what Outlook needs. What a lid wraps stays source, escaped by context.
func withLids(source string, root *parse.ListNode) string {
	var texts []*parse.TextNode
	var collect func(parse.Node)
	collect = func(n parse.Node) {
		switch n := n.(type) {
		case *parse.ListNode:
			if n != nil {
				for _, c := range n.Nodes {
					collect(c)
				}
			}
		case *parse.TextNode:
			texts = append(texts, n)
		case *parse.IfNode:
			collect(n.List)
			collect(n.ElseList)
		case *parse.WithNode:
			collect(n.List)
			collect(n.ElseList)
		case *parse.RangeNode:
			collect(n.List)
			collect(n.ElseList)
		}
	}
	collect(root)
	slices.SortFunc(texts, func(a, b *parse.TextNode) int { return int(a.Pos) - int(b.Pos) })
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
