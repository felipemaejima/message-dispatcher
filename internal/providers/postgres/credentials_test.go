package postgres

import (
	"bytes"
	"crypto/rand"
	"maps"
	"testing"
)

// newKey is a CREDENTIALS_KEY as main decodes it: 32 random bytes.
func newKey() []byte {
	k := make([]byte, 32)
	rand.Read(k)
	return k
}

func mustCipher(t *testing.T, current, previous []byte) *credentialsCipher {
	t.Helper()
	c, err := newCredentialsCipher(current, previous)
	if err != nil {
		t.Fatalf("erro montando a cifra: %v", err)
	}
	return c
}

var apiKey = map[string]any{"api_key": "re_secret"}

func TestCredentialsSealedForAChannelOpenOnlyForThatChannelOfThatProject(t *testing.T) {
	c := mustCipher(t, newKey(), nil)

	blob, err := c.seal("acme", "email", apiKey)
	if err != nil {
		t.Fatalf("erro cifrando: %v", err)
	}

	if bytes.Contains(blob, []byte("re_secret")) {
		t.Errorf("blob %q traz a credencial em claro", blob)
	}
	if got, ok := c.open("acme", "email", blob); !ok || !maps.Equal(got, apiKey) {
		t.Errorf("abriu %v (%v), quer %v", got, ok, apiKey)
	}
	for _, aad := range [][2]string{{"acme", "sms"}, {"globex", "email"}, {"acme/e", "mail"}} {
		if got, ok := c.open(aad[0], aad[1], blob); ok || got != nil {
			t.Errorf("abriu como %s/%s: %v, quer ilegível", aad[0], aad[1], got)
		}
	}
}

func TestCredentialsBlobIsTheNonceFollowedByTheCiphertextAndANewNonceEachTime(t *testing.T) {
	c := mustCipher(t, newKey(), nil)

	first, _ := c.seal("acme", "email", apiKey)
	second, _ := c.seal("acme", "email", apiKey)

	// 12 bytes of nonce + the JSON {"api_key":"re_secret"} + 16 bytes of tag
	if want := 12 + len(`{"api_key":"re_secret"}`) + 16; len(first) != want {
		t.Errorf("blob de %d bytes, quer %d", len(first), want)
	}
	if bytes.Equal(first[:12], second[:12]) {
		t.Error("dois blobs com o mesmo nonce")
	}
}

func TestCredentialsSealedWithThePreviousKeyOpenUntilRotated(t *testing.T) {
	old, current := newKey(), newKey()
	blob, _ := mustCipher(t, old, nil).seal("acme", "email", apiKey)

	if got, ok := mustCipher(t, current, old).open("acme", "email", blob); !ok || !maps.Equal(got, apiKey) {
		t.Errorf("com a anterior, abriu %v (%v), quer %v", got, ok, apiKey)
	}
	if _, ok := mustCipher(t, current, nil).open("acme", "email", blob); ok {
		t.Error("abriu sem a chave que cifrou")
	}
	if _, ok := mustCipher(t, current, newKey()).open("acme", "email", blob); ok {
		t.Error("abriu com uma anterior que não é a que cifrou")
	}
}
