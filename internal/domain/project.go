package domain

import (
	"regexp"
	"time"
)

// Project is the isolated space of one integrated system; its slug never changes.
type Project struct {
	Slug      string    `json:"slug"`
	CreatedAt time.Time `json:"created_at"`
}

var slug = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// ValidSlug says whether s is a slug: what names a Project, a Channel, a Group or a Template.
func ValidSlug(s string) bool { return slug.MatchString(s) }
