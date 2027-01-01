package project

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

// DeriveKey normalizes a git remote URL to a filesystem-safe project key.
//
// Normalization rules (applied in order):
//  1. Strip the protocol, such as https:// or ssh://, or a leading git@, and for
//     web addresses whatever follows a '?' or '#'
//  2. Strip user info ('user@') only when the '@' is in the authority
//     (before the first '/'); an '@' inside the path never truncates the host
//  3. Drop an explicit SSH port (':<digits>'); otherwise convert the scp ':'
//     host:path separator to '/'
//  4. Strip .git suffix
//  5. Lowercase the result
//  6. Convert '/' to '~' for filesystem safety
//
// The port handling makes keys stable: ssh://git@host:22/org/repo.git and
// git@host:org/repo.git both derive to "host~org~repo".
func DeriveKey(remoteURL string) (string, error) {
	if remoteURL == "" {
		return "", fmt.Errorf("remote URL is empty")
	}
	key := strings.ReplaceAll(normalize(remoteURL), "/", "~")
	if key == "" {
		return "", fmt.Errorf("could not derive key from remote URL: %q", remoteURL)
	}
	return key, nil
}

// SameRemote reports whether two addresses lead to the same repository. Their keys do
// not tell: me/app and me~app have the same one.
func SameRemote(a, b string) bool {
	return a != "" && b != "" && normalize(a) == normalize(b)
}

// normalize returns "host/path" for all the ways to write an address.
func normalize(s string) string {
	// Step 1: Strip the protocol. A query can hold a token.
	s = redact.URL(s)
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	} else {
		s = strings.TrimPrefix(s, "git@")
	}

	// Step 2: Strip user info ('user@') only when '@' occurs in the authority
	// (before the first '/'). An '@' in the path must not truncate the host.
	s = stripUserinfo(s)

	// Step 3: Drop an explicit SSH port or convert the scp ':' separator.
	s = handlePortAndScpSeparator(s)

	// Step 4: Strip .git suffix.
	s = strings.TrimSuffix(s, ".git")

	// Step 5: Lowercase.
	return strings.ToLower(s)
}

// stripUserinfo removes a leading 'user@' when the '@' appears in the authority
// (before the first '/'). An '@' that occurs in the path is left untouched so
// it cannot truncate the host.
func stripUserinfo(s string) string {
	authority, _, _ := strings.Cut(s, "/")
	// The last '@' ends the user info: a password may contain others, and cutting
	// at the first would leave part of it in the key.
	return s[strings.LastIndex(authority, "@")+1:]
}

// handlePortAndScpSeparator handles the first ':' in the authority. If the
// segment after it (up to the next '/') is all digits, it is an explicit port
// and is dropped entirely so the port never appears in the key. Otherwise the
// ':' is the scp host:path separator and is converted to '/'.
func handlePortAndScpSeparator(s string) string {
	colon := strings.Index(s, ":")
	if colon == -1 {
		return s
	}
	rest := s[colon+1:]
	end := strings.Index(rest, "/")
	var seg, tail string
	if end == -1 {
		seg = rest
		tail = ""
	} else {
		seg = rest[:end]
		tail = rest[end:] // includes the leading '/'
	}

	if seg != "" && isAllDigits(seg) {
		// Explicit port: drop ':<digits>' entirely.
		return s[:colon] + tail
	}

	// scp host:path separator: convert the first ':' to '/'.
	return s[:colon] + "/" + s[colon+1:]
}

// isAllDigits reports whether s is non-empty and consists only of ASCII digits.
func isAllDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// DeriveKeyFromPath returns a filesystem-safe project key for repositories with
// no remote. Format: "local~" + sha256(absPath)[:8] + "~" + filepath.Base(absPath),
// all lowercase.
func DeriveKeyFromPath(absPath string) string {
	hash := sha256.Sum256([]byte(absPath))
	shortHash := fmt.Sprintf("%x", hash[:4]) // 4 bytes = 8 hex chars
	base := strings.ToLower(filepath.Base(absPath))
	return "local~" + shortHash + "~" + base
}
