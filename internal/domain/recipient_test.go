package domain

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

// decoded is s as encoding/json reads it.
func decoded(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return v
}

func TestIntegratedSystemPatchingARecipientGetsTheRFC7396Merge(t *testing.T) {
	for _, c := range []struct{ name, target, patch, want string }{
		{"null removes the key", `{"email": "a@b.com", "phone": "+55"}`, `{"phone": null}`, `{"email": "a@b.com"}`},
		{"an absent key stays", `{"email": "a@b.com"}`, `{"plan": "pro"}`, `{"email": "a@b.com", "plan": "pro"}`},
		{"a nested object merges", `{"prefs": {"lang": "pt", "tz": "BRT"}}`, `{"prefs": {"tz": null, "theme": "dark"}}`, `{"prefs": {"lang": "pt", "theme": "dark"}}`},
		{"an object merges over a non-object", `{"prefs": "none"}`, `{"prefs": {"lang": "pt"}}`, `{"prefs": {"lang": "pt"}}`},
		{"an object merges over {} when absent, nulls dropped", `{}`, `{"prefs": {"lang": "pt", "tz": null}}`, `{"prefs": {"lang": "pt"}}`},
		{"an array replaces whole", `{"tags": ["a", "b"]}`, `{"tags": ["c"]}`, `{"tags": ["c"]}`},
		{"a scalar replaces an object", `{"prefs": {"lang": "pt"}}`, `{"prefs": 1}`, `{"prefs": 1}`},
		{"a non-object patch replaces the target", `{"a": 1}`, `["x"]`, `["x"]`},
	} {
		target := decoded(t, c.target)

		got, _ := json.Marshal(MergePatch(target, decoded(t, c.patch)))

		want, _ := json.Marshal(decoded(t, c.want))
		if string(got) != string(want) {
			t.Errorf("%s: got %s, want %s", c.name, got, want)
		}
		if again, _ := json.Marshal(target); string(again) != string(mustMarshal(t, decoded(t, c.target))) {
			t.Errorf("%s: target became %s, want it untouched", c.name, again)
		}
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A path normalizer (curl, proxies) resolves the segments . and .., so a
// Recipient so named could not be reached at its Location.
func TestIntegratedSystemNamingARecipientDotOrDotDotIsRefused(t *testing.T) {
	for id, want := range map[string]string{".": "dot", "..": "dot", "...": "", "a..": "", ".a": ""} {
		if got := ExternalIDRule(id); got != want {
			t.Errorf("ExternalIDRule(%q) = %q, want %q", id, got, want)
		}
	}
}

// items is a list of n numbers, and keys an object of n keys, as encoding/json decodes them.
func items(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = json.Number("1")
	}
	return out
}

func keys(n int) map[string]any {
	out := map[string]any{}
	for i := range n {
		out[fmt.Sprintf("k%d", i)] = true
	}
	return out
}

// A range over the attributes iterates every element: two nested over 500
// thousand would take an hour of CPU per Delivery, so no array and no object
// passes 1,000. Only the first is told: each path repeats the keys above it,
// which are the publisher's, of any size.
func TestSystemPublishingAttributesWithOver1000ItemsInAnArrayOrObjectHasTheFirstRefusedAtItsPath(t *testing.T) {
	kept := map[string]any{"list": items(MaxItems), "obj": keys(MaxItems), "deep": []any{map[string]any{"x": items(MaxItems)}}}
	if got := CheckItemLimit(kept, "attributes"); got != nil {
		t.Errorf("1,000 items and keys: %v, want none", got)
	}
	rootOver := keys(MaxItems + 1)
	rootOver["k0"] = items(MaxItems + 1)
	for name, c := range map[string]struct {
		value any
		path  string
	}{
		"an array":                      {items(MaxItems + 1), "attributes"},
		"an object":                     {keys(MaxItems + 1), "attributes"},
		"the object first, then within": {rootOver, "attributes"},
		"a nested array":                {map[string]any{"a": map[string]any{"tags": items(MaxItems + 1)}}, "attributes.a.tags"},
		"a nested object, by key":       {map[string]any{"b": items(MaxItems + 1), "a": []any{true, keys(MaxItems + 1)}}, "attributes.a[1]"},
	} {
		got := CheckItemLimit(c.value, "attributes")

		if want := (FieldErrors{{Field: c.path, Rule: "too_many_items"}}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
}

func TestRecipientWithoutTheChannelsLabelIsDeliveredWhenTheProviderDoesNotRequireAnAddress(t *testing.T) {
	registered := map[string]string{"email": "a@x.com"}

	for name, c := range map[string]struct {
		inline   map[string]string
		found    bool
		optional bool
		address  string
		reason   DeliveryReason
	}{
		"registered under another label, Address required": {nil, true, false, "", MissingAddress},
		"registered under another label, Address optional": {nil, true, true, "", ""},
		"inline under another label, Address optional":     {map[string]string{"email": "b@x.com"}, false, true, "", ""},
		"not in the registry, Address optional":            {nil, false, true, "", RecipientNotFound},
		"with the label, Address optional":                 {map[string]string{"discord_user_id": "1"}, true, true, "1", ""},
	} {
		address, reason := AddressOn("discord_user_id", c.inline, registered, c.found, c.optional)

		if address != c.address || reason != c.reason {
			t.Errorf("%s: got %q, %q; want %q, %q", name, address, reason, c.address, c.reason)
		}
	}
}
