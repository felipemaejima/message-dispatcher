package domain

import "fmt"

// FieldError is a Rule broken at Field, the JSON path in the input (to[3].external_id).
// Field is empty when the rule is about the input as a whole.
type FieldError struct {
	Field string `json:"field,omitempty"`
	Rule  string `json:"rule"`
	// Message is the template compiler's own words on a syntax or escape error,
	// for the detail of the answer; never in errors[].
	Message string `json:"-"`
}

// FieldErrors is the error the core returns when its input breaks an invariant.
type FieldErrors []FieldError

func (e FieldErrors) Error() string { return fmt.Sprintf("invalid input: %v", []FieldError(e)) }

// InvalidConfiguration is a well-formed write that the current configuration
// refuses: Errors lists the broken fields (a Provider out of the registry, its
// declaration), or Detail carries the Provider's own validation message.
type InvalidConfiguration struct {
	Errors FieldErrors
	Detail string
}

func (e InvalidConfiguration) Error() string {
	return fmt.Sprintf("invalid configuration: %v %s", []FieldError(e.Errors), e.Detail)
}

// InUse refuses a write that would leave a resource others cite without
// service: Templates or Flows are the keys of those that cite it, in byte
// order. Nothing was written.
type InUse struct {
	Templates []string
	Flows     []string
}

func (e InUse) Error() string {
	return fmt.Sprintf("in use by templates %v, flows %v", e.Templates, e.Flows)
}

// RecipientRefused is a save of several Recipients refused for the one
// ExternalID: Errors are at its own fields (attributes.tags), and nothing was
// written. Its text carries neither, which are the publisher's data.
type RecipientRefused struct {
	ExternalID string
	Errors     FieldErrors
}

func (e RecipientRefused) Error() string { return "a recipient of the save is out of the rules" }
