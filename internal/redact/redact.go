// Package redact removes credentials from URLs before they are stored or shown.
package redact

import (
	"regexp"
	"strings"
)

// URL returns rawURL without its credentials. The user name of an SSH URL is kept
// because it is part of the address (git@host); everywhere else a user name can
// itself be a token, so the whole user part goes. An scp-style address
// (git@host:path) cannot hold a password and is returned unchanged.
func URL(rawURL string) string {
	scheme, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		return rawURL
	}
	end := strings.IndexAny(rest, "/?#")
	if end == -1 {
		end = len(rest)
	}
	at := strings.LastIndex(rest[:end], "@")
	if at == -1 {
		return rawURL
	}
	user := ""
	if strings.Contains(strings.ToLower(scheme), "ssh") {
		name, _, _ := strings.Cut(rest[:at], ":")
		user = name + "@"
	}
	return scheme + "://" + user + rest[at+1:]
}

// urlWithUser matches the start of a URL in running text, up to the last '@'
// before its path.
var urlWithUser = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s/?#]*@`)

// Text applies URL to every URL inside s, such as git's error output.
func Text(s string) string {
	return urlWithUser.ReplaceAllStringFunc(s, URL)
}
