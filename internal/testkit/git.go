// Package testkit helps tests build throwaway projects, stores and remotes, and
// check results with plain git instead of aimd's own code.
package testkit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/gitcmd"
)

// Main runs a package's tests away from the developer's own git settings and
// aimd folder. Call it from TestMain.
func Main(m *testing.M) {
	tmp, err := os.MkdirTemp("", "aimd-test-home-")
	if err != nil {
		panic(err)
	}
	for k, v := range map[string]string{
		"HOME":                tmp,
		"AIMD_HOME":           filepath.Join(tmp, "aimd"),
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		// Background maintenance would still be writing while a test's folder is
		// being deleted.
		"GIT_CONFIG_COUNT":   "2",
		"GIT_CONFIG_KEY_0":   "gc.auto",
		"GIT_CONFIG_VALUE_0": "0",
		"GIT_CONFIG_KEY_1":   "maintenance.auto",
		"GIT_CONFIG_VALUE_1": "false",
		// Waiting until data is really on the disk only matters if the power fails,
		// which no test can check.
		"GIT_TEST_FSYNC":  "0",
		"GIT_AUTHOR_NAME": "test", "GIT_AUTHOR_EMAIL": "test@example.com",
		"GIT_COMMITTER_NAME": "test", "GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		if err := os.Setenv(k, v); err != nil {
			panic(err)
		}
	}
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

// Git runs git in dir and returns its output exactly as printed.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	return GitIn(t, dir, nil, args...)
}

// GitIn is Git with input.
func GitIn(t testing.TB, dir string, in []byte, args ...string) string {
	t.Helper()
	c := gitcmd.Command(append([]string{"-C", dir}, args...)...)
	c.Stdin = strings.NewReader(string(in))
	var stderr strings.Builder
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, stderr.String())
	}
	return string(out)
}

// NewRemote returns the path of a new, empty, bare repository.
func NewRemote(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote.git")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	Git(t, dir, "init", "-q", "--bare", "-b", "main")
	return dir
}

// BranchFiles returns the saved files of one project, path to content, as plain
// git reads them from the main branch of repo.
func BranchFiles(t testing.TB, repo, key string) map[string]string {
	t.Helper()
	return FilesAt(t, repo, "refs/heads/main", key)
}

// FilesAt is BranchFiles for any commit.
func FilesAt(t testing.TB, repo, commit, key string) map[string]string {
	t.Helper()
	prefix := "projects/" + key + "/files/"
	var paths, ids []string
	for _, line := range strings.Split(Git(t, repo, "ls-tree", "-r", "-z", commit), "\x00") {
		meta, path, ok := strings.Cut(line, "\t")
		if ok && strings.HasPrefix(path, prefix) {
			paths, ids = append(paths, strings.TrimPrefix(path, prefix)), append(ids, strings.Fields(meta)[2])
		}
	}
	files := map[string]string{}
	for i, content := range Blobs(t, repo, ids) {
		files[paths[i]] = content
	}
	return files
}

// Blobs returns the contents of blobs, in one go.
func Blobs(t testing.TB, repo string, ids []string) []string {
	t.Helper()
	if len(ids) == 0 {
		return nil
	}
	out := GitIn(t, repo, []byte(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch")
	var contents []string
	for _, id := range ids {
		head, rest, _ := strings.Cut(out, "\n")
		var size int
		if _, err := fmt.Sscanf(head, id+" blob %d", &size); err != nil || len(rest) <= size {
			t.Fatalf("git says %q about blob %s", head, id)
		}
		contents, out = append(contents, rest[:size]), rest[size+1:]
	}
	return contents
}
