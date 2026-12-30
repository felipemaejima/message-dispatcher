package domain

import (
	"encoding/json"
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
