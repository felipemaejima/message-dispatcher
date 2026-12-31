package ports

import (
	"context"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// Flows stores the Flows of each Project. A write names its Template and
// Groups by key and holds them so neither can be deleted under it: it returns
// domain.InvalidConfiguration, writing nothing, when the Template is not live
// (field template) or a Group does not exist (field groups[i], i its place in
// the list the caller gave), all rule unknown.
type Flows interface {
	// CreateFlow stores f, its Groups in byte order, with audit, whose After
	// it fills with the Flow as stored, together or neither, and returns the
	// Flow as stored, or ErrAlreadyExists when its Project already has the key.
	CreateFlow(ctx context.Context, f domain.Flow, audit domain.AuditEntry) (domain.Flow, error)
	// Flow returns the Flow key of project, or ErrNotFound.
	Flow(ctx context.Context, project, key string) (domain.Flow, error)
	// ListFlows returns up to limit Flows of project whose key sorts after
	// after, by key in byte order.
	ListFlows(ctx context.Context, project, after string, limit int) ([]domain.Flow, error)
	// UpdateFlow applies patch to the Flow key of project under its row lock,
	// by domain.Flow.Patched at audit.OccurredAt, and stores the result with
	// audit, whose Before and After it fills with the locked Flow and the
	// result, together or neither. An unchanged Flow writes nothing. It
	// returns the Flow as stored, or ErrNotFound.
	UpdateFlow(ctx context.Context, project, key string, patch domain.FlowPatch, audit domain.AuditEntry) (domain.Flow, error)
	// DeleteFlow removes the Flow key of project, with audit, whose Before it
	// fills with the Flow deleted, together or neither, and returns
	// ErrNotFound when there is none.
	DeleteFlow(ctx context.Context, project, key string, audit domain.AuditEntry) error
	// EventFlows returns, in one query, the Flows of project whose event is
	// name, each with the current version of its Template and the keys of its
	// Groups in byte order, by key.
	EventFlows(ctx context.Context, project, name string) ([]domain.TriggeredFlow, error)
	// FlowExists says whether project has the Flow of internal id id: a Flow
	// deleted, or created again with its key, does not.
	FlowExists(ctx context.Context, project string, id int64) (bool, error)
}
