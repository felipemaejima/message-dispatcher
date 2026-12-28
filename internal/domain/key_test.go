package domain

import (
	"strings"
	"testing"
)

func TestRouteRequiringAScopeLetsInTheKeysWhoseScopeCoversIt(t *testing.T) {
	for _, c := range []struct {
		key, required Scope
		want          bool
	}{
		{ScopePublish, ScopePublish, true},
		{ScopeManage, ScopeManage, true},
		{ScopeAdmin, ScopePublish, true},
		{ScopeAdmin, ScopeManage, true},
		{ScopePublish, ScopeManage, false},
		{ScopeManage, ScopePublish, false},
		{"", ScopePublish, false},
	} {
		if got := c.key.Covers(c.required); got != c.want {
			t.Errorf("%q covers %q: %v, want %v", c.key, c.required, got, c.want)
		}
	}
}

func TestOperatorNamingAProjectMustUseASlug(t *testing.T) {
	for _, slug := range []string{"acme", "a", "acme-2", "0", strings.Repeat("a", 64)} {
		if !ValidProjectSlug(slug) {
			t.Errorf("%q refused, want accepted", slug)
		}
	}
	for _, slug := range []string{"", "Acme", "acme_2", "acme 2", "açme", strings.Repeat("a", 65), "acme\n"} {
		if ValidProjectSlug(slug) {
			t.Errorf("%q accepted, want refused", slug)
		}
	}
}
