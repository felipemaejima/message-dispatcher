package http

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"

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
	Filters string          `json:"f"`
	Key     json.RawMessage `json:"k"`
}

// filters are what a cursor is bound to: the path (the parent resource) and every
// query parameter but limit and cursor, so the limit may change mid-walk.
func filters(c *gin.Context) string {
	q := c.Request.URL.Query()
	q.Del("limit")
	q.Del("cursor")
	return c.Request.URL.Path + "?" + q.Encode()
}

// readPage reads ?limit= and ?cursor=. after receives the cursor's keyset
// position and stays untouched on the first page.
func readPage(c *gin.Context, after any) (limit int, err error) {
	limit = 50
	if s := c.Query("limit"); s != "" {
		limit, err = strconv.Atoi(s)
		if err != nil || limit < 1 || limit > 500 {
			return 0, newProblem(http.StatusBadRequest, "validation", "limit must be an integer from 1 to 500")
		}
	}
	if s := c.Query("cursor"); s != "" {
		var cur cursor
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err == nil {
			err = json.Unmarshal(b, &cur)
		}
		if err == nil {
			err = json.Unmarshal(cur.Key, after)
		}
		if err != nil {
			return 0, newProblem(http.StatusBadRequest, "validation", "cursor does not decode")
		}
		if cur.Filters != filters(c) {
			return 0, newProblem(http.StatusBadRequest, "validation", "cursor was issued for other filters")
		}
	}
	return limit, nil
}

// newPage builds the page from up to limit+1 rows after the position: the extra
// row only says there is a next page, whose cursor is the key of the last kept row.
func newPage[T, K any](c *gin.Context, rows []T, limit int, key func(T) K) (page[T], error) {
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
