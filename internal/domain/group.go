package domain

import "time"

// MaxMembersPerCall is the most external_ids one call adds or removes.
const MaxMembersPerCall = 1000

// Group is a named set of a Project's Recipients, its members, listed one by
// one. Its JSON is the read form, which the API answers and the audit_log
// stores; its key never changes.
type Group struct {
	Project   string    `json:"-"`
	Key       string    `json:"key"` // a slug, by ValidProjectSlug
	CreatedAt time.Time `json:"created_at"`
}

// Members is the external_ids of a Group's members a call changed, as the
// audit_log stores them, in byte order.
type Members struct {
	ExternalIDs []string `json:"external_ids"`
}
