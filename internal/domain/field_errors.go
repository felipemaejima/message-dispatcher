package domain

import "fmt"

// FieldError is a Rule broken at Field, the JSON path in the input (to[3].external_id).
// Field is empty when the rule is about the input as a whole.
type FieldError struct {
	Field string `json:"field,omitempty"`
	Rule  string `json:"rule"`
}

// FieldErrors is the error the core returns when its input breaks an invariant.
type FieldErrors []FieldError

func (e FieldErrors) Error() string { return fmt.Sprintf("invalid input: %v", []FieldError(e)) }
