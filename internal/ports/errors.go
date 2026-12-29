package ports

import "errors"

// ErrNotFound: the resource the call names does not exist.
var ErrNotFound = errors.New("not found")

// ErrChanged: what the call writes over is no longer the one it read: another
// write changed or removed it since, and nothing was written.
var ErrChanged = errors.New("changed since read")

// ErrAlreadyExists: the natural key of what the call creates is taken.
var ErrAlreadyExists = errors.New("already exists")
