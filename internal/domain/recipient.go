package domain

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ExternalIDRule is the rule id breaks as an external_id, or "" when it keeps
// them all: min (empty), max (over 255 characters), control (a control
// character, which Postgres text may not even take), utf8 (invalid UTF-8,
// which only a path can carry, for JSON decodes into valid UTF-8) or dot (. or
// .., path segments a client may resolve away, leaving the Location unreachable).
func ExternalIDRule(id string) string {
	switch {
	case id == "":
		return "min"
	case !utf8.ValidString(id):
		return "utf8"
	case utf8.RuneCountInString(id) > 255:
		return "max"
	case strings.ContainsFunc(id, unicode.IsControl):
		return "control"
	case id == "." || id == "..":
		return "dot"
	}
	return ""
}

// ExternalIDInListRule is the rule id breaks as an external_id of a list in
// which seen holds the valid ones before it: ExternalIDRule's, or unique for
// one seen already. A valid id joins seen.
func ExternalIDInListRule(id string, seen map[string]bool) string {
	rule := ExternalIDRule(id)
	switch {
	case rule != "":
	case seen[id]:
		rule = "unique"
	default:
		seen[id] = true
	}
	return rule
}

// AddressRule is the rule v, as encoding/json decodes it into any, breaks as the
// value of an Address, or "" when it keeps them all: type (not a string),
// required (empty or null) or control (a control character).
func AddressRule(v any) string {
	switch a, ok := v.(string); {
	case v != nil && !ok:
		return "type"
	case a == "":
		return "required"
	case strings.ContainsFunc(a, unicode.IsControl): // Postgres does not even take a NUL
		return "control"
	}
	return ""
}

// MaxNumberDigits is the most digits a number of attributes may have written
// in full, without exponent: jsonb stores 1e131071 in a few bytes but renders
// all its 131072 digits on every read.
const MaxNumberDigits = 100

// AttributesRule is the rule attributes, JSON as encoding/json decodes it into
// any with UseNumber, break as a Recipient's, or "" when they keep them all:
// nul (a NUL in some key or string, which jsonb does not store) or range (a
// number over MaxNumberDigits digits written in full).
func AttributesRule(attributes map[string]any) string {
	switch {
	case some(attributes, hasNul):
		return "nul"
	case some(attributes, func(v any) bool { n, ok := v.(json.Number); return ok && tooLong(n) }):
		return "range"
	}
	return ""
}

// hasNul reports whether v is a string with a NUL, which jsonb does not store.
func hasNul(v any) bool {
	s, ok := v.(string)
	return ok && strings.ContainsRune(s, 0)
}

// MaxItems is the most elements an array, and keys an object, may have at any
// depth of attributes: it bounds what a range of a Template iterates.
const MaxItems = 1000

// CheckItemLimit is the first array or object of v, JSON as encoding/json
// decodes it into any, over MaxItems, depth first and by key, with the rule
// too_many_items, or nil. Field is the path at, v's own, followed by the path
// within v: .key and [i] (attributes.tags[3]). Only the first, for each path
// repeats the keys above it, which are the publisher's, of any size.
func CheckItemLimit(v any, at string) FieldErrors {
	if path, over := firstOverLimit(v); over {
		return FieldErrors{{Field: at + path, Rule: "too_many_items"}}
	}
	return nil
}

func firstOverLimit(v any) (string, bool) {
	switch v := v.(type) {
	case []any:
		if len(v) > MaxItems {
			return "", true
		}
		for i, x := range v {
			if path, over := firstOverLimit(x); over {
				return "[" + strconv.Itoa(i) + "]" + path, true
			}
		}
	case map[string]any:
		if len(v) > MaxItems {
			return "", true
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if path, over := firstOverLimit(v[k]); over {
				return "." + k + path, true
			}
		}
	}
	return "", false
}

// some says whether bad holds for v, JSON as encoding/json decodes it into any,
// or for some key or value within it.
func some(v any, bad func(any) bool) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, func(x any) bool { return some(x, bad) })
	case map[string]any:
		for k, x := range v {
			if bad(k) || some(x, bad) {
				return true
			}
		}
		return false
	}
	return bad(v)
}

// tooLong says whether n, a valid JSON number, has over MaxNumberDigits digits
// written in full: 1e99 has 100, 1e100 and 1e-100 have 101.
func tooLong(n json.Number) bool {
	mantissa, exp, _ := strings.Cut(strings.ToLower(strings.TrimPrefix(string(n), "-")), "e")
	e := 0
	if exp != "" {
		var err error
		if e, err = strconv.Atoi(exp); err != nil || e > MaxNumberDigits || e < -MaxNumberDigits {
			return true
		}
	}
	whole, frac, _ := strings.Cut(mantissa, ".")
	return max(len(whole)+e, 1)+max(len(frac)-e, 0) > MaxNumberDigits
}

// MergePatch is target with patch merged by JSON Merge Patch (RFC 7396): a
// null removes the key, an object merges recursively (over {} when the target
// is not an object), any other value, an array included, replaces. Both are
// JSON as encoding/json decodes it into any. Neither is changed: the result
// gets a new map wherever the patch reaches.
func MergePatch(target, patch any) any {
	p, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	t, _ := target.(map[string]any)
	out := make(map[string]any, len(t)+len(p))
	maps.Copy(out, t)
	for k, v := range p {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = MergePatch(out[k], v)
		}
	}
	return out
}

// RegisteredRecipient is a Recipient of a Project's registry, known by the
// external_id the integrated system picks. Its JSON is the read form, which the
// API answers and the audit_log stores; Addresses and Attributes are never nil.
type RegisteredRecipient struct {
	Project    string            `json:"-"`
	ExternalID string            `json:"external_id"`
	Addresses  map[string]string `json:"addresses"` // by Address label
	Attributes map[string]any    `json:"attributes"`
	CreatedAt  time.Time         `json:"created_at"`
	UpdatedAt  time.Time         `json:"updated_at"`
}

// RecipientPatch is a merge patch of a Recipient: a nil field stays as it is,
// and a field pointing to a nil map, sent as null, is emptied. An Address value
// in it is a string or nil, for its removal.
type RecipientPatch struct{ Addresses, Attributes *map[string]any }

// Patched is r with patch merged into its addresses and into its attributes, each
// by MergePatch, and updated at at, plus whether that changed anything: when not,
// it is r as it was. When patch carries attributes, a result breaking
// CheckItemLimit is refused with its FieldErrors, at attributes, instead: a
// patch of addresses alone leaves the attributes, of a Recipient stored before
// the limit, as they are.
func (r RegisteredRecipient) Patched(patch RecipientPatch, at time.Time) (RegisteredRecipient, bool, FieldErrors) {
	out := r
	if patch.Addresses != nil {
		current := make(map[string]any, len(r.Addresses))
		for label, a := range r.Addresses {
			current[label] = a
		}
		out.Addresses = map[string]string{}
		for label, a := range mergeField(current, *patch.Addresses) {
			out.Addresses[label] = a.(string)
		}
	}
	if patch.Attributes != nil {
		out.Attributes = mergeField(r.Attributes, *patch.Attributes)
		if over := CheckItemLimit(out.Attributes, "attributes"); over != nil {
			return r, false, over
		}
	}
	if maps.Equal(out.Addresses, r.Addresses) && sameJSON(out.Attributes, r.Attributes) {
		return r, false, nil
	}
	out.UpdatedAt = at
	return out, true, nil
}

// mergeField is target with patch merged, or {} for a nil patch, a field sent as null.
func mergeField(target, patch map[string]any) map[string]any {
	if patch == nil {
		return map[string]any{}
	}
	return MergePatch(target, patch).(map[string]any)
}

// sameJSON says whether a and b, decoded JSON, encode the same; nil is {}.
func sameJSON(a, b map[string]any) bool {
	x, _ := json.Marshal(a) // decoded JSON always encodes
	y, _ := json.Marshal(b)
	return len(a) == 0 && len(b) == 0 || bytes.Equal(x, y)
}

// AddressOn is the Address a Recipient gets on a Channel that reads label: its
// inline one in label, else its registered one in label; without either, the
// reason its Delivery is skipped, or no Address and no reason when the
// Channel's Provider declares the Address optional, which only a Provider that
// reaches the Recipient without it does (ProviderFields.AddressOptional).
// registered is its Addresses in the registry, and found whether it is
// registered at all. The Direct message and the flow_batch of flows choose by it.
func AddressOn(label string, inline, registered map[string]string, found, optional bool) (string, DeliveryReason) {
	if a, ok := inline[label]; ok {
		return a, ""
	}
	if a, ok := registered[label]; ok {
		return a, ""
	}
	if !found && len(inline) == 0 { // no Recipient at all: an optional Address does not reach one
		return "", RecipientNotFound
	}
	if optional {
		return "", ""
	}
	return "", MissingAddress
}
