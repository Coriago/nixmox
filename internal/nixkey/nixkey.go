// Package nixkey handles Nix binary cache signing keys.
package nixkey

import (
	"crypto/rand"

	"github.com/nix-community/go-nix/pkg/narinfo/signature"
)

// Generate returns a new secret key and its public key in Nix format.
func Generate(name string) (secret, public string, err error) {
	sk, pk, err := signature.GenerateKeypair(name, rand.Reader)
	if err != nil {
		return "", "", err
	}
	return sk.String(), pk.String(), nil
}

// Public derives the public key from a secret key.
func Public(secret string) (string, error) {
	sk, err := signature.LoadSecretKey(secret)
	if err != nil {
		return "", err
	}
	return sk.ToPublicKey().String(), nil
}
