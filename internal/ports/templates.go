package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Templates stores the Templates of each Project and their versions, which are
// never deleted. A Template is live until its soft delete; a key then names a
// new Template, whose versions carry on the numbering. Each write stores its
// audit entry with Before and After set by the store to the domain.TemplateRef
// of the versions involved, for only its transaction knows their numbers.
type Templates interface {
	// CreateTemplate stores t as a new live Template of t.Project, its version
	// the one after the highest t.Key has had in the Project (1 for a new key),
	// with audit (After the version), together or neither, and returns t with
	// its Version. ErrAlreadyExists: a live Template has the key.
	CreateTemplate(ctx context.Context, t domain.Template, audit domain.AuditEntry) (domain.Template, error)
	// Template returns the current version of the live Template key of
	// project, or ErrNotFound.
	Template(ctx context.Context, project, key string) (domain.Template, error)
	// ListTemplates returns up to limit live Templates of project whose key
	// sorts after after, in byte order, each as its current version's Key,
	// Version and CreatedAt.
	ListTemplates(ctx context.Context, project, after string, limit int) ([]domain.Template, error)
	// UpdateTemplate stores t as the version after the current one of the live
	// Template t.Key, with audit (Before the current version, After the new
	// one), together or neither, and returns it. When t has the current
	// version's content and required (domain.Template.SameContent), it writes
	// nothing and returns the current version. ErrNotFound: no live Template.
	// Concurrent updates get consecutive versions.
	UpdateTemplate(ctx context.Context, t domain.Template, audit domain.AuditEntry) (domain.Template, error)
	// DeleteTemplate marks the live Template key of project deleted, with audit
	// (Before its current version), together or neither. ErrNotFound: none.
	// domain.InUse with the Flows that cite it: nothing written.
	DeleteTemplate(ctx context.Context, project, key string, audit domain.AuditEntry) error
	// ListTemplateVersions returns up to limit versions of the live Template
	// key of project after the version after, by version, each as its Key,
	// Version and CreatedAt. ErrNotFound: no live Template.
	ListTemplateVersions(ctx context.Context, project, key string, after, limit int) ([]domain.Template, error)
	// TemplateVersion returns the version of key in project, of whichever
	// Template, live or deleted, had it, or ErrNotFound.
	TemplateVersion(ctx context.Context, project, key string, version int) (domain.Template, error)
	// CurrentVersionsDeclaring returns the current version of each live
	// Template of project whose content declares channel, by key in byte order.
	CurrentVersionsDeclaring(ctx context.Context, project, channel string) ([]domain.Template, error)
}
