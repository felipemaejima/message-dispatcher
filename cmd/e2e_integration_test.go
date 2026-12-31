package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/application"
	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/providers/postgres"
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

// e2eProject is a Project made for one test, with a key of the scope it asks.
type e2eProject struct{ Slug, Key string }

// newProjectWithEmailChannel skips outside the make up; else it makes a
// Project, its key of scope and a Channel email on the fake Provider.
func newProjectWithEmailChannel(t *testing.T, scope string) e2eProject {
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
	defer pool.Close()
	instanceKey, err := application.NewInstanceKeys(postgres.NewKeys(pool)).Create(ctx) // what instance-key create runs
	if err != nil {
		t.Fatal(err)
	}
	project := e2eProject{Slug: fmt.Sprintf("e2e-%d", time.Now().UnixNano())} // Projects are never deleted
	call(t, http.MethodPost, "/v1/projects", instanceKey, `{"slug": "`+project.Slug+`"}`, http.StatusCreated, nil)
	call(t, http.MethodPost, "/v1/projects/"+project.Slug+"/keys", instanceKey, `{"scope": "`+scope+`"}`, http.StatusCreated, &project)
	call(t, http.MethodPost, "/v1/channels", project.Key, `{"name": "email", "provider": "fake", "address_label": "email"}`, http.StatusCreated, nil)
	return project
}

// TestSystemPublishingThroughTheAPIGetsItsDirectMessageSentByTheWorkerAndRecorded
// runs against the api and worker of the make up, with the fake Provider on.
func TestSystemPublishingThroughTheAPIGetsItsDirectMessageSentByTheWorkerAndRecorded(t *testing.T) {
	key := newProjectWithEmailChannel(t, "admin")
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
	labels := `channel="email",project="` + key.Slug + `",`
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
// make up, with an admin key, which manages, and a Channel on the fake Provider.
func TestIntegratedSystemVersioningATemplateThroughTheAPIGetsTheNumberingThatNeverRestarts(t *testing.T) {
	project := newProjectWithEmailChannel(t, "manage")
	key := project.Key
	from := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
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
		var audit struct{ Data []json.RawMessage }
		call(t, http.MethodGet, "/v1/audit-log?resource_type=template&from="+from, key, "", http.StatusOK, &audit)
		return len(audit.Data)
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

// TestIntegratedSystemDeletingAChannelATemplateDeclaresThroughTheAPIGets409UntilTheTemplateIsDeleted
// runs the Channel em uso scenario of docs/specs/templates.md against the api of
// the make up, with an admin key, which manages, and a Channel on the fake Provider.
func TestIntegratedSystemDeletingAChannelATemplateDeclaresThroughTheAPIGets409UntilTheTemplateIsDeleted(t *testing.T) {
	key := newProjectWithEmailChannel(t, "manage").Key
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

// TestIntegratedSystemReachesARecipientWithASlashAtItsLocationAndDeletingItKeepsItsDeliveries
// runs against the api and worker of the make up.
func TestIntegratedSystemReachesARecipientWithASlashAtItsLocationAndDeletingItKeepsItsDeliveries(t *testing.T) {
	project := newProjectWithEmailChannel(t, "admin")
	from := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)

	location := call(t, http.MethodPost, "/v1/recipients", project.Key, `{"external_id": "a/b", "addresses": {"email": "a@b.com"}}`,
		http.StatusCreated, nil).Get("Location")

	if location != "/v1/recipients/a%2Fb" {
		t.Fatalf("Location %q, quer /v1/recipients/a%%2Fb", location)
	}
	var read struct {
		ExternalID string            `json:"external_id"`
		Addresses  map[string]string `json:"addresses"`
	}
	call(t, http.MethodGet, location, project.Key, "", http.StatusOK, &read)
	if read.ExternalID != "a/b" || read.Addresses["email"] != "a@b.com" {
		t.Errorf("GET %s: %+v, quer o Recipient a/b", location, read)
	}

	call(t, http.MethodPost, "/v1/direct-messages", project.Key, `{"content": {"email": {"subject": "Oi", "html": "<p>e2e</p>"}},
		"to": [{"external_id": "a/b", "addresses": {"email": "a@b.com"}}]}`, http.StatusAccepted, nil)
	deliveries := "/v1/deliveries?recipient=a%2Fb&from=" + from
	count := func() int {
		var page struct{ Data []json.RawMessage }
		call(t, http.MethodGet, deliveries, project.Key, "", http.StatusOK, &page)
		return len(page.Data)
	}
	for deadline := time.Now().Add(15 * time.Second); count() != 1; time.Sleep(200 * time.Millisecond) { // the history is eventual
		if time.Now().After(deadline) {
			t.Fatalf("GET %s: sem a Delivery de a/b", deliveries)
		}
	}

	call(t, http.MethodDelete, location, project.Key, "", http.StatusNoContent, nil)

	call(t, http.MethodGet, location, project.Key, "", http.StatusNotFound, nil)
	if n := count(); n != 1 {
		t.Errorf("GET %s depois do DELETE: %d Deliveries, quer a mesma 1", deliveries, n)
	}
}

// deliveredTo publishes a Direct message to to through the API of the make up
// and returns its one Delivery's status, reason and Address once final.
func deliveredTo(t *testing.T, project e2eProject, to string) string {
	t.Helper()
	location := call(t, http.MethodPost, "/v1/direct-messages", project.Key, `{"content": {"email": {"subject": "Oi", "html": "<p>e2e</p>"}},
		"to": [`+to+`]}`, http.StatusAccepted, nil).Get("Location")
	path, query, _ := strings.Cut(location, "?")
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) { // the history is eventual
		var page struct {
			Data []struct {
				Status  string  `json:"status"`
				Reason  *string `json:"reason"`
				Address *string `json:"address"`
			} `json:"data"`
		}
		status, _, answer := send(t, http.MethodGet, path+"/deliveries?"+query, project.Key, "")
		json.Unmarshal(answer, &page)
		if len(page.Data) == 1 && page.Data[0].Status != "sending" && page.Data[0].Status != "retrying" {
			d := page.Data[0]
			return strings.Join([]string{d.Status, cmp.Or(ptr(d.Reason), "-"), cmp.Or(ptr(d.Address), "-")}, " ")
		}
		if (status != http.StatusOK && status != http.StatusNotFound) || time.Now().After(deadline) {
			t.Fatalf("GET %s: status %d, body %s, quer uma Delivery final", path, status, answer)
		}
	}
}

func ptr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// TestSystemPublishingToAnExternalIDGetsItsRegisteredAddressUnlessOneComesInline
// runs against the api and worker of the make up.
func TestSystemPublishingToAnExternalIDGetsItsRegisteredAddressUnlessOneComesInline(t *testing.T) {
	project := newProjectWithEmailChannel(t, "admin")
	call(t, http.MethodPost, "/v1/recipients", project.Key, `{"external_id": "u1", "addresses": {"email": "u1@x.com"}}`, http.StatusCreated, nil)

	for to, want := range map[string]string{
		`{"external_id": "u1"}`: "sent - u1@x.com",
		`{"external_id": "u1", "addresses": {"email": "outro@x.com"}}`: "sent - outro@x.com",
		`{"external_id": "u2"}`: "skipped recipient_not_found -",
	} {
		if got := deliveredTo(t, project, to); got != want {
			t.Errorf("to %s: Delivery %q, quer %q", to, got, want)
		}
	}
}

// TestSystemSavingARecipientThroughADirectMessageRegistersItWithoutAnAuditRow
// runs against the api and worker of the make up.
func TestSystemSavingARecipientThroughADirectMessageRegistersItWithoutAnAuditRow(t *testing.T) {
	project := newProjectWithEmailChannel(t, "admin")
	from := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)

	got := deliveredTo(t, project, `{"external_id": "u-saved", "save": true, "addresses": {"sms": "+55"}, "attributes": {"account": 12345678901234567890}}`)

	if got != "skipped missing_address -" {
		t.Errorf("Delivery %q, quer skipped missing_address: registrado pelo save, sem email", got)
	}
	var read struct {
		Addresses  map[string]string `json:"addresses"`
		Attributes json.RawMessage   `json:"attributes"`
	}
	call(t, http.MethodGet, "/v1/recipients/u-saved", project.Key, "", http.StatusOK, &read)
	if read.Addresses["sms"] != "+55" || string(read.Attributes) != `{"account":12345678901234567890}` {
		t.Errorf("Recipient %+v %s, quer o sms e o account com todos os dígitos", read.Addresses, read.Attributes)
	}
	var audit struct{ Data []json.RawMessage }
	call(t, http.MethodGet, "/v1/audit-log?resource_type=recipient&resource_id=u-saved&from="+from, project.Key, "", http.StatusOK, &audit)
	if len(audit.Data) != 0 {
		t.Errorf("audit_log %s, quer nenhuma linha: o save é escrita do worker", audit.Data)
	}
}

// TestIntegratedSystemFillsAGroupOf999AllOrNothingAndDeletingARecipientTakesItOut
// runs against the api of the make up.
func TestIntegratedSystemFillsAGroupOf999AllOrNothingAndDeletingARecipientTakesItOut(t *testing.T) {
	project := newProjectWithEmailChannel(t, "admin")
	ids := make([]string, 999)
	for i := range ids {
		ids[i] = fmt.Sprintf("u%03d", i)
		call(t, http.MethodPost, "/v1/recipients", project.Key, `{"external_id": "`+ids[i]+`"}`, http.StatusCreated, nil)
	}
	call(t, http.MethodPost, "/v1/groups", project.Key, `{"key": "vip"}`, http.StatusCreated, nil)
	members := func() []string {
		out := []string{}
		for path := "/v1/groups/vip/members?limit=500"; ; {
			var page struct {
				Data []struct {
					ExternalID string `json:"external_id"`
				} `json:"data"`
				NextCursor *string `json:"next_cursor"`
			}
			call(t, http.MethodGet, path, project.Key, "", http.StatusOK, &page)
			for _, m := range page.Data {
				out = append(out, m.ExternalID)
			}
			if page.NextCursor == nil {
				return out
			}
			path = "/v1/groups/vip/members?limit=500&cursor=" + *page.NextCursor
		}
	}
	list := func(ids ...string) string {
		b, _ := json.Marshal(map[string][]string{"external_ids": ids})
		return string(b)
	}

	var unknown struct {
		Type    string   `json:"type"`
		Missing []string `json:"missing"`
	}
	call(t, http.MethodPost, "/v1/groups/vip/members", project.Key, list(append(slices.Clone(ids), "u999")...), http.StatusUnprocessableEntity, &unknown)

	if !strings.HasSuffix(unknown.Type, "#unknown-recipients") || !slices.Equal(unknown.Missing, []string{"u999"}) {
		t.Errorf("422 %+v, quer unknown-recipients com missing [u999]", unknown)
	}
	if got := members(); len(got) != 0 {
		t.Fatalf("membros depois do 422: %d, quer o Group vazio", len(got))
	}

	call(t, http.MethodPost, "/v1/groups/vip/members", project.Key, list(ids...), http.StatusNoContent, nil)

	if got := members(); !slices.Equal(got, ids) {
		t.Fatalf("membros: %d, quer os 999 em ordem", len(got))
	}

	call(t, http.MethodDelete, "/v1/recipients/u500", project.Key, "", http.StatusNoContent, nil)

	if got := members(); len(got) != 998 || slices.Contains(got, "u500") {
		t.Errorf("membros depois de apagar u500: %d, quer 998 sem u500", len(got))
	}
}

// TestSystemPublishingAnEventGetsEachRecipientOfItsFlowSentTheTemplateOnce runs
// the first two scenarios of docs/specs/flows.md against the api and worker of
// the make up: the to and a Group, with a member in both.
func TestSystemPublishingAnEventGetsEachRecipientOfItsFlowSentTheTemplateOnce(t *testing.T) {
	project := newProjectWithEmailChannel(t, "admin")
	key := project.Key
	from := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	for _, id := range []string{"u1", "u2", "u3"} {
		call(t, http.MethodPost, "/v1/recipients", key, `{"external_id": "`+id+`", "addresses": {"email": "`+id+`@x.com"}, "attributes": {"name": "`+id+`"}}`,
			http.StatusCreated, nil)
	}
	call(t, http.MethodPost, "/v1/groups", key, `{"key": "team"}`, http.StatusCreated, nil)
	call(t, http.MethodPost, "/v1/groups/team/members", key, `{"external_ids": ["u1", "u2", "u3"]}`, http.StatusNoContent, nil)
	call(t, http.MethodPost, "/v1/templates", key, `{"key": "receipt", "required": ["data.order_id", "recipient.attributes.name"],
		"content": {"email": {"subject": "Pedido {{.data.order_id}}", "html": "<p>Oi {{.recipient.attributes.name}}</p>"}}}`, http.StatusCreated, nil)
	call(t, http.MethodPost, "/v1/flows", key, `{"key": "receipts", "event": "order.paid", "template": "receipt", "groups": ["team"]}`,
		http.StatusCreated, nil)

	location := call(t, http.MethodPost, "/v1/events", key, `{"name": "order.paid", "data": {"order_id": 7},
		"to": [{"external_id": "u1", "addresses": {"email": "inline@x.com"}}]}`, http.StatusAccepted, nil).Get("Location")

	wantRuns := `[{"flow":"receipts","template":{"key":"receipt","version":1},"status":"expanded","reason":null,"missing":null,"recipient_count":3}]`
	wantCounts := `[{"status":"sent","reason":null,"count":3}]`
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		status, _, answer := send(t, http.MethodGet, location, key, "")
		var publication struct {
			FlowRuns       json.RawMessage `json:"flow_runs"`
			DeliveryCounts json.RawMessage `json:"delivery_counts"`
		}
		json.Unmarshal(answer, &publication)
		if status == http.StatusOK && string(publication.FlowRuns) == wantRuns && string(publication.DeliveryCounts) == wantCounts {
			break
		}
		if (status != http.StatusOK && status != http.StatusNotFound) || time.Now().After(deadline) {
			t.Fatalf("GET %s: status %d, body %s, quer flow_runs %s e delivery_counts %s", location, status, answer, wantRuns, wantCounts)
		}
	}
	var page struct {
		Data []struct {
			Recipient struct {
				ExternalID string `json:"external_id"`
			} `json:"recipient"`
			Address  string `json:"address"`
			Flow     string `json:"flow"`
			Template struct {
				Key     string `json:"key"`
				Version int    `json:"version"`
			} `json:"template"`
		} `json:"data"`
	}
	call(t, http.MethodGet, "/v1/deliveries?flow=receipts&from="+from, key, "", http.StatusOK, &page)
	var got []string
	for _, d := range page.Data {
		got = append(got, fmt.Sprintf("%s %s %s %s v%d", d.Recipient.ExternalID, d.Address, d.Flow, d.Template.Key, d.Template.Version))
	}
	slices.Sort(got)
	want := []string{"u1 inline@x.com receipts receipt v1", "u2 u2@x.com receipts receipt v1", "u3 u3@x.com receipts receipt v1"}
	if !slices.Equal(got, want) {
		t.Errorf("Deliveries do Flow %q, quer %q: o u1 do to vence o do Group", got, want)
	}
}

// e2eWebhookSecret is the webhook_secret the test's Channel gets: whsec_ and a key in base64.
const e2eWebhookSecret = "whsec_ZTJlLXdlYmhvb2stc2VjcmV0LWRvLXRlc3Rl"

// webhook posts a Resend event of typ, created at createdAt, with the reference
// ref, to the webhook of project and channel, signed with secret as Svix signs
// it, and returns the status and headers.
func webhook(t *testing.T, project, channel, secret, typ, createdAt, ref string) (int, http.Header) {
	t.Helper()
	body := `{"type": "` + typ + `", "created_at": "` + createdAt + `", "data": {"to": ["a@b.com"], "tags": {"dispatcher_ref": "` + ref + `"}}}`
	id, timestamp := fmt.Sprintf("msg_%d", time.Now().UnixNano()), strconv.FormatInt(time.Now().Unix(), 10)
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + timestamp + "." + body))
	req, err := http.NewRequest(http.MethodPost, os.Getenv("API_URL")+"/v1/webhooks/"+project+"/"+channel, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("svix-id", id)
	req.Header.Set("svix-timestamp", timestamp)
	req.Header.Set("svix-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST webhook: %v", err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header
}

// TestProviderReportingADeliveryThroughTheWebhookHasItInTheHistoryWithTheStatusUnchanged
// runs the first two acceptance criteria of docs/specs/delivery-reports.md against
// the api and worker of the make up, without the network: a fake Channel
// repointed to resend with a webhook_secret, which the webhook route never calls.
func TestProviderReportingADeliveryThroughTheWebhookHasItInTheHistoryWithTheStatusUnchanged(t *testing.T) {
	project := newProjectWithEmailChannel(t, "admin")
	call(t, http.MethodPost, "/v1/channels", project.Key, `{"name": "sandbox", "provider": "fake", "address_label": "email"}`, http.StatusCreated, nil)
	location := call(t, http.MethodPost, "/v1/direct-messages", project.Key, `{"content": {"email": {"subject": "Oi", "html": "<p>e2e</p>"}},
		"to": [{"addresses": {"email": "a@b.com"}}]}`, http.StatusAccepted, nil).Get("Location")
	path, query, _ := strings.Cut(location, "?")
	var page struct {
		Data []struct {
			ID         string    `json:"id"`
			OccurredAt time.Time `json:"occurred_at"`
			Status     string    `json:"status"`
		} `json:"data"`
	}
	for deadline := time.Now().Add(15 * time.Second); len(page.Data) != 1 || page.Data[0].Status != "sent"; time.Sleep(200 * time.Millisecond) {
		status, _, answer := send(t, http.MethodGet, path+"/deliveries?"+query, project.Key, "")
		json.Unmarshal(answer, &page)
		if (status != http.StatusOK && status != http.StatusNotFound) || time.Now().After(deadline) {
			t.Fatalf("GET %s: status %d, body %s, quer a Delivery sent", path, status, answer)
		}
	}
	d := page.Data[0]
	ref := domain.EncodeDeliveryRef(uuid.MustParse(d.ID), d.OccurredAt)
	call(t, http.MethodPatch, "/v1/channels/email", project.Key, `{"provider": "resend", "settings": {"from": "noreply@example.com"},
		"credentials": {"api_key": "re_fake", "webhook_secret": "`+e2eWebhookSecret+`"}}`, http.StatusOK, nil)

	type reports struct {
		DeliveredAt *time.Time `json:"delivered_at"`
		BouncedAt   *time.Time `json:"bounced_at"`
	}
	// reportsOnceSet reads the Delivery until done says its reports are in.
	reportsOnceSet := func(done func(reports) bool) (string, reports) {
		t.Helper()
		var got struct {
			Status  string  `json:"status"`
			Reports reports `json:"reports"`
		}
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			call(t, http.MethodGet, "/v1/deliveries/"+d.ID+"?"+query, project.Key, "", http.StatusOK, &got)
			if done(got.Reports) {
				return got.Status, got.Reports
			}
			if time.Now().After(deadline) {
				t.Fatalf("reports %+v, ainda sem o esperado", got.Reports)
			}
		}
	}
	deliveredAt := time.Date(2026, 12, 27, 14, 3, 5, 123000000, time.UTC)
	if status, _ := webhook(t, project.Slug, "email", e2eWebhookSecret, "email.delivered", deliveredAt.Format(time.RFC3339Nano), ref); status != http.StatusNoContent {
		t.Fatalf("email.delivered: status %d, quer 204", status)
	}
	if status, r := reportsOnceSet(func(r reports) bool { return r.DeliveredAt != nil }); status != "sent" || !r.DeliveredAt.Equal(deliveredAt) {
		t.Errorf("status %s e delivered_at %v, quer sent e %v", status, r.DeliveredAt, deliveredAt)
	}

	// The second delivered is ignored: the worker's metric says when it was handled.
	if status, _ := webhook(t, project.Slug, "email", e2eWebhookSecret, "email.delivered", "2026-12-27T15:00:00Z", ref); status != http.StatusNoContent {
		t.Fatalf("segundo email.delivered: status %d, quer 204", status)
	}
	ignored := `dispatcher_delivery_reports_total{channel="email",project="` + project.Slug + `",provider="resend",result="ignored",type="delivered"} 1`
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		resp, err := http.Get("http://worker:9090/metrics")
		if err != nil {
			t.Fatalf("GET /metrics do worker: %v", err)
		}
		metrics, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(metrics), "\n"+ignored+"\n") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/metrics do worker sem %q", ignored)
		}
	}
	bouncedAt := time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC)
	if status, _ := webhook(t, project.Slug, "email", e2eWebhookSecret, "email.bounced", bouncedAt.Format(time.RFC3339Nano), ref); status != http.StatusNoContent {
		t.Fatalf("email.bounced: status %d, quer 204", status)
	}
	if status, r := reportsOnceSet(func(r reports) bool { return r.BouncedAt != nil }); status != "sent" || !r.BouncedAt.Equal(bouncedAt) || !r.DeliveredAt.Equal(deliveredAt) {
		t.Errorf("status %s, delivered_at %v e bounced_at %v, quer sent, %v e %v", status, r.DeliveredAt, r.BouncedAt, deliveredAt, bouncedAt)
	}

	status, header := webhook(t, project.Slug, "email", "whsec_b3V0cm8tc2VncmVkby1kZS1vdXRyYS1jb250YQ==", "email.delivered", "2026-12-27T17:00:00Z", ref)
	if status != http.StatusUnauthorized || header.Get("WWW-Authenticate") != "" {
		t.Errorf("assinatura errada: status %d, WWW-Authenticate %q, quer 401 sem ele", status, header.Get("WWW-Authenticate"))
	}
	if status, _ := webhook(t, project.Slug, "sandbox", e2eWebhookSecret, "email.delivered", "2026-12-27T17:00:00Z", ref); status != http.StatusNotFound {
		t.Errorf("Channel fake: status %d, quer 404", status)
	}
}
