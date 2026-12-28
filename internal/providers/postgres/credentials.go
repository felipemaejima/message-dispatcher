package postgres

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
)

// credentialsCipher encrypts a Channel's credentials with AES-256-GCM (ADR
// 0006): the blob is the random 12-byte nonce followed by the ciphertext and
// its tag, and the AAD is project/name, so a blob copied to another Channel or
// Project does not open. No key id per row: open tries the current key, then
// the previous one.
type credentialsCipher struct{ current, previous cipher.AEAD }

// newCredentialsCipher takes the decoded CREDENTIALS_KEY and
// CREDENTIALS_KEY_PREVIOUS, 32 bytes each; previous is nil when absent.
func newCredentialsCipher(current, previous []byte) (*credentialsCipher, error) {
	c := &credentialsCipher{}
	var err error
	if c.current, err = newAEAD(current); err != nil {
		return nil, err
	}
	if previous != nil {
		if c.previous, err = newAEAD(previous); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block) // prepends the 12-byte nonce to what it seals
}

// aad binds a blob to its Channel; neither slug takes a /, so the join is unambiguous.
func aad(project, name string) []byte { return []byte(project + "/" + name) }

// seal encrypts credentials, as JSON, with the current key.
func (c *credentialsCipher) seal(project, name string, credentials map[string]any) ([]byte, error) {
	plain, err := json.Marshal(credentials)
	if err != nil {
		return nil, err
	}
	return c.current.Seal(nil, nil, plain, aad(project, name)), nil
}

// open decrypts blob with the current key or, when its tag fails, the previous
// one; false when neither does.
func (c *credentialsCipher) open(project, name string, blob []byte) (map[string]any, bool) {
	for _, key := range []cipher.AEAD{c.current, c.previous} {
		if key == nil {
			continue
		}
		plain, err := key.Open(nil, nil, blob, aad(project, name))
		if err != nil {
			continue
		}
		var credentials map[string]any
		if json.Unmarshal(plain, &credentials) == nil {
			return credentials, true
		}
	}
	return nil, false
}
