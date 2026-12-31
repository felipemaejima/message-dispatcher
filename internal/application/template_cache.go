package application

import (
	"sync"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
)

// TemplateCache keeps, per replica, a Channel's content of a Template version
// compiled against a Provider, for the worker. A version is immutable, so an
// entry never expires. Safe for concurrent use.
// ponytail: cache sem teto; versões acumulam enquanto o processo vive. LRU se a memória do work crescer com o número de versões enviadas.
type TemplateCache struct {
	notifiers map[string]ports.Notifier // the Provider registry, by Provider name
	mu        sync.Mutex                // guards entries only: each entry compiles on its own
	entries   map[templateKey]func() (domain.CompiledContent, domain.FieldErrors)
}

type templateKey struct {
	project, key      string
	version           int
	channel, provider string
}

func NewTemplateCache(notifiers map[string]ports.Notifier) *TemplateCache {
	return &TemplateCache{notifiers: notifiers, entries: map[templateKey]func() (domain.CompiledContent, domain.FieldErrors){}}
}

// Content is t's content for channel compiled as compile does against
// provider, the Channel's current Provider. Only the first call per (project,
// key, version, channel, provider) compiles, and a failed check is cached as
// well; a compilation of one key never waits for another's. The errors carry
// source: never log them.
func (c *TemplateCache) Content(t domain.Template, channel, provider string) (domain.CompiledContent, domain.FieldErrors) {
	k := templateKey{t.Project, t.Key, t.Version, channel, provider}
	c.mu.Lock()
	e, ok := c.entries[k]
	if !ok {
		content := t.Content[channel]
		e = sync.OnceValues(func() (domain.CompiledContent, domain.FieldErrors) { return compile(c.notifiers, provider, content) })
		c.entries[k] = e
	}
	c.mu.Unlock()
	return e()
}

// compile is content compiled by domain.CompileContent against the content
// fields the Provider named provider declares; a provider notifiers lacks is
// unknown, its Field "" for the Channel itself.
func compile(notifiers map[string]ports.Notifier, provider string, content map[string]string) (domain.CompiledContent, domain.FieldErrors) {
	n := notifiers[provider]
	if n == nil {
		return domain.CompiledContent{}, domain.FieldErrors{{Rule: "unknown"}}
	}
	return domain.CompileContent(content, n.Fields().Content)
}
