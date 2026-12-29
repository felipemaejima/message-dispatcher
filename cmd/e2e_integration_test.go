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
)

// call sends body to the API of the make up with key and decodes the answer
// into out, failing unless the status is want.
func call(t *testing.T, method, path, key, body string, want int, out any) {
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
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status %d, body %s, quer %d", method, path, resp.StatusCode, answer, want)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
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

	var published struct {
		ID         string    `json:"id"`
		OccurredAt time.Time `json:"occurred_at"`
	}
	call(t, http.MethodPost, "/v1/direct-messages", key.Key, `{"content": {"email": {"subject": "Oi", "html": "<p>e2e</p>"}},
		"to": [{"external_id": "u1", "addresses": {"email": "a@b.com"}}, {"addresses": {"sms": "+5511999999999"}}]}`, http.StatusAccepted, &published)

	deadline := time.Now().Add(15 * time.Second)
	for {
		var statuses []string
		rows, err := pool.Query(ctx, `SELECT status || ' ' || coalesce(reason, '') FROM deliveries
			WHERE project = $1 AND publication_id = $2 AND occurred_at = $3 ORDER BY 1`, project, published.ID, published.OccurredAt)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			rows.Scan(&s)
			statuses = append(statuses, s)
		}
		if want := []string{"sent ", "skipped missing_address"}; slices.Equal(statuses, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("deliveries %q, quer sent e skipped missing_address", statuses)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
