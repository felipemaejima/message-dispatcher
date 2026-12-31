package ports

import (
	"context"
	"fmt"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Groups stores the Groups of each Project and their members.
type Groups interface {
	// CreateGroup stores group and its audit entry together or neither, and
	// returns ErrAlreadyExists when its Project already has the key.
	CreateGroup(ctx context.Context, group domain.Group, audit domain.AuditEntry) error
	// Group returns the Group key of project, or ErrNotFound.
	Group(ctx context.Context, project, key string) (domain.Group, error)
	// ListGroups returns up to limit Groups of project whose key sorts after
	// after, by key in byte order.
	ListGroups(ctx context.Context, project, after string, limit int) ([]domain.Group, error)
	// DeleteGroup removes the Group key of project and its members, with audit,
	// whose Before it fills with the Group deleted, together or neither, and
	// returns ErrNotFound when there is none, or domain.InUse with the Flows
	// that cite it, writing nothing.
	DeleteGroup(ctx context.Context, project, key string, audit domain.AuditEntry) error
	// AddMembers makes the Recipients externalIDs, none repeated, members of the
	// Group key of project, all or none: it returns ErrNotFound without the
	// Group and UnknownRecipients when some external_id has no Recipient in
	// project, writing nothing. It stores audit, its After filled with the
	// domain.Members that joined, together with them, and only when some did.
	AddMembers(ctx context.Context, project, key string, externalIDs []string, audit domain.AuditEntry) error
	// RemoveMembers takes the Recipients externalIDs, none repeated, out of the
	// Group key of project, with the errors of AddMembers. It stores audit, its
	// Before filled with the domain.Members that left, together with their
	// removal, and only when some did.
	RemoveMembers(ctx context.Context, project, key string, externalIDs []string, audit domain.AuditEntry) error
	// ListMembers returns up to limit external_ids of the members of the Group
	// key of project that sort after after, in byte order.
	ListMembers(ctx context.Context, project, key, after string, limit int) ([]string, error)
	// Audience hands page, in turn, the distinct members of the Groups groups
	// of project but exclude, by external_id in byte order, up to size at a
	// time, all read from one snapshot: who joins a Group while the pages go is
	// not handed, and who leaves still is. An error of page stops it and comes
	// back as is.
	Audience(ctx context.Context, project string, groups, exclude []string, size int, page func(externalIDs []string) error) error
}

// UnknownRecipients: some external_ids of a members call have no Recipient in
// the Project, its Missing, in byte order; nothing was written.
type UnknownRecipients struct{ Missing []string }

func (e UnknownRecipients) Error() string {
	return fmt.Sprintf("%d external_ids without a Recipient", len(e.Missing))
}
