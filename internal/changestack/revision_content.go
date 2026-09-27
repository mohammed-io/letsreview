package changestack

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// RevisionContent fingerprints the raw diff plus in-memory artifact
// content (QALAMIO-54): the DB-served artifacts have no file stat to
// hash, so the bytes (and their lengths as drift guards) ride the hash
// directly.
func RevisionContent(raw string, layers, findings []byte) string {
	h := sha256.New()
	h.Write([]byte(raw))
	for _, b := range [][]byte{layers, findings} {
		fmt.Fprintf(h, "%d:", len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}
