package release

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"errors"
)

// ParseUpdatePublicKey accepts a canonical base64-encoded Ed25519 SubjectPublicKeyInfo.
// The same parser checks the build input before it becomes a linker argument.
func ParseUpdatePublicKey(encoded string) (ed25519.PublicKey, error) {
	if encoded == "" {
		return nil, errors.New("this build has no release verification key. Install an official signed build or rebuild from source")
	}
	der, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || base64.StdEncoding.EncodeToString(der) != encoded {
		return nil, errors.New("invalid base64 release public key")
	}
	key, err := x509.ParsePKIXPublicKey(der)
	pub, ok := key.(ed25519.PublicKey)
	if err != nil || !ok || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("expected an Ed25519 release public key")
	}
	return pub, nil
}
