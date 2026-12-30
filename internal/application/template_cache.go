package application

import (
	"sync"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
)

// TemplateCache keeps, per replica, a Channel's content of a Template version
// compiled against a Provider, for the worker. A version is immutable, so an
// entry never expires. Safe for concurrent use.
// ponytail: cache sem teto; versões acumulam enquanto o processo vive. LRU se a memória do work crescer com o número de versões enviadas.
type TemplateCache struct {
	mu      sync.Mutex
	entries map[templateKey]compiledTemplate
}

type templateKey struct {
	project, key      string
	version           int
	channel, provider string
}

// compiledTemplate is a compilation: errs, a failed check, cached as well.
type compiledTemplate struct {
	content domain.CompiledContent
	errs    domain.FieldErrors
}

func NewTemplateCache() *TemplateCache {
	return &TemplateCache{entries: map[templateKey]compiledTemplate{}}
}

// Content is t's content for channel compiled by domain.CompileContent against
// fields, the content fields of provider, the Channel's current Provider. Only
// the first call per (project, key, version, channel, provider) compiles, and
// a failed check is cached as well. The errors carry source: never log them.
func (c *TemplateCache) Content(t domain.Template, channel, provider string, fields []domain.Field) (domain.CompiledContent, domain.FieldErrors) {
	k := templateKey{t.Project, t.Key, t.Version, channel, provider}
	// ponytail: compila sob a trava; misses de chaves diferentes esperam um ao outro. Trava por chave se o benchmark acusar.
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[k]
	if !ok {
		e.content, e.errs = domain.CompileContent(t.Content[channel], fields)
		c.entries[k] = e
	}
	return e.content, e.errs
}
