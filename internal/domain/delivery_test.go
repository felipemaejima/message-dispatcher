package domain

import (
	"testing"
	"uuid"
)

var publicationID = uuid.MustParse("0f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b")

func TestUUIDv5MatchesTheRFCExample(t *testing.T) {
	dns := uuid.MustParse("6ba7b810-9dad-11d1-80b4-00c04fd430c8") // RFC 9562 namespace for DNS names
	if got := uuidV5(dns, "www.example.com"); got != uuid.MustParse("2ed6657d-e927-568b-95e1-2665a8aea6a2") {
		t.Errorf("got %v, want 2ed6657d-e927-568b-95e1-2665a8aea6a2", got)
	}
}

func TestWorkerRedeliveringAPublicationDerivesTheSameDeliveryIDs(t *testing.T) {
	a := DeliveryID("acme", publicationID, "", "e:u1", "email")
	b := DeliveryID("acme", publicationID, "", "e:u1", "email")

	if a != b || a.String()[14] != '5' {
		t.Errorf("got %v and %v, want the same version 5 UUID", a, b)
	}
}

func TestRecipientWithExternalID3AndTheRecipientAtPosition3GetDifferentDeliveries(t *testing.T) {
	byExternalID := Recipient{ExternalID: "3"}.Identity(0)
	byPosition := Recipient{Addresses: map[string]string{"email": "a@b.com"}}.Identity(3)

	if byExternalID != "e:3" || byPosition != "p:3" ||
		DeliveryID("acme", publicationID, "", byExternalID, "email") == DeliveryID("acme", publicationID, "", byPosition, "email") {
		t.Errorf("identities %q and %q collide", byExternalID, byPosition)
	}
}

func TestRecipientReachedThroughTwoChannelsGetsADeliveryPerChannel(t *testing.T) {
	if DeliveryID("acme", publicationID, "", "e:u1", "email") == DeliveryID("acme", publicationID, "", "e:u1", "sms") {
		t.Error("the same id for email and sms")
	}
	if DeliveryID("acme", publicationID, "", "e:u1", "email") == DeliveryID("globex", publicationID, "", "e:u1", "email") {
		t.Error("the same id in two Projects")
	}
}

func TestWorkerMixingCasesInOneRoundReturnsTheOutcomeThatPrevails(t *testing.T) {
	// From the strongest down: retry(postgres) > retry(attempt, n) > retry(rate_limit) > requeue > ack.
	order := []Outcome{RetryPostgres, RetryAttempt(1), RetryRateLimit, Requeue, Ack}
	for i, strong := range order {
		for _, weak := range order[i:] {
			if got := Prevail(strong, weak); got != strong {
				t.Errorf("Prevail(%+v, %+v) = %+v, want %+v", strong, weak, got, strong)
			}
			if got := Prevail(weak, strong); got != strong {
				t.Errorf("Prevail(%+v, %+v) = %+v, want %+v", weak, strong, got, strong)
			}
		}
	}
	if got := Prevail(RetryAttempt(3), RetryAttempt(5)); got != RetryAttempt(5) {
		t.Errorf("Prevail of attempts 3 and 5 = %+v, want the greater n", got)
	}
	if got := Prevail(RetryAttempt(5), RetryAttempt(3)); got != RetryAttempt(5) {
		t.Errorf("Prevail of attempts 5 and 3 = %+v, want the greater n", got)
	}
}
