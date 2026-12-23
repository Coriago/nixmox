package enrollment

import (
	"crypto/sha256"
	"encoding/hex"
)

// hash keeps the token itself out of the store.
func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
