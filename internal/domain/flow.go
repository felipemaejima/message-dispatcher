package domain

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"
)

// Flow reacts to the Events named Event by sending the Template to the
// audience of its Groups. Its JSON is the read form, which the API answers and
// the audit_log stores; its key never changes. The store keeps the Template by
// the internal id of its live incarnation, and the read gives back its key.
type Flow struct {
	Project   string    `json:"-"`
	Key       string    `json:"key"`      // by ValidSlug
	Event     string    `json:"event"`    // by ValidEventName
	Template  string    `json:"template"` // the key of a live Template of the Project
	Groups    []string  `json:"groups"`   // keys of the Project's Groups, in byte order, none repeated; [] for none
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// FlowPatch is a PATCH of a Flow: a nil field keeps the current value, and
// Groups replaces the whole list.
type FlowPatch struct {
	Event, Template *string
	Groups          *[]string
}

// Patched is f with p applied at at, and whether it changed: an unchanged
// Flow keeps its UpdatedAt. The Groups compare as a set.
func (f Flow) Patched(p FlowPatch, at time.Time) (Flow, bool) {
	next := f
	if p.Event != nil {
		next.Event = *p.Event
	}
	if p.Template != nil {
		next.Template = *p.Template
	}
	if p.Groups != nil {
		next.Groups = slices.Sorted(slices.Values(*p.Groups))
		if next.Groups == nil {
			next.Groups = []string{}
		}
	}
	if next.Event == f.Event && next.Template == f.Template && slices.Equal(next.Groups, f.Groups) {
		return f, false
	}
	next.UpdatedAt = at
	return next, true
}

var eventName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

// ValidEventName says whether s is the name of an Event: the name of the
// envelope and the event of a Flow.
func ValidEventName(s string) bool { return eventName.MatchString(s) }

// BatchSize is the most Recipients of a page of Group in a FlowBatch: the
// constant the benchmark calibrates (docs/specs/flows.md#audiência).
const BatchSize = 1000

// FlowRef names a Flow in a FlowBatch: its internal id, which tells its
// incarnations apart, and its key, for the history of a Flow already deleted.
type FlowRef struct {
	ID  int64  `json:"id"`
	Key string `json:"key"`
}

// FlowBatch is the internal lot of an Event's expansion, for one Flow: the
// Event's name and data, the frozen version of the Template and the
// Recipients, those of to on page 0 and a page of Group from page 1. Its
// identity is (ID, Flow.ID, Page), deterministic.
// ponytail: data repetido por lote; um data de 1 MiB com um Group de 1M dá ~1 GB no broker. Lote apontando para o Event no Postgres se o S4 ou o disco reclamarem.
// ponytail: e o Encode o recodifica a cada lote (~1 GB de JSON na mesma conta). Codificar o data uma vez por Flow se o S4 acusar a CPU da expansão.
type FlowBatch struct {
	Envelope
	Name       string
	Data       map[string]any
	Flow       FlowRef
	Template   TemplateRef
	Page       int
	Recipients []Recipient // at least 1; without Save
}

// Encode is b on the queue. Without a cap of MaxPublicationSize: the largest,
// 1,000 external_ids and a data of 1 MiB, is about 1.3 MiB.
func (b FlowBatch) Encode() []byte {
	type recipient struct {
		ExternalID string            `json:"external_id,omitempty"`
		Addresses  map[string]string `json:"addresses,omitempty"`
		Attributes map[string]any    `json:"attributes,omitempty"`
	}
	recipients := make([]recipient, len(b.Recipients))
	for i, r := range b.Recipients {
		recipients[i] = recipient{r.ExternalID, r.Addresses, r.Attributes}
	}
	data := b.Data
	if data == nil {
		data = map[string]any{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // as the API publishes: the data as it came
	// Decoded JSON and plain fields always encode.
	_ = enc.Encode(struct {
		Version    int         `json:"version"`
		Type       string      `json:"type"`
		Project    string      `json:"project"`
		ID         string      `json:"id"`
		OccurredAt string      `json:"occurred_at"`
		Name       string      `json:"name"`
		Data       any         `json:"data"`
		Flow       FlowRef     `json:"flow"`
		Template   TemplateRef `json:"template"`
		Page       int         `json:"page"`
		Recipients []recipient `json:"recipients"`
	}{2, TypeFlowBatch, b.Project, b.ID.String(), b.OccurredAt.UTC().Format(time.RFC3339Nano), b.Name, data, b.Flow, b.Template, b.Page, recipients})
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// ParseFlowBatch reads a FlowBatch off the queue and validates its structure,
// the Recipients by the rules of the Direct message's to.
func ParseFlowBatch(body []byte) (FlowBatch, error) {
	return parseAs(body, TypeFlowBatch, func(e Envelope) FlowBatch { return FlowBatch{Envelope: e} })
}

// TriggeredFlow is a Flow an Event triggers, as its expansion reads it: the
// current version of its Template, with what that version requires, and the
// keys of its Groups.
type TriggeredFlow struct {
	FlowRef
	Template TemplateRef
	Required []string
	Groups   []string
}

// FlowRunStatus is where a Flow run stands: blocked moves to expanded on a
// re-expansion, and expanded never changes again.
type FlowRunStatus string

const (
	FlowRunExpanded FlowRunStatus = "expanded"
	FlowRunBlocked  FlowRunStatus = "blocked"
)

// FlowRunMissingData is the reason of a blocked Flow run: the data lacks a
// path its Template's version requires.
const FlowRunMissingData = "missing_data"

// FlowRun is the run of a Flow an Event triggered, one per (Publication, Flow).
type FlowRun struct {
	ID             uuid.UUID // FlowRunID
	OccurredAt     time.Time // the Publication's
	Project        string
	PublicationID  uuid.UUID
	Flow           FlowRef
	Template       TemplateRef // the frozen version
	Status         FlowRunStatus
	Reason         string   // FlowRunMissingData when blocked
	Missing        []string // the paths that lacked, when blocked
	RecipientCount int      // the Recipients emitted, when expanded
	At             time.Time
}

// FlowRunID is the id of the run of the Flow flowID for the Publication of
// project: a UUID v5 in the namespace of the Delivery id.
func FlowRunID(project string, publication uuid.UUID, flowID int64) uuid.UUID {
	return uuidV5(deliveryNamespace, strings.Join([]string{project, publication.String(), strconv.FormatInt(flowID, 10)}, "\x00"))
}
