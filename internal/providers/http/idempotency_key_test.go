package http

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/felipemaejima/message-dispatcher/internal/domain"
	"github.com/felipemaejima/message-dispatcher/internal/ports"
	"github.com/felipemaejima/message-dispatcher/internal/ports/portstest"
)

// postWithIdempotencyKey has the holder of key publish body with the header
// Idempotency-Key, absent when idempotencyKey is nil, through an API on s.
func postWithIdempotencyKey(s Services, key string, idempotencyKey *string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/direct-messages", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	if idempotencyKey != nil {
		req.Header.Set("Idempotency-Key", *idempotencyKey)
	}
	return do(router(newTestLogger(), s), req)
}

func ptr(s string) *string { return &s }

func TestIntegratedSystemRepeatingAPostWithTheSameIdempotencyKeyGetsTheSameIDAndTheBrokerTheSameObject(t *testing.T) {
	s := testServices()
	publisher := &portstest.Publisher{}
	s.Publisher = publisher

	first := postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)
	replay := postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)

	if first.Code != http.StatusAccepted || replay.Code != http.StatusAccepted {
		t.Fatalf("status %d then %d (%s), want 202 twice", first.Code, replay.Code, replay.Body.String())
	}
	if first.Body.String() != replay.Body.String() || first.Header().Get("Location") != replay.Header().Get("Location") {
		t.Errorf("answered %s then %s, want the same id and occurred_at", first.Body.String(), replay.Body.String())
	}
	if first.Header().Get("Idempotent-Replayed") != "" || replay.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("Idempotent-Replayed %q then %q, want only the replay marked true",
			first.Header().Get("Idempotent-Replayed"), replay.Header().Get("Idempotent-Replayed"))
	}
	if len(publisher.Published) != 2 || !bytes.Equal(publisher.Published[0], publisher.Published[1]) {
		t.Errorf("published %q, want the same object twice", publisher.Published)
	}
}

func TestIntegratedSystemSendingTheDraftsQuotedIdempotencyKeyReplaysTheRawOne(t *testing.T) {
	s := testServices()

	first := postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)
	replay := postWithIdempotencyKey(s, publishKey, ptr(`"order-42"`), directMessage)

	if replay.Code != http.StatusAccepted || replay.Header().Get("Idempotent-Replayed") != "true" || first.Body.String() != replay.Body.String() {
		t.Errorf("status %d, Idempotent-Replayed %q, answered %s then %s, want the replay of the same key",
			replay.Code, replay.Header().Get("Idempotent-Replayed"), first.Body.String(), replay.Body.String())
	}
}

func TestIntegratedSystemSendingAnIdempotencyKeyOutOfTheRuleGets400AndNothingPublished(t *testing.T) {
	for name, values := range map[string][]string{
		"empty":        {""},
		"empty quoted": {`""`},
		"256 chars":    {strings.Repeat("a", 256)},
		"quote inside": {`a"b`},
		"backslash":    {`a\b`},
		"non-ASCII":    {"pedido-ç"},
		"control":      {"a\x7fb"},
		"repeated":     {"a", "b"},
		"one quote":    {`"abc`},
	} {
		s := testServices()
		publisher := &portstest.Publisher{}
		s.Publisher = publisher
		req := httptest.NewRequest(http.MethodPost, "/v1/direct-messages", strings.NewReader(directMessage))
		req.Header.Set("Authorization", "Bearer "+publishKey)
		for _, v := range values {
			req.Header.Add("Idempotency-Key", v)
		}

		w := do(router(newTestLogger(), s), req)

		if got := fieldErrors(t, w); w.Code != http.StatusBadRequest || !slices.Equal(got, []string{"Idempotency-Key pattern"}) || len(publisher.Published) != 0 {
			t.Errorf("%s: status %d, errors %q, want 400 with Idempotency-Key pattern and nothing published", name, w.Code, got)
		}
	}
}

func TestIntegratedSystemSendingTheLongestIdempotencyKeyOfPrintableASCIIIsAccepted(t *testing.T) {
	key := " !#$%&'()*+,-./09:;<=>?@AZ[]^_`az{|}~" + strings.Repeat("x", 255-37)

	if w := postWithIdempotencyKey(testServices(), publishKey, ptr(key), directMessage); w.Code != http.StatusAccepted || len(key) != 255 {
		t.Errorf("key of %d chars: status %d (%s), want 202", len(key), w.Code, w.Body.String())
	}
}

func TestIntegratedSystemReusingAnIdempotencyKeyWithAnotherBodyGets422AndNothingPublished(t *testing.T) {
	s := testServices()
	publisher := &portstest.Publisher{}
	s.Publisher = publisher
	postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)

	w := postWithIdempotencyKey(s, publishKey, ptr("order-42"), strings.Replace(directMessage, "Oi", "Olá", 1))

	if w.Code != http.StatusUnprocessableEntity || problemBody(t, w)["type"] != problemsURL+"idempotency-key-reused" || len(publisher.Published) != 1 {
		t.Errorf("status %d, body %s, %d published, want 422 idempotency-key-reused and only the first published", w.Code, w.Body.String(), len(publisher.Published))
	}
}

func TestIntegratedSystemRepeatingAPostWhoseOriginalIsStillPublishingGets409(t *testing.T) {
	s := testServices()
	publisher := &portstest.Publisher{}
	s.Publisher = publisher
	fingerprint := sha256.Sum256([]byte("direct_message\x00" + directMessage)) // the spec's fingerprint of the body
	held := ports.IdempotencyKey{Project: "acme", Key: "order-42", Fingerprint: fingerprint[:], ID: uuid.New(), OccurredAt: time.Now().UTC()}
	if _, _, _, err := s.IdempotencyKeys.Take(context.Background(), held, time.Now()); err != nil {
		t.Fatal(err)
	}

	w := postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)

	if w.Code != http.StatusConflict || problemBody(t, w)["type"] != problemsURL+"idempotency-key-in-flight" || len(publisher.Published) != 0 {
		t.Errorf("status %d, body %s, %d published, want 409 idempotency-key-in-flight and nothing published", w.Code, w.Body.String(), len(publisher.Published))
	}
}

func TestIntegratedSystemRepeatingAPostAfterTheBrokerFailedPublishesTheSameID(t *testing.T) {
	s := testServices()
	publisher := &portstest.Publisher{Err: errors.New("amqp: no route")}
	s.Publisher = publisher
	failed := postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)
	publisher.Err = nil

	replay := postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)

	stored := s.IdempotencyKeys.(*portstest.IdempotencyKeys).Stored[[2]string{"acme", "order-42"}]
	if failed.Code != http.StatusInternalServerError || replay.Code != http.StatusAccepted || replay.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("status %d then %d (%s), want 500 then a replayed 202", failed.Code, replay.Code, replay.Body.String())
	}
	if m, err := domain.ParseDirectMessage(publisher.Published[0]); err != nil || m.ID != stored.ID || !m.OccurredAt.Equal(stored.OccurredAt) {
		t.Errorf("published %s (%v), want the stamp the key took first, %s at %s", publisher.Published[0], err, stored.ID, stored.OccurredAt)
	}
	if stored.Locked {
		t.Error("the key stayed locked after the publish")
	}
}

func TestIntegratedSystemUsingTheSameIdempotencyKeyInAnotherProjectPublishesANewPublication(t *testing.T) {
	const globexKey = "mdk_globex00000000000000000000000000000000000"
	s := testServices()
	keys := s.Keys.(*portstest.Keys)
	keys.Stored = append(keys.Stored, portstest.Key{Key: domain.Key{ID: "00000000-0000-0000-0000-000000000007", Project: "globex",
		Scope: domain.ScopePublish, Prefix: domain.KeyPrefix(globexKey)}, Hash: domain.HashKey(globexKey)})
	publisher := &portstest.Publisher{}
	s.Publisher = publisher

	acme := postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)
	globex := postWithIdempotencyKey(s, globexKey, ptr("order-42"), directMessage)

	if acme.Code != http.StatusAccepted || globex.Code != http.StatusAccepted || globex.Header().Get("Idempotent-Replayed") != "" || acme.Body.String() == globex.Body.String() {
		t.Errorf("status %d then %d, Idempotent-Replayed %q, answered %s then %s, want two Publications",
			acme.Code, globex.Code, globex.Header().Get("Idempotent-Replayed"), acme.Body.String(), globex.Body.String())
	}
	if len(publisher.Published) != 2 || !bytes.Contains(publisher.Published[1], []byte(`"project":"globex"`)) {
		t.Errorf("published %q, want the second in globex", publisher.Published)
	}
}

func TestIntegratedSystemWhoseReplayFailsToPublishGets500WithoutIdempotentReplayed(t *testing.T) {
	s := testServices()
	publisher := &portstest.Publisher{}
	s.Publisher = publisher
	postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)
	publisher.Err = errors.New("amqp: no route")

	w := postWithIdempotencyKey(s, publishKey, ptr("order-42"), directMessage)

	if w.Code != http.StatusInternalServerError || w.Header().Get("Idempotent-Replayed") != "" {
		t.Errorf("status %d, Idempotent-Replayed %q, want 500 without it", w.Code, w.Header().Get("Idempotent-Replayed"))
	}
}

func TestIntegratedSystemRepeatingAnAcceptedPostAtTheCapGets202WhateverItsClockReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the clock starts on a whole second: occurred_at with no fraction
		s := testServices()
		publisher := &portstest.Publisher{}
		s.Publisher = publisher
		postWithIdempotencyKey(s, publishKey, nil, directMessage)
		pad := strings.Repeat("x", domain.MaxPublicationSize-len(publisher.Published[0])+len("<p>x</p>"))
		atTheCap := strings.Replace(directMessage, "<p>x</p>", pad, 1) // stamped now, it weighs exactly 1 MiB

		first := postWithIdempotencyKey(s, publishKey, ptr("order-42"), atTheCap)
		time.Sleep(123456 * time.Microsecond) // the repetition's clock reads every fraction digit
		replay := postWithIdempotencyKey(s, publishKey, ptr("order-42"), atTheCap)

		if first.Code != http.StatusAccepted || replay.Code != http.StatusAccepted {
			t.Errorf("status %d then %d (%s), want 202 twice: the replay publishes what the original did", first.Code, replay.Code, replay.Body.String())
		}
	})
}
