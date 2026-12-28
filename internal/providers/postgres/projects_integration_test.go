package postgres

import (
	"context"
	"slices"
	"testing"
)

func TestOperatorListsTheProjectsInByteOrderFromAnySlug(t *testing.T) {
	pool := migratedPool(t)
	projects := NewProjects(pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO projects (slug) VALUES ('ab'), ('a0'), ('b'), ('a-b')`); err != nil {
		t.Fatalf("erro criando os Projects: %v", err)
	}

	slugs := func(after string, limit int) []string {
		t.Helper()
		listed, err := projects.ListProjects(ctx, after, limit)
		if err != nil {
			t.Fatalf("erro listando depois de %q: %v", after, err)
		}
		out := make([]string, len(listed))
		for i, p := range listed {
			out[i] = p.Slug
			if p.CreatedAt.IsZero() {
				t.Errorf("%s sem created_at", p.Slug)
			}
		}
		return out
	}

	if got, want := slugs("", 10), []string{"a-b", "a0", "ab", "b"}; !slices.Equal(got, want) {
		t.Errorf("listou %v, quer %v", got, want)
	}
	if got, want := slugs("a-b", 2), []string{"a0", "ab"}; !slices.Equal(got, want) {
		t.Errorf("depois de a-b, listou %v, quer %v", got, want)
	}
}
