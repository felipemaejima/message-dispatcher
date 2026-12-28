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

var projectSlug = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// ValidProjectSlug says whether slug may name a Project.
func ValidProjectSlug(slug string) bool { return projectSlug.MatchString(slug) }
