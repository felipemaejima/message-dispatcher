package http

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type thing struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

// things are t000..t599, ordered by name; every hundredth one is red.
var things = func() []thing {
	var out []thing
	for i := range 600 {
		color := "blue"
		if i%100 == 0 {
			color = "red"
		}
		out = append(out, thing{fmt.Sprintf("t%03d", i), color})
	}
	return out
}()

// listingRouter registers, only in the test, a listing of things by name asc,
// filtered by ?color=, the way a real listing uses readPage and newPage.
func listingRouter() *gin.Engine {
	r := newTestRouter()
	h := handle(func(c *gin.Context) error {
		var after string
		limit, err := readPage(c, &after)
		if err != nil {
			return err
		}
		var rows []thing
		for _, t := range things {
			if t.Name > after && (c.Query("color") == "" || t.Color == c.Query("color")) && len(rows) <= limit {
				rows = append(rows, t)
			}
		}
		p, err := newPage(c, rows, limit, func(t thing) any { return t.Name })
		if err != nil {
			return err
		}
		c.JSON(http.StatusOK, p)
		return nil
	})
	r.GET("/v1/things", h)
	r.GET("/v1/shelves/:shelf/things", h)
	return r
}

func list(t *testing.T, r http.Handler, path, query string) (*httptest.ResponseRecorder, page[thing]) {
	t.Helper()
	w := do(r, httptest.NewRequest(http.MethodGet, path+"?"+query, nil))
	var p page[thing]
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatalf("body %q is not a page: %v", w.Body.String(), err)
		}
	}
	return w, p
}

func TestIntegratedSystemWalksAListingByCursorUntilNull(t *testing.T) {
	r := listingRouter()
	var names []string
	query := url.Values{"color": {"red"}, "limit": {"2"}}
	for range 10 {
		w, p := list(t, r, "/v1/things", query.Encode())
		if w.Code != http.StatusOK {
			t.Fatalf("status %d, body %s", w.Code, w.Body.String())
		}
		for _, th := range p.Data {
			names = append(names, th.Name)
		}
		if p.NextCursor == nil {
			break
		}
		query.Set("cursor", *p.NextCursor)
	}

	if want := []string{"t000", "t100", "t200", "t300", "t400", "t500"}; !slices.Equal(names, want) {
		t.Errorf("walked %v, want %v", names, want)
	}
}

// firstCursor is the next_cursor of the first page of path?query.
func firstCursor(t *testing.T, r http.Handler, path string, query url.Values) string {
	t.Helper()
	w, p := list(t, r, path, query.Encode())
	if w.Code != http.StatusOK || p.NextCursor == nil {
		t.Fatalf("status %d, body %s, want a page with next_cursor", w.Code, w.Body.String())
	}
	return *p.NextCursor
}

func wantValidation(t *testing.T, w *httptest.ResponseRecorder, query string) {
	t.Helper()
	if w.Code != http.StatusBadRequest {
		t.Fatalf("?%s: status %d, want 400", query, w.Code)
	}
	if body := problemBody(t, w); body["type"] != problemsURL+"validation" {
		t.Errorf("?%s: body %v, want validation", query, body)
	}
}

func TestIntegratedSystemReusingACursorWithAnotherFilterGetsValidation(t *testing.T) {
	r := listingRouter()
	cur := firstCursor(t, r, "/v1/things", url.Values{"color": {"red"}, "limit": {"2"}})

	for _, query := range []url.Values{
		{"color": {"blue"}, "cursor": {cur}},
		{"cursor": {cur}},
		{"color": {"red"}, "size": {"big"}, "cursor": {cur}},
	} {
		w, _ := list(t, r, "/v1/things", query.Encode())
		wantValidation(t, w, query.Encode())
	}
}

func TestIntegratedSystemReusingACursorOnAnotherParentGetsValidation(t *testing.T) {
	r := listingRouter()
	cur := firstCursor(t, r, "/v1/shelves/a/things", url.Values{"limit": {"1"}})

	w, _ := list(t, r, "/v1/shelves/b/things", url.Values{"cursor": {cur}}.Encode())

	wantValidation(t, w, "cursor on another shelf")
}

func TestIntegratedSystemCannotReadThePathOrFiltersBackFromACursor(t *testing.T) {
	cur := firstCursor(t, listingRouter(), "/v1/shelves/shelf-42/things", url.Values{"color": {"blue"}, "limit": {"1"}})

	b, err := base64.RawURLEncoding.DecodeString(cur)
	if err != nil {
		t.Fatalf("cursor %q: %v", cur, err)
	}
	if s := string(b); strings.Contains(s, "shelf-42") || strings.Contains(s, "blue") {
		t.Errorf("cursor carries the path or a filter in clear: %s", s)
	}
}

func TestIntegratedSystemChangesTheLimitMidWalk(t *testing.T) {
	r := listingRouter()
	cur := firstCursor(t, r, "/v1/things", url.Values{"color": {"red"}, "limit": {"2"}})

	w, p := list(t, r, "/v1/things", url.Values{"color": {"red"}, "limit": {"3"}, "cursor": {cur}}.Encode())

	if w.Code != http.StatusOK || len(p.Data) != 3 || p.Data[0].Name != "t200" {
		t.Errorf("status %d, body %s, want t200..t400", w.Code, w.Body.String())
	}
}

// tamper rewrites the key of a cursor, the way a client forging one would.
func tamper(t *testing.T, cur string, edit func(map[string]any)) string {
	t.Helper()
	b, _ := base64.RawURLEncoding.DecodeString(cur)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("cursor %q: %v", cur, err)
	}
	edit(m)
	b, _ = json.Marshal(m)
	return base64.RawURLEncoding.EncodeToString(b)
}

func TestIntegratedSystemSendingACursorThatDoesNotDecodeGetsValidation(t *testing.T) {
	r := listingRouter()
	cur := firstCursor(t, r, "/v1/things", url.Values{"limit": {"1"}})
	for _, bad := range []string{
		"not base64!",
		base64.RawURLEncoding.EncodeToString([]byte("not json")),
		tamper(t, cur, func(m map[string]any) { m["k"] = 5 }),
		tamper(t, cur, func(m map[string]any) { m["k"] = nil }),
		tamper(t, cur, func(m map[string]any) { delete(m, "k") }),
	} {
		query := url.Values{"cursor": {bad}}.Encode()
		w, _ := list(t, r, "/v1/things", query)
		wantValidation(t, w, query)
	}
}

func TestIntegratedSystemGetsFiftyItemsByDefaultAndExactlyTheLimitItAsksFor(t *testing.T) {
	r := listingRouter()
	for query, want := range map[string]int{"": 50, "limit=": 50, "limit=1": 1, "limit=500": 500} {
		w, p := list(t, r, "/v1/things", query)
		if w.Code != http.StatusOK || len(p.Data) != want || p.NextCursor == nil {
			t.Errorf("?%s: status %d, %d items, next_cursor %v, want %d items and a next page", query, w.Code, len(p.Data), p.NextCursor, want)
		}
	}
}

func TestIntegratedSystemAskingForALimitOutsideOneTo500GetsValidation(t *testing.T) {
	r := listingRouter()
	for _, query := range []string{"limit=0", "limit=-1", "limit=501", "limit=abc", "limit=2.5", "limit=99999999999999999999"} {
		w, _ := list(t, r, "/v1/things", query)
		wantValidation(t, w, query)
	}
}

func TestIntegratedSystemGetsAnEmptyLastPageWithoutTotal(t *testing.T) {
	w, _ := list(t, listingRouter(), "/v1/things", "color=green")

	if w.Code != http.StatusOK || w.Body.String() != `{"data":[],"next_cursor":null}` {
		t.Errorf("status %d, body %s, want an empty page with next_cursor null", w.Code, w.Body.String())
	}
}
