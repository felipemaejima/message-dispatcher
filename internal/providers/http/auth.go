package http

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/gin-gonic/gin"
)

const principalKey = "principal"

// authenticate answers 401 unless Authorization: Bearer carries an active key,
// and puts that key in the context as the principal. Every 401 has the same
// body, so it never tells whether the key existed. Neither the key nor the
// header reaches a log.
// ponytail: one lookup per request; a short-TTL cache if the benchmark blames authentication.
func authenticate(keys ports.Keys) gin.HandlerFunc {
	return handle(func(c *gin.Context) error {
		scheme, key, _ := strings.Cut(c.GetHeader("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") || key == "" {
			return unauthorized(c)
		}
		k, err := keys.KeyByHash(c.Request.Context(), domain.HashKey(key))
		if errors.Is(err, ports.ErrNotFound) || err == nil && k.RevokedAt != nil {
			return unauthorized(c)
		}
		if err != nil {
			return err
		}
		c.Set(principalKey, k)
		return nil
	})
}

func unauthorized(c *gin.Context) error {
	c.Header("WWW-Authenticate", "Bearer")
	return newProblem(http.StatusUnauthorized, slugUnauthorized, "")
}

// principal is the key authenticate let in; ok is false on a route without auth.
func principal(c *gin.Context) (k domain.Key, ok bool) {
	v, ok := c.Get(principalKey)
	if ok {
		k = v.(domain.Key)
	}
	return k, ok
}

// onlyInstanceKey, after authenticate, answers 403 to a Project key, and to a
// request that authenticate did not see.
func onlyInstanceKey(c *gin.Context) {
	if k, ok := principal(c); !ok || !k.IsInstanceKey() {
		abort(c, newProblem(http.StatusForbidden, slugForbidden, "this route takes the Instance key"))
	}
}

// projectKeyCovering, after authenticate, answers 403 to an Instance key and to a
// Project key whose scope covers none of scopes.
func projectKeyCovering(scopes ...domain.Scope) gin.HandlerFunc {
	names := make([]string, len(scopes))
	for i, s := range scopes {
		names[i] = string(s)
	}
	detail := "this route takes a Project key with scope " + strings.Join(names, " or ")
	return func(c *gin.Context) {
		k, ok := principal(c)
		if !ok || k.IsInstanceKey() || !slices.ContainsFunc(scopes, k.Scope.Covers) {
			abort(c, newProblem(http.StatusForbidden, slugForbidden, detail))
		}
	}
}
