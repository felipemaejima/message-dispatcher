package domain

import (
	"encoding/base64"
	"encoding/binary"
	"regexp"
	"strings"
	"testing"
	"time"
	"uuid"
)

// rawRef is a reference built by hand: occurred_at in Unix microseconds, then the id.
func rawRef(micros int64, id uuid.UUID) string {
	b := binary.BigEndian.AppendUint64(nil, uint64(micros))
	return base64.RawURLEncoding.EncodeToString(append(b, id[:]...))
}

func TestProviderEchoingTheReferenceOfADeliveryLetsTheCoreFindItsIDAndOccurredAtToTheMicrosecond(t *testing.T) {
	id := DeliveryID("acme", publicationID, "", "e:u1", "email")
	occurredAt := time.Date(2026, 12, 27, 14, 3, 5, 123456000, time.UTC)

	ref := EncodeDeliveryRef(id, occurredAt)
	gotID, gotAt, err := DecodeDeliveryRef(ref)

	if !regexp.MustCompile(`^[A-Za-z0-9_-]{32}$`).MatchString(ref) || ref != rawRef(occurredAt.UnixMicro(), id) {
		t.Errorf("ref %q, want the 32 characters of the tag's alphabet, occurred_at in microseconds then the id", ref)
	}
	if err != nil || gotID != id || !gotAt.Equal(occurredAt) || gotAt.Location() != time.UTC {
		t.Errorf("decoded %v %v (%v), want %v %v in UTC", gotID, gotAt, err, id, occurredAt)
	}
}

func TestProviderEchoingTheReferenceAtTheEdgesOfTimestamptzHasItDecoded(t *testing.T) {
	id := uuid.New()
	for _, at := range []time.Time{time.Unix(0, 0).UTC(), time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)} {
		if _, got, err := DecodeDeliveryRef(rawRef(at.UnixMicro(), id)); err != nil || !got.Equal(at) {
			t.Errorf("occurred_at %v decoded as %v (%v), want it accepted", at, got, err)
		}
	}
}

func TestSomeoneForgingAReferenceTheCoreCannotStoreHasItRefused(t *testing.T) {
	id := uuid.New()
	valid := rawRef(time.Now().UnixMicro(), id)
	for name, ref := range map[string]string{
		"empty":                 "",
		"31 characters":         valid[:31],
		"33 characters":         valid + "A",
		"standard base64 +":     "+" + valid[1:],
		"padding":               valid[:31] + "=",
		"a line break":          valid[:15] + "\n" + valid[16:],
		"occurred_at negative":  rawRef(-1, id),
		"occurred_at past 9999": rawRef(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro(), id),
		"occurred_at max int64": rawRef(1<<63-1, id),
	} {
		if gotID, at, err := DecodeDeliveryRef(ref); err == nil {
			t.Errorf("%s: %q decoded as %v %v, want refused", name, ref, gotID, at)
		} else if strings.Contains(err.Error(), ref) && ref != "" {
			t.Errorf("%s: error %q echoes the reference", name, err)
		}
	}
}

func TestAPIPublishingADeliveryReportHasTheWorkerReadItBackAsIs(t *testing.T) {
	r := ReportRecord{Project: "acme", Channel: "email", Provider: "resend", DeliveryID: uuid.New(),
		OccurredAt: time.Date(2026, 12, 27, 14, 3, 5, 123456000, time.UTC), Type: ReportBounced,
		ReportedAt: time.Date(2026, 12, 27, 14, 4, 0, 654321000, time.UTC)}

	got, err := ParsePublication(r.Encode())

	if err != nil || got != r {
		t.Errorf("read back %+v (%v), want %+v", got, err, r)
	}
}
