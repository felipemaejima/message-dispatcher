package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

// call sends body to the API of the make up with key, decodes the answer into
// out and returns its headers, failing unless the status is want.
func call(t *testing.T, method, path, key, body string, want int, out any) http.Header {
	t.Helper()
	status, header, answer := send(t, method, path, key, body)
	if status != want {
		t.Fatalf("%s %s: status %d, body %s, quer %d", method, path, status, answer, want)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return header
}

// send sends body to the API of the make up with key.
func send(t *testing.T, method, path, key, body string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, os.Getenv("API_URL")+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, answer
}

// TestSystemPublishingThroughTheAPIGetsItsDirectMessageSentByTheWorkerAndRecorded
// runs against the api and worker of the make up, with the fake Provider on.
func TestSystemPublishingThroughTheAPIGetsItsDirectMessageSentByTheWorkerAndRecorded(t *testing.T) {
	if testing.Short() {
		t.Skip("integracao: exige o make up")
	}
	if os.Getenv("API_URL") == "" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("integracao: sem API_URL e DATABASE_URL no ambiente")
	}
	// make up waits for both healthy; their telemetry port answers on the Compose network.
	for _, health := range []string{"http://api:9090/health", "http://worker:9090/health"} {
		resp, err := http.Get(health)
		if err != nil {
			t.Fatalf("GET %s: %v", health, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d, quer 200", health, resp.StatusCode)
		}
	}
	ctx := context.Background()
	pool, err := postgres.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	instanceKey, err := application.NewInstanceKeys(postgres.NewKeys(pool)).Create(ctx) // what instance-key create runs
	if err != nil {
		t.Fatal(err)
	}
	project := fmt.Sprintf("e2e-%d", time.Now().UnixNano()) // Projects are never deleted
	call(t, http.MethodPost, "/v1/projects", instanceKey, `{"slug": "`+project+`"}`, http.StatusCreated, nil)
	var key struct {
		Key string `json:"key"`
	}
	call(t, http.MethodPost, "/v1/projects/"+project+"/keys", instanceKey, `{"scope": "admin"}`, http.StatusCreated, &key)
	call(t, http.MethodPost, "/v1/channels", key.Key, `{"name": "email", "provider": "fake", "address_label": "email"}`, http.StatusCreated, nil)

	location := call(t, http.MethodPost, "/v1/direct-messages", key.Key, `{"content": {"email": {"subject": "Oi", "html": "<p>e2e</p>"}},
		"to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}}, {"addresses": {"sms": "+5511999999999"}}]}`, http.StatusAccepted, nil).Get("Location")

	// The history is eventual: 404 until the worker consumes the Publication.
	want := `[{"status":"sent","reason":null,"count":1},{"status":"skipped","reason":"missing_address","count":1}]`
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		status, _, answer := send(t, http.MethodGet, location, key.Key, "")
		var publication struct {
			DeliveryCounts json.RawMessage `json:"delivery_counts"`
		}
		json.Unmarshal(answer, &publication)
		if status == http.StatusOK && string(publication.DeliveryCounts) == want {
			break
		}
		if (status != http.StatusOK && status != http.StatusNotFound) || time.Now().After(deadline) {
			t.Fatalf("GET %s: status %d, body %s, quer 200 com delivery_counts %s", location, status, answer, want)
		}
	}
	path, query, _ := strings.Cut(location, "?")
	type delivery struct{ ID, Status string }
	var page struct{ Data []delivery }
	call(t, http.MethodGet, path+"/deliveries?"+query, key.Key, "", http.StatusOK, &page)
	i := slices.IndexFunc(page.Data, func(d delivery) bool { return d.Status == "sent" })
	if len(page.Data) != 2 || i < 0 {
		t.Fatalf("deliveries %+v, quer duas, uma sent", page.Data)
	}
	var sent struct {
		Attempts []struct {
			Result   string `json:"result"`
			Provider string `json:"provider"`
		} `json:"attempts"`
	}
	call(t, http.MethodGet, "/v1/deliveries/"+page.Data[i].ID+"?"+query, key.Key, "", http.StatusOK, &sent)
	if len(sent.Attempts) != 1 || sent.Attempts[0].Result != "succeeded" || sent.Attempts[0].Provider != "fake" {
		t.Errorf("attempts %+v, quer uma succeeded pelo fake", sent.Attempts)
	}

	// The worker counts right after the commit the history read above already sees.
	labels := `channel="email",project="` + project + `",`
	wantMetrics := []string{
		`dispatcher_deliveries_total{` + labels + `reason="",status="sent"} 1`,
		`dispatcher_deliveries_total{` + labels + `reason="missing_address",status="skipped"} 1`,
		`dispatcher_attempts_total{` + labels + `provider="fake",result="succeeded"} 1`,
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		resp, err := http.Get("http://worker:9090/metrics")
		if err != nil {
			t.Fatalf("GET /metrics do worker: %v", err)
		}
		metrics, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		missing := slices.DeleteFunc(slices.Clone(wantMetrics), func(m string) bool { return strings.Contains(string(metrics), "\n"+m+"\n") })
		if len(missing) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/metrics do worker sem %q", missing)
		}
	}
}

// TestIntegratedSystemVersioningATemplateThroughTheAPIGetsTheNumberingThatNeverRestarts
// runs the first two scenarios of docs/specs/templates.md against the api of the
// make up, with a manage key and a Channel on the fake Provider.
func TestIntegratedSystemVersioningATemplateThroughTheAPIGetsTheNumberingThatNeverRestarts(t *testing.T) {
	ctx := context.Background()
	pool, project, key := templateProject(t)
	type version struct {
		Version int `json:"version"`
	}
	var page struct{ Data []version }
	versions := func() []int {
		call(t, http.MethodGet, "/v1/templates/welcome/versions", key, "", http.StatusOK, &page)
		var out []int
		for _, v := range page.Data {
			out = append(out, v.Version)
		}
		return out
	}
	audited := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE project = $1 AND resource_type = 'template'`, project).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	var v version
	if loc := call(t, http.MethodPost, "/v1/templates", key, `{"key": "welcome", "content": {"email": {"subject": "Oi", "html": "<p>1</p>"}}}`,
		http.StatusCreated, &v).Get("Location"); loc != "/v1/templates/welcome" || v.Version != 1 {
		t.Fatalf("POST: Location %q, versão %d, quer /v1/templates/welcome e 1", loc, v.Version)
	}
	edit := `{"content": {"email": {"subject": "Oi", "html": "<p>2</p>"}}}`
	if call(t, http.MethodPut, "/v1/templates/welcome", key, edit, http.StatusOK, &v); v.Version != 2 {
		t.Errorf("PUT: versão %d, quer 2", v.Version)
	}
	if got := versions(); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("versões %v, quer 1 e 2", got)
	}
	if call(t, http.MethodPut, "/v1/templates/welcome", key, edit, http.StatusOK, &v); v.Version != 2 || audited() != 2 {
		t.Errorf("PUT repetido: versão %d, %d linhas de auditoria, quer 2 e 2", v.Version, audited())
	}

	call(t, http.MethodDelete, "/v1/templates/welcome", key, "", http.StatusNoContent, nil)
	call(t, http.MethodGet, "/v1/templates/welcome", key, "", http.StatusNotFound, nil)
	if call(t, http.MethodGet, "/v1/templates/welcome/versions/2", key, "", http.StatusOK, &v); v.Version != 2 {
		t.Errorf("versão 2 depois do soft delete: %d", v.Version)
	}
	if call(t, http.MethodPost, "/v1/templates", key, `{"key": "welcome", "content": {"email": {"subject": "Oi", "html": "<p>3</p>"}}}`,
		http.StatusCreated, &v); v.Version != 3 {
		t.Errorf("POST depois do soft delete: versão %d, quer 3", v.Version)
	}
	if got := versions(); !slices.Equal(got, []int{3}) {
		t.Errorf("versões %v, quer só a 3", got)
	}
}

// templateProject skips unless the make up is reachable, and returns a pool on
// its database, a new Project and a manage key of it, with a Channel email on
// the fake Provider. The pool closes at the end of the test.
func templateProject(t *testing.T) (*pgxpool.Pool, string, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("integracao: exige o make up")
	}
	if os.Getenv("API_URL") == "" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("integracao: sem API_URL e DATABASE_URL no ambiente")
	}
	ctx := context.Background()
	pool, err := postgres.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	instanceKey, err := application.NewInstanceKeys(postgres.NewKeys(pool)).Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	project := fmt.Sprintf("e2e-tpl-%d", time.Now().UnixNano())
	call(t, http.MethodPost, "/v1/projects", instanceKey, `{"slug": "`+project+`"}`, http.StatusCreated, nil)
	var key struct {
		Key string `json:"key"`
	}
	call(t, http.MethodPost, "/v1/projects/"+project+"/keys", instanceKey, `{"scope": "manage"}`, http.StatusCreated, &key)
	call(t, http.MethodPost, "/v1/channels", key.Key, `{"name": "email", "provider": "fake", "address_label": "email"}`, http.StatusCreated, nil)
	return pool, project, key.Key
}

// TestIntegratedSystemDeletingAChannelATemplateDeclaresThroughTheAPIGets409UntilTheTemplateIsDeleted
// runs the Channel em uso scenario of docs/specs/templates.md against the api of
// the make up, with a manage key and a Channel on the fake Provider.
func TestIntegratedSystemDeletingAChannelATemplateDeclaresThroughTheAPIGets409UntilTheTemplateIsDeleted(t *testing.T) {
	_, _, key := templateProject(t)
	call(t, http.MethodPost, "/v1/templates", key, `{"key": "welcome", "content": {"email": {"subject": "Oi", "html": "<p>1</p>"}}}`, http.StatusCreated, nil)

	var problem struct {
		Type      string   `json:"type"`
		Templates []string `json:"templates"`
	}
	if call(t, http.MethodDelete, "/v1/channels/email", key, "", http.StatusConflict, &problem); !strings.HasSuffix(problem.Type, "#in-use") ||
		!slices.Equal(problem.Templates, []string{"welcome"}) {
		t.Errorf("409 %+v, quer in-use com welcome em templates", problem)
	}
	call(t, http.MethodDelete, "/v1/templates/welcome", key, "", http.StatusNoContent, nil)
	call(t, http.MethodDelete, "/v1/channels/email", key, "", http.StatusNoContent, nil)
}
