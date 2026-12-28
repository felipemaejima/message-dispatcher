package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"time"
)

// Key is an Instance key or Project key as listed: never the key itself nor its hash.
type Key struct {
	ID        string
	Project   string // the Project's slug; empty on an Instance key
	Scope     Scope  // empty on an Instance key
	Prefix    string
	CreatedAt time.Time
	RevokedAt *time.Time // nil while active
}

// Scope is what a Project key may do.
type Scope string

const (
	ScopePublish Scope = "publish"
	ScopeManage  Scope = "manage"
	ScopeAdmin   Scope = "admin" // publish and manage
)

// Covers says whether a key of scope s may use a route that requires the scope required.
func (s Scope) Covers(required Scope) bool {
	return s == required || s == ScopeAdmin
}

// NewInstanceKey returns a fresh Instance key: mdi_ and 32 random bytes in unpadded base64url.
func NewInstanceKey() string { return newKey("mdi_") }

func newKey(kind string) string {
	b := make([]byte, 32)
	rand.Read(b) // never fails: it crashes the program instead
	return kind + base64.RawURLEncoding.EncodeToString(b)
}

// HashKey is what the database stores, and looks a presented key up by.
func HashKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

// KeyPrefix is the visible start of a generated key (mdi_ or mdk_ and 8 characters)
// that lets the operator recognise it in a listing.
func KeyPrefix(key string) string { return key[:12] }
