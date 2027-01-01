package capture

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"strings"
)

// keyBlock matches a private key in text form, also one that is cut off.
var keyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|$)`)

// Secret reports whether a file is likely a secret, by its name or because it holds
// a private key. block is the SHA-256 of its private key blocks, "" without any.
func Secret(p string, b []byte) (likely bool, block string) {
	if found := keyBlock.FindAll(b, -1); len(found) > 0 {
		sum := sha256.Sum256(bytes.Join(found, []byte{0}))
		return true, hex.EncodeToString(sum[:])
	}
	name := strings.ToLower(path.Base(p))
	switch {
	case name == ".env.example":
		return false, ""
	case name == ".env", strings.HasPrefix(name, ".env."), name == "id_rsa":
		return true, ""
	}
	switch path.Ext(name) {
	case ".pem", ".key", ".p12":
		return true, ""
	}
	return false, ""
}
