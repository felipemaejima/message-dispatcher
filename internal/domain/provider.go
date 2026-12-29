package domain

import (
	"maps"
	"slices"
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
// credentials, and the content a Delivery through it carries.
type ProviderFields struct {
	Settings    []Field `json:"settings"`
	Credentials []Field `json:"credentials"`
	Content     []Field `json:"content"`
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
