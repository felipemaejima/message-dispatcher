package ports

import "errors"

// ErrNotFound: the resource the call names does not exist.
var ErrNotFound = errors.New("not found")

// ErrAlreadyExists: the natural key of what the call creates is taken.
var ErrAlreadyExists = errors.New("already exists")
