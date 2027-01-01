package capture

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

// keyBlock matches a private key in text form, also one that is cut off.
var keyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|$)`)

// MaySave reports whether a file's content may be saved, asking about a likely
// secret unless known has the answer. A new answer is added to known.
func MaySave(p string, content []byte, known map[string]home.Answer, ask Asker) (Reason, bool) {
	likely, block := Secret(p, content)
	if !likely {
		return 0, true
	}
	a, ok := known[p]
	if !ok || (block != "" && a.KeyBlock != block) {
		if ask == nil {
			return LikelySecret, false
		}
		save, answered := ask.Secret(p)
		if !answered {
			return LikelySecret, false
		}
		a = home.Answer{Save: save, KeyBlock: block}
		known[p] = a
	}
	if !a.Save {
		return Refused, false
	}
	return 0, true
}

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
