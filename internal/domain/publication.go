package domain

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"
)

// MaxPublicationSize is the most a serialized Publication may weigh.
const MaxPublicationSize = 1 << 20

// MaxRecipients is the most Recipients a Direct message names in to.
const MaxRecipients = 1000

// DaysAhead is how far past now occurred_at may be. The history partitions
// go one day further, for the hour after midnight UTC before the next tick.
const DaysAhead = 7

// TypeDirectMessage is the type of a Direct message in the envelope.
const TypeDirectMessage = "direct_message"

// DirectMessage is a Publication of type direct_message as read: the same
// content for every Recipient, by Channel name. OccurredAt is in UTC,
// truncated to microseconds, as Postgres keeps it.
type DirectMessage struct {
	Project    string
	ID         uuid.UUID
	OccurredAt time.Time
	Content    map[string]map[string]any // opaque per Channel, held against its Provider by the worker
	To         []Recipient
}

// Recipient is who a Delivery goes to. attributes and save are validated and
// ignored until recipients-groups.
type Recipient struct {
	ExternalID string            // "" when absent
	Addresses  map[string]string // nil when absent; by Address label
}

// Identity is what the Delivery id hashes for the Recipient at position in to:
// e: and its external_id, or p: and the position when it only has Addresses.
func (r Recipient) Identity(position int) string {
	if r.ExternalID != "" {
		return "e:" + r.ExternalID
	}
	return fmt.Sprintf("p:%d", position)
}

// Reason is why a Publication goes to the dead-letter: the same value in the
// x-dispatcher-reason header, in rejected_publications and in metrics.
type Reason string

const (
	ReasonMalformed          Reason = "malformed"           // the body is not a JSON object
	ReasonTooLarge           Reason = "too_large"           // over MaxPublicationSize
	ReasonUnsupportedVersion Reason = "unsupported_version" // version absent or not 2
	ReasonUnknownType        Reason = "unknown_type"        // type absent or not handled
	ReasonInvalid            Reason = "invalid"             // the structural validation failed
	ReasonUnknownProject     Reason = "unknown_project"     // the project does not exist
	ReasonOutOfWindow        Reason = "out_of_window"       // occurred_at outside the window
)

// Rejection is a Publication refused before any Delivery: Errors lists the
// broken fields of ReasonInvalid.
type Rejection struct {
	Reason Reason
	Errors FieldErrors
}

func (r *Rejection) Error() string {
	return fmt.Sprintf("publication rejected: %s %v", r.Reason, []FieldError(r.Errors))
}

// ParseDirectMessage reads a Publication body, from the queue or stamped by the
// API, and validates its structure. On a *Rejection it still returns the
// project and id it could read, for the log. Unknown fields are ignored.
func ParseDirectMessage(body []byte) (DirectMessage, error) {
	if len(body) > MaxPublicationSize {
		return DirectMessage{}, &Rejection{Reason: ReasonTooLarge}
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return DirectMessage{}, &Rejection{Reason: ReasonMalformed}
	}
	var m DirectMessage
	var errs FieldErrors
	broken := func(field, rule string) { errs = append(errs, FieldError{Field: field, Rule: rule}) }
	switch p, ok := raw["project"].(string); {
	case raw["project"] == nil:
		broken("project", "required")
	case !ok:
		broken("project", "type")
	case !ValidProjectSlug(p):
		broken("project", "pattern")
	default:
		m.Project = p
	}
	switch id, ok := raw["id"].(string); {
	case raw["id"] == nil:
		broken("id", "required")
	case !ok:
		broken("id", "type")
	default:
		var err error
		// The nil UUID stands for "no id" in rejected_publications, so it is no id here either.
		if m.ID, err = uuid.Parse(id); err != nil || m.ID == (uuid.UUID{}) {
			broken("id", "uuid")
		}
	}
	if raw["version"] != float64(2) {
		return m, &Rejection{Reason: ReasonUnsupportedVersion}
	}
	if raw["type"] != TypeDirectMessage {
		return m, &Rejection{Reason: ReasonUnknownType}
	}
	switch at, ok := raw["occurred_at"].(string); {
	case raw["occurred_at"] == nil:
		broken("occurred_at", "required")
	case !ok:
		broken("occurred_at", "type")
	default:
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			broken("occurred_at", "rfc3339")
		}
		m.OccurredAt = t.UTC().Truncate(time.Microsecond)
	}
	m.Content, errs = readContent(raw["content"], errs)
	m.To, errs = readRecipients(raw["to"], errs)
	if errs != nil {
		return m, &Rejection{Reason: ReasonInvalid, Errors: errs}
	}
	return m, nil
}

func readContent(v any, errs FieldErrors) (map[string]map[string]any, FieldErrors) {
	obj, ok := v.(map[string]any)
	switch {
	case v == nil:
		return nil, append(errs, FieldError{Field: "content", Rule: "required"})
	case !ok:
		return nil, append(errs, FieldError{Field: "content", Rule: "type"})
	case len(obj) == 0:
		return nil, append(errs, FieldError{Field: "content", Rule: "min"})
	}
	content := map[string]map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(obj)) {
		if !ValidChannelName(name) {
			errs = append(errs, FieldError{Field: "content." + name, Rule: "pattern"})
		}
		fields, ok := obj[name].(map[string]any)
		if !ok {
			errs = append(errs, FieldError{Field: "content." + name, Rule: "type"})
		}
		content[name] = fields
	}
	return content, errs
}

func readRecipients(v any, errs FieldErrors) ([]Recipient, FieldErrors) {
	list, ok := v.([]any)
	switch {
	case v == nil:
		return nil, append(errs, FieldError{Field: "to", Rule: "required"})
	case !ok:
		return nil, append(errs, FieldError{Field: "to", Rule: "type"})
	case len(list) == 0:
		return nil, append(errs, FieldError{Field: "to", Rule: "min"})
	case len(list) > MaxRecipients:
		return nil, append(errs, FieldError{Field: "to", Rule: "max"})
	}
	to := make([]Recipient, len(list))
	seen := map[string]bool{}
	for i, item := range list {
		at := fmt.Sprintf("to[%d]", i)
		broken := func(field, rule string) { errs = append(errs, FieldError{Field: at + field, Rule: rule}) }
		obj, ok := item.(map[string]any)
		if !ok {
			broken("", "type")
			continue
		}
		r := &to[i]
		if v, present := obj["external_id"]; present {
			id, ok := v.(string)
			switch {
			case !ok:
				broken(".external_id", "type")
			case id == "":
				broken(".external_id", "min")
			case utf8.RuneCountInString(id) > 255:
				broken(".external_id", "max")
			case strings.ContainsFunc(id, unicode.IsControl):
				broken(".external_id", "control")
			case seen[id]:
				broken(".external_id", "unique")
			default:
				r.ExternalID, seen[id] = id, true
			}
		}
		if v, present := obj["addresses"]; present {
			addresses, ok := v.(map[string]any)
			if !ok {
				broken(".addresses", "type")
			}
			for _, label := range slices.Sorted(maps.Keys(addresses)) {
				if !ValidAddressLabel(label) {
					broken(".addresses."+label, "pattern")
				}
				switch a, ok := addresses[label].(string); {
				case addresses[label] != nil && !ok:
					broken(".addresses."+label, "type")
				case a == "":
					broken(".addresses."+label, "required")
				case strings.ContainsFunc(a, unicode.IsControl): // Postgres text does not even take a NUL
					broken(".addresses."+label, "control")
				default:
					if r.Addresses == nil {
						r.Addresses = map[string]string{}
					}
					r.Addresses[label] = a
				}
			}
		}
		if v, present := obj["attributes"]; present {
			if _, ok := v.(map[string]any); !ok {
				broken(".attributes", "type")
			}
		}
		if v, present := obj["save"]; present {
			save, ok := v.(bool)
			switch {
			case !ok:
				broken(".save", "type")
			case save && obj["external_id"] == nil:
				broken(".save", "external_id")
			}
		}
		if addresses, _ := obj["addresses"].(map[string]any); obj["external_id"] == nil && len(addresses) == 0 {
			broken("", "required")
		}
	}
	return to, errs
}
