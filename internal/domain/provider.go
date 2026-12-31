package domain

import (
	"maps"
	"slices"
	"strings"
)

// FieldKind is the type a Provider declares for a field: string, number and
// boolean for settings and credentials; html, text and line for content.
type FieldKind string

const (
	KindString  FieldKind = "string"
	KindNumber  FieldKind = "number"
	KindBoolean FieldKind = "boolean"
	KindHTML    FieldKind = "html"
	KindText    FieldKind = "text"
	KindLine    FieldKind = "line"
)

type Field struct {
	Name     string    `json:"name"`
	Kind     FieldKind `json:"kind"`
	Required bool      `json:"required"`
}

// ProviderFields is what a Provider declares: the Channel's settings and
// credentials, the content a Delivery through it carries, whether a Recipient
// without the Channel's Address label still gets the Delivery, and the most
// Attempts a Delivery gets, from 0 to MaxAttempts, 0 meaning MaxAttempts.
type ProviderFields struct {
	Settings        []Field `json:"settings"`
	Credentials     []Field `json:"credentials"`
	Content         []Field `json:"content"`
	AddressOptional bool    `json:"address_optional"`
	MaxAttempts     int     `json:"-"`
}

// ChannelConfig is a Channel's settings and decrypted credentials, as the
// Provider receives them on Send.
type ChannelConfig struct {
	Settings    map[string]any
	Credentials map[string]any
}

// Check holds settings and credentials, decoded from JSON, against the
// declaration and returns every broken field at once, nil when none is.
func (p ProviderFields) Check(settings, credentials map[string]any) FieldErrors {
	errs := append(checkFields("settings", p.Settings, settings), checkFields("credentials", p.Credentials, credentials)...)
	if len(errs) == 0 {
		return nil
	}
	return errs
}

// checkFields gives each field at most one error: declared fields in order,
// then the undeclared ones by name.
func checkFields(object string, declared []Field, values map[string]any) FieldErrors {
	var errs FieldErrors
	known := map[string]bool{}
	for _, f := range declared {
		known[f.Name] = true
		v, present := values[f.Name]
		switch {
		case !present || f.Kind == KindString && v == "":
			if f.Required {
				errs = append(errs, FieldError{Field: object + "." + f.Name, Rule: "required"})
			}
		case !f.Kind.holds(v):
			errs = append(errs, FieldError{Field: object + "." + f.Name, Rule: "kind"})
		case hasNul(v):
			errs = append(errs, FieldError{Field: object + "." + f.Name, Rule: "nul"})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if !known[name] {
			errs = append(errs, FieldError{Field: object + "." + name, Rule: "unknown"})
		}
	}
	return errs
}

// holds reports whether v, as encoding/json decodes into any, is of kind k.
func (k FieldKind) holds(v any) bool {
	switch v.(type) {
	case string:
		return k == KindString
	case float64:
		return k == KindNumber
	case bool:
		return k == KindBoolean
	}
	return false
}

// lineBreaks are what a line field loses before the Provider gets it.
var lineBreaks = strings.NewReplacer("\r", "", "\n", "")

// CheckContent holds a Channel's content in a Publication against the declared
// content fields: every value a string, every field declared, every required
// one present and not empty. It returns the content to send, with CR and LF
// removed from line fields, and false when the Provider refuses it.
func (p ProviderFields) CheckContent(content map[string]any) (map[string]string, bool) {
	out := map[string]string{}
	for name, v := range content {
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		out[name] = s
	}
	for _, f := range p.Content {
		if s, ok := out[f.Name]; ok && f.Kind == KindLine {
			out[f.Name] = lineBreaks.Replace(s)
		}
	}
	if checkContent(p.Content, out) != nil {
		return nil, false
	}
	return out, true
}

// checkContent is the declarative check of a content, the Direct message's and
// the Template's: required for a required field absent or empty, unknown for an
// undeclared one. Each field gets at most one error: declared fields in order,
// then the undeclared ones by name.
func checkContent(declared []Field, content map[string]string) FieldErrors {
	var errs FieldErrors
	for _, f := range declared {
		if f.Required && content[f.Name] == "" {
			errs = append(errs, FieldError{Field: f.Name, Rule: "required"})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(content)) {
		if !slices.ContainsFunc(declared, func(f Field) bool { return f.Name == name }) {
			errs = append(errs, FieldError{Field: name, Rule: "unknown"})
		}
	}
	return errs
}
