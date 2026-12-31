package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"
	"uuid"
)

// MaxPublicationSize is the most a serialized Publication may weigh.
const MaxPublicationSize = 1 << 20

// MaxRecipients is the most Recipients a Publication names in to.
const MaxRecipients = 1000

// DaysAhead is how far past now occurred_at may be. The history partitions
// go one day further, for the hour after midnight UTC before the next tick.
const DaysAhead = 7

// The types of the envelope the worker handles.
const (
	TypeDirectMessage  = "direct_message"
	TypeEvent          = "event"
	TypeFlowBatch      = "flow_batch"      // internal, out of the public contract (docs/specs/flows.md#flow_batch)
	TypeDeliveryReport = "delivery_report" // internal, and no Publication (docs/specs/delivery-reports.md#delivery_report-na-fila)
)

// Envelope is what every Publication carries, as read. OccurredAt is in UTC,
// truncated to microseconds, as Postgres keeps it.
type Envelope struct {
	Project    string
	ID         uuid.UUID
	OccurredAt time.Time
}

// DirectMessage is a Publication of type direct_message as read: the same
// content for every Recipient, by Channel name.
type DirectMessage struct {
	Envelope
	Content map[string]map[string]any // opaque per Channel, held against its Provider by the worker
	To      []Recipient
}

// Event is a Publication of type event as read: the Flows of Name react to it
// (docs/specs/flows.md#event).
type Event struct {
	Envelope
	Name string
	Data map[string]any // {} when absent; numbers stay json.Number, every digit kept
	To   []Recipient    // 0 to MaxRecipients
}

// Recipient is who a Delivery goes to. With Save, its Addresses and Attributes
// merge into the registry (docs/specs/recipients-groups.md).
type Recipient struct {
	ExternalID string            // "" when absent
	Addresses  map[string]string // nil when absent; by Address label
	Attributes map[string]any    // nil when absent; numbers stay json.Number, every digit kept
	Save       bool
}

// Patch is the merge patch of r's save: its Addresses and its Attributes, a
// field r has not stays as it is.
func (r Recipient) Patch() RecipientPatch {
	var p RecipientPatch
	if r.Addresses != nil {
		addresses := make(map[string]any, len(r.Addresses))
		for label, a := range r.Addresses {
			addresses[label] = a
		}
		p.Addresses = &addresses
	}
	if r.Attributes != nil {
		p.Attributes = &r.Attributes
	}
	return p
}

// Identity is what the Delivery id hashes for the Recipient at position in to:
// e: and its external_id, or p: and the position when it only has Addresses.
func (r Recipient) Identity(position int) string {
	if r.ExternalID != "" {
		return "e:" + r.ExternalID
	}
	return fmt.Sprintf("p:%d", position)
}

// Queue is where a message goes on the broker; the adapter maps it to its own
// name. The value is also the queue label of the Consumer metrics.
type Queue string

const (
	QueueDefault Queue = "default" // Direct messages, Events and whoever publishes straight to the broker
	QueueBulk    Queue = "bulk"    // the bulky, consumed in parallel without priority (ADR 0004)
)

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
	// ReasonDeliveryLimit is the Redis adapter's poison: the entry crashed the
	// replicas over the delivery limit. Never a row of the rejected_publications
	// table, though the metric counts it.
	ReasonDeliveryLimit Reason = "delivery_limit"
	// ReasonPostgresError is a Postgres failure that is not transient: a
	// redelivery would meet it again. Never a row of rejected_publications,
	// which would touch Postgres too, though the metric counts it.
	ReasonPostgresError Reason = "postgres_error"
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
	return parseAs(body, TypeDirectMessage, func(e Envelope) DirectMessage { return DirectMessage{Envelope: e} })
}

// ParseEvent is ParseDirectMessage for an Event.
func ParseEvent(body []byte) (Event, error) {
	return parseAs(body, TypeEvent, func(e Envelope) Event { return Event{Envelope: e} })
}

// parseAs is parseBody of body as typ, read as T, or, refused before its type
// was known, the Envelope it could read in a T.
func parseAs[T any](body []byte, typ string, wrap func(Envelope) T) (T, error) {
	p, err := parseBody(body, typ)
	switch p := p.(type) {
	case T:
		return p, err
	case Envelope:
		return wrap(p), err
	}
	var zero T
	return zero, err
}

// ParsePublication reads a body off the queue by its type: a DirectMessage, an
// Event, a FlowBatch or a delivery_report's ReportRecord, or, refused before
// its type was known, the Envelope it could read.
func ParsePublication(body []byte) (any, error) {
	return parseBody(body, TypeDirectMessage, TypeEvent, TypeFlowBatch, TypeDeliveryReport)
}

// parseBody reads body as a Publication of one of types and validates its
// structure: the envelope, then the fields of its type. A Direct message or an
// Event over MaxPublicationSize is too_large, read without its envelope nor
// the rest of its fields; a flow_batch has no cap
// (docs/specs/flows.md#too_large-por-tipo).
func parseBody(body []byte, types ...string) (any, error) {
	if len(body) > MaxPublicationSize {
		var top map[string]json.RawMessage // the fields left raw: only the type is decoded
		var typ string
		if json.Unmarshal(body, &top) == nil && json.Unmarshal(top["type"], &typ) == nil && (typ == TypeDirectMessage || typ == TypeEvent) {
			return Envelope{}, &Rejection{Reason: ReasonTooLarge}
		}
	}
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()                                                                          // attributes go to the registry with every digit
	if err := dec.Decode(&raw); err != nil || raw == nil || dec.Decode(new(any)) != io.EOF { // EOF: nothing after the object
		return Envelope{}, &Rejection{Reason: ReasonMalformed}
	}
	if raw["type"] == TypeDeliveryReport && slices.Contains(types, TypeDeliveryReport) { // no id nor occurred_at: no envelope
		return readReport(raw)
	}
	var e Envelope
	var errs FieldErrors
	broken := func(field, rule string) { errs = append(errs, FieldError{Field: field, Rule: rule}) }
	switch p, ok := raw["project"].(string); {
	case raw["project"] == nil:
		broken("project", "required")
	case !ok:
		broken("project", "type")
	case !ValidSlug(p):
		broken("project", "pattern")
	default:
		e.Project = p
	}
	switch id, ok := raw["id"].(string); {
	case raw["id"] == nil:
		broken("id", "required")
	case !ok:
		broken("id", "type")
	default:
		var err error
		// The nil UUID stands for "no id" in rejected_publications, so it is no id here either.
		if e.ID, err = uuid.Parse(id); err != nil || e.ID == (uuid.UUID{}) {
			broken("id", "uuid")
		}
	}
	if v, _ := raw["version"].(json.Number); !isTwo(v) {
		return e, &Rejection{Reason: ReasonUnsupportedVersion}
	}
	typ, _ := raw["type"].(string)
	if !slices.Contains(types, typ) {
		return e, &Rejection{Reason: ReasonUnknownType}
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
		e.OccurredAt = t.UTC().Truncate(time.Microsecond)
	}
	var p any
	switch typ {
	case TypeDirectMessage:
		m := DirectMessage{Envelope: e}
		m.Content, errs = readContent(raw["content"], errs)
		m.To, errs = readRecipients(raw["to"], "to", 1, errs)
		p = m
	case TypeEvent:
		ev := Event{Envelope: e}
		ev.Name, errs = readEventName(raw["name"], errs)
		ev.Data, errs = readData(raw["data"], errs)
		if raw["to"] != nil {
			ev.To, errs = readRecipients(raw["to"], "to", 0, errs)
		}
		p = ev
	case TypeFlowBatch:
		b := FlowBatch{Envelope: e}
		b.Name, errs = readEventName(raw["name"], errs)
		b.Data, errs = readData(raw["data"], errs)
		flow, _ := raw["flow"].(map[string]any)
		b.Flow.ID, errs = readInt(flow["id"], "flow.id", 1, errs)
		if b.Flow.Key, _ = flow["key"].(string); !ValidSlug(b.Flow.Key) {
			errs = append(errs, FieldError{Field: "flow.key", Rule: "pattern"})
		}
		template, _ := raw["template"].(map[string]any)
		if b.Template.Key, _ = template["key"].(string); !ValidSlug(b.Template.Key) {
			errs = append(errs, FieldError{Field: "template.key", Rule: "pattern"})
		}
		var version, page int64
		version, errs = readInt(template["version"], "template.version", 1, errs)
		page, errs = readInt(raw["page"], "page", 0, errs)
		b.Template.Version, b.Page = int(version), int(page)
		b.Recipients, errs = readRecipients(raw["recipients"], "recipients", 1, errs)
		p = b
	}
	if errs != nil {
		return p, &Rejection{Reason: ReasonInvalid, Errors: errs}
	}
	return p, nil
}

func readEventName(v any, errs FieldErrors) (string, FieldErrors) {
	name, ok := v.(string)
	switch {
	case v == nil:
		return "", append(errs, FieldError{Field: "name", Rule: "required"})
	case !ok:
		return "", append(errs, FieldError{Field: "name", Rule: "type"})
	case !ValidEventName(name):
		return "", append(errs, FieldError{Field: "name", Rule: "pattern"})
	}
	return name, errs
}

// readData is the data of an Event: an object, {} when absent, within
// CheckItemLimit.
func readData(v any, errs FieldErrors) (map[string]any, FieldErrors) {
	if v == nil {
		return map[string]any{}, errs
	}
	data, ok := v.(map[string]any)
	if !ok {
		return nil, append(errs, FieldError{Field: "data", Rule: "type"})
	}
	return data, append(errs, CheckItemLimit(data, "data")...)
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
		if !ValidSlug(name) {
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

// readInt is v as an integer of at least least, at field.
func readInt(v any, field string, least int64, errs FieldErrors) (int64, FieldErrors) {
	n, ok := v.(json.Number)
	i, err := n.Int64()
	switch {
	case v == nil:
		return 0, append(errs, FieldError{Field: field, Rule: "required"})
	case !ok || err != nil:
		return 0, append(errs, FieldError{Field: field, Rule: "type"})
	case i < least:
		return 0, append(errs, FieldError{Field: field, Rule: "min"})
	}
	return i, errs
}

// readRecipients is the list at field of at least least and at most
// MaxRecipients Recipients, by the rules of the Direct message's to.
func readRecipients(v any, field string, least int, errs FieldErrors) ([]Recipient, FieldErrors) {
	list, ok := v.([]any)
	switch {
	case v == nil:
		return nil, append(errs, FieldError{Field: field, Rule: "required"})
	case !ok:
		return nil, append(errs, FieldError{Field: field, Rule: "type"})
	case len(list) < least:
		return nil, append(errs, FieldError{Field: field, Rule: "min"})
	case len(list) > MaxRecipients:
		return nil, append(errs, FieldError{Field: field, Rule: "max"})
	}
	to := make([]Recipient, len(list))
	seen := map[string]bool{}
	for i, item := range list {
		at := fmt.Sprintf("%s[%d]", field, i)
		broken := func(field, rule string) { errs = append(errs, FieldError{Field: at + field, Rule: rule}) }
		obj, ok := item.(map[string]any)
		if !ok {
			broken("", "type")
			continue
		}
		r := &to[i]
		if v, present := obj["external_id"]; present {
			id, ok := v.(string)
			switch rule := ExternalIDInListRule(id, seen); {
			case !ok:
				broken(".external_id", "type")
			case rule != "":
				broken(".external_id", rule)
			default:
				r.ExternalID = id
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
				if rule := AddressRule(addresses[label]); rule != "" {
					broken(".addresses."+label, rule)
				} else {
					if r.Addresses == nil {
						r.Addresses = map[string]string{}
					}
					r.Addresses[label] = addresses[label].(string)
				}
			}
		}
		if v, present := obj["attributes"]; present {
			if r.Attributes, ok = v.(map[string]any); !ok {
				broken(".attributes", "type")
			} else if rule := AttributesRule(r.Attributes); rule != "" {
				broken(".attributes", rule)
			} else {
				for _, e := range CheckItemLimit(r.Attributes, ".attributes") {
					broken(e.Field, e.Rule)
				}
			}
		}
		if v, present := obj["save"]; present {
			switch r.Save, ok = v.(bool); {
			case !ok:
				broken(".save", "type")
			case r.Save && obj["external_id"] == nil:
				broken(".save", "external_id")
			}
		}
		if addresses, _ := obj["addresses"].(map[string]any); obj["external_id"] == nil && len(addresses) == 0 {
			broken("", "required")
		}
	}
	return to, errs
}

// isTwo says whether v is the number 2, in any form JSON writes it (2, 2.0, 2e0).
func isTwo(v json.Number) bool {
	f, err := v.Float64()
	return err == nil && f == 2
}
