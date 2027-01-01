// Package redact removes credentials from URLs before they are stored or shown.
package redact

import (
	"regexp"
	"strings"
)

// URL returns rawURL without its credentials. The user name of an SSH URL is kept
// because it is part of the address (git@host); everywhere else a user name can
// itself be a token, so the whole user part goes, and so does a query or fragment.
// An scp-style address (git@host:path) cannot hold a password and is returned
// unchanged.
func URL(rawURL string) string {
	scheme, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		return rawURL
	}
	kind := strings.ToLower(scheme)
	ssh := strings.Contains(kind, "ssh")
	end := strings.IndexAny(rest, "/?#")
	if end == -1 {
		end = len(rest)
	}
	if at := strings.LastIndex(rest[:end], "@"); at != -1 {
		user := ""
		if ssh {
			name, _, _ := strings.Cut(rest[:at], ":")
			user = name + "@"
		}
		rest = user + rest[at+1:]
	}
	// For ssh, git and file, git takes these characters for a part of the path.
	if i := strings.IndexAny(rest, "?#"); i != -1 && !ssh && kind != "git" && kind != "file" {
		rest = rest[:i]
	}
	return scheme + "://" + rest
}

var (
	// urlWithUser matches the start of a URL in running text, up to the last '@'
	// before its path.
	urlWithUser = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s/?#]*@`)
	// urlWithQuery matches a URL in running text with its query or fragment.
	urlWithQuery = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s?#'"]*[?#][^\s'"]*`)
)

// Text applies URL to every URL inside s, such as git's error output.
func Text(s string) string {
	return urlWithQuery.ReplaceAllStringFunc(urlWithUser.ReplaceAllStringFunc(s, URL), URL)
}
