package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"
)

// Key is an Instance key or Project key as listed: never the key itself nor its
// hash. Its JSON is the public form of a Project key, in listings and audit rows.
type Key struct {
	ID        string     `json:"id"`
	Project   string     `json:"-"`     // the Project's slug; empty on an Instance key
	Scope     Scope      `json:"scope"` // empty on an Instance key
	Prefix    string     `json:"prefix"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"` // nil while active
}

// IsInstanceKey says whether k is an Instance key, which has no Project.
func (k Key) IsInstanceKey() bool { return k.Project == "" }

// Scope is what a Project key may do.
type Scope string

const (
	ScopePublish Scope = "publish"
	ScopeManage  Scope = "manage"
	ScopeAdmin   Scope = "admin" // publish and manage
)

// ValidScope says whether s is a scope a Project key may have.
func ValidScope(s Scope) bool {
	return s == ScopePublish || s == ScopeManage || s == ScopeAdmin
}

// Covers says whether a key of scope s may use a route that requires the scope required.
func (s Scope) Covers(required Scope) bool {
	return s == required || s == ScopeAdmin
}

// NewInstanceKey returns a fresh Instance key: mdi_ and 32 random bytes in unpadded base64url.
func NewInstanceKey() string { return newKey("mdi_") }

// NewProjectKey returns a fresh Project key: mdk_ and 32 random bytes in unpadded base64url.
func NewProjectKey() string { return newKey("mdk_") }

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

// NewUUID returns a random (version 4) UUID.
func NewUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
