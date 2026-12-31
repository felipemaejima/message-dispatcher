package domain

import (
	"reflect"
	"testing"
)

var mailLike = ProviderFields{
	Settings: []Field{
		{Name: "from", Kind: KindString, Required: true},
		{Name: "retries", Kind: KindNumber},
		{Name: "sandbox", Kind: KindBoolean},
	},
	Credentials: []Field{{Name: "api_key", Kind: KindString, Required: true}},
}

func TestProjectConfiguringAChannelSeesEveryBrokenFieldAtOnce(t *testing.T) {
	got := mailLike.Check(
		map[string]any{"retries": "3", "sandbox": map[string]any{"on": true}, "zeta": 1, "alpha": 1},
		map[string]any{"api_key": ""},
	)

	want := FieldErrors{
		{Field: "settings.from", Rule: "required"},
		{Field: "settings.retries", Rule: "kind"},
		{Field: "settings.sandbox", Rule: "kind"},
		{Field: "settings.alpha", Rule: "unknown"},
		{Field: "settings.zeta", Rule: "unknown"},
		{Field: "credentials.api_key", Rule: "required"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestProjectConfiguringAChannelWithValuesOfTheDeclaredKindsPasses(t *testing.T) {
	got := mailLike.Check(
		map[string]any{"from": "a@x.com", "retries": float64(3), "sandbox": false},
		map[string]any{"api_key": "re_123"},
	)

	if got != nil {
		t.Errorf("got %v, want nil", got)
	}
}

func TestProjectOmittingTheObjectsOfAProviderWithoutRequiredFieldsPasses(t *testing.T) {
	optional := ProviderFields{Settings: []Field{{Name: "latency_ms", Kind: KindNumber}}}

	if got := optional.Check(nil, nil); got != nil {
		t.Errorf("got %v, want nil", got)
	}
}

func TestProjectSendingNullAListOrAnEmptyStringOutsideAStringFieldBreaksItsKind(t *testing.T) {
	got := mailLike.Check(
		map[string]any{"from": []any{"a@x.com"}, "retries": nil, "sandbox": ""},
		map[string]any{"api_key": "re_123"},
	)

	want := FieldErrors{{Field: "settings.from", Rule: "kind"}, {Field: "settings.retries", Rule: "kind"}, {Field: "settings.sandbox", Rule: "kind"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestProjectSendingANulInADeclaredStringOfSettingsOrCredentialsBreaksItsNulRule(t *testing.T) {
	got := mailLike.Check(
		map[string]any{"from": "a\x00@x.com", "retries": "\x00", "zeta\x00": "x"},
		map[string]any{"api_key": "\x00"},
	)

	want := FieldErrors{
		{Field: "settings.from", Rule: "nul"},
		{Field: "settings.retries", Rule: "kind"},
		{Field: "settings.zeta\x00", Rule: "unknown"},
		{Field: "credentials.api_key", Rule: "nul"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
