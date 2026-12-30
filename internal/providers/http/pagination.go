package http

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/gin-gonic/gin"
)

// page is the body of every listing: Page in docs/api/openapi.yaml.
type page[T any] struct {
	Data       []T     `json:"data"`
	NextCursor *string `json:"next_cursor"`
}

// cursor is the opaque ?cursor=: base64url JSON, not a contract. It is not signed:
// Key is only a keyset position, and Filters is only compared, because scope and
// filters always come from the request itself.
type cursor struct {
	Filters []byte          `json:"f"`
	Key     json.RawMessage `json:"k"`
}

// filters hash what a cursor is bound to: the path (the parent resource) and every
// query parameter but limit and cursor, so the limit may change mid-walk. Only the
// hash travels, because the path may carry an external_id.
func filters(c *gin.Context) []byte {
	q := c.Request.URL.Query()
	q.Del("limit")
	q.Del("cursor")
	h := sha256.Sum256([]byte(c.Request.URL.Path + "?" + q.Encode()))
	return h[:]
}

// readPage reads ?limit= and ?cursor=; empty counts as absent. after receives the
// cursor's keyset position and stays untouched on the first page.
func readPage(c *gin.Context, after any) (limit int, err error) {
	limit = 50
	if s := c.Query("limit"); s != "" {
		limit, err = strconv.Atoi(s)
		if err != nil || limit < 1 || limit > 500 {
			return 0, newProblem(http.StatusBadRequest, slugValidation, "limit must be an integer from 1 to 500")
		}
	}
	if s := c.Query("cursor"); s != "" {
		cur, ok := decodeCursor(s, after)
		if !ok {
			return 0, newProblem(http.StatusBadRequest, slugValidation, "cursor does not decode")
		}
		if !bytes.Equal(cur.Filters, filters(c)) {
			return 0, newProblem(http.StatusBadRequest, slugValidation, "cursor was issued for other filters")
		}
	}
	return limit, nil
}

// pageByKey answers the page of rows by a string key, whose cursor valid
// checks, for it is not signed: list reads up to limit rows after after, and
// key is a row's position.
func pageByKey[T any](c *gin.Context, valid func(string) bool, list func(after string, limit int) ([]T, error), key func(T) any) error {
	var after string
	limit, err := readPage(c, &after)
	if err != nil {
		return err
	}
	if after != "" && !valid(after) {
		return newProblem(http.StatusBadRequest, slugValidation, "cursor does not decode")
	}
	rows, err := list(after, limit+1)
	if err != nil {
		return err
	}
	p, err := newPage(c, rows, limit, key)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, p)
	return nil
}

// validExternalID says whether id keeps the rule of an external_id.
func validExternalID(id string) bool { return domain.ExternalIDRule(id) == "" }

// decodeCursor fills after from s; false when s is not a cursor with a key.
func decodeCursor(s string, after any) (cursor, bool) {
	var cur cursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &cur) != nil || bytes.Equal(cur.Key, []byte("null")) {
		return cur, false
	}
	return cur, json.Unmarshal(cur.Key, after) == nil
}

// newPage builds the page from up to limit+1 rows after the position: the extra
// row only says there is a next page, whose cursor is the key of the last kept row.
func newPage[T any](c *gin.Context, rows []T, limit int, key func(T) any) (page[T], error) {
	p := page[T]{Data: rows}
	if rows == nil {
		p.Data = []T{} // [] on an empty page, never null
	}
	if len(rows) > limit {
		p.Data = p.Data[:limit]
		k, err := json.Marshal(key(rows[limit-1]))
		if err != nil {
			return p, err
		}
		b, err := json.Marshal(cursor{Filters: filters(c), Key: k})
		if err != nil {
			return p, err
		}
		s := base64.RawURLEncoding.EncodeToString(b)
		p.NextCursor = &s
	}
	return p, nil
}

// period reads ?from= (required) and ?to= (now when absent), in RFC 3339: the
// interval [from, to) of a listing over time.
func period(c *gin.Context) (from, to time.Time, err error) {
	if from, err = time.Parse(time.RFC3339, c.Query("from")); err != nil {
		return from, to, newProblem(http.StatusBadRequest, slugValidation, "from is required, in RFC 3339")
	}
	to = time.Now()
	if s := c.Query("to"); s != "" {
		if to, err = time.Parse(time.RFC3339, s); err != nil {
			return from, to, newProblem(http.StatusBadRequest, slugValidation, "to must be RFC 3339")
		}
	}
	return from, to, nil
}
