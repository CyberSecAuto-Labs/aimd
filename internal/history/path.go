package history

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CheckPath reports why path cannot be saved, or nil. Git drops such a path
// without an error, and on another system some of them would end up in .git.
func CheckPath(path string) error {
	switch {
	case path == "":
		return errors.New("the path is empty")
	case !utf8.ValidString(path):
		return errors.New("its name is not valid UTF-8")
	case strings.ContainsRune(path, 0):
		return errors.New("its name contains a zero byte")
	}
	for _, part := range strings.Split(path, "/") {
		switch {
		case part == "":
			return errors.New("the path is not relative to the project")
		case part == "." || part == "..":
			return errors.New("the path is not in its simplest form")
		case slices.ContainsFunc(strings.Split(part, `\`), likeDotGit):
			return errors.New("git reserves the name .git")
		}
	}
	return nil
}

// likeDotGit reports whether some file system treats name as .git: macOS ignores
// invisible characters, Windows ignores trailing dots and spaces, cuts at a colon,
// separates folders with a backslash too, and has the short form git~1.
func likeDotGit(name string) bool {
	name = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, name)
	name, _, _ = strings.Cut(name, ":")
	name = strings.TrimRight(name, ". ")
	return name == ".git" || name == "git~1"
}

// checkKey reports why key cannot name a project folder in the store, or nil.
func checkKey(key string) error {
	if strings.Contains(key, "/") {
		return errors.New("it contains a slash")
	}
	return CheckPath(key)
}
