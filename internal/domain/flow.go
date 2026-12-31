package domain

import (
	"regexp"
	"slices"
	"time"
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
