package scripts_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRelease stands in for the GitHub CLI. In $FAKE, "state" says whether the release
// is a draft ("true"), public ("false") or not there (no file), "assets" has its files,
// and "log" gets one line for each change.
const fakeRelease = `#!/bin/sh
case "$1 $2" in
"api --paginate") [ ! -e "$FAKE/offline" ] || exit 1; [ ! -e "$FAKE/state" ] || cat "$FAKE/state"; exit;;
"release create") echo "create $*" >>"$FAKE/log"; echo true >"$FAKE/state";;
"release upload") echo "upload" >>"$FAKE/log";;
"release edit") echo "$*" | grep -q -- --draft=false || exit 9; echo "publish" >>"$FAKE/log"; echo false >"$FAKE/state"; exit;;
"release download") cat "$FAKE/assets/checksums.txt"; exit;;
"api repos/acme/homebrew-tap/contents/Casks/aimd.rb") [ "$GH_TOKEN" = tap ] || exit 8; cat "$FAKE/cask"; exit;;
"api --silent") [ "$GH_TOKEN" = tap ] || exit 8; echo "cask" >>"$FAKE/log"; exit;;
*) echo "unexpected: $*" >&2; exit 7;;
esac
[ ! -e "$FAKE/broken" ] || exit 1
for f; do case "$f" in *.deb|*.gz|*.txt) cp "$f" "$FAKE/assets/";; esac; done
`

func TestPublish(t *testing.T) {
	script, err := filepath.Abs("publish.sh")
	if err != nil {
		t.Fatal(err)
	}
	write := func(t *testing.T, path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		tag    string
		before func(t *testing.T, fake, dist string)
		want   string // the changes
		fails  bool
	}{
		{name: "new", tag: "v1.0.0", want: "create publish cask"},
		{name: "pre-release", tag: "v1.0.0-alpha.1", want: "create publish cask"},
		{name: "draft left by a failed run", tag: "v1.0.0", want: "upload publish cask",
			before: func(t *testing.T, fake, _ string) { write(t, fake+"/state", "true\n") }},
		{name: "public, without the cask", tag: "v1.0.0", want: "cask",
			before: func(t *testing.T, fake, dist string) {
				write(t, fake+"/state", "false\n")
				b, err := os.ReadFile(dist + "/checksums.txt")
				if err != nil {
					t.Fatal(err)
				}
				write(t, fake+"/assets/checksums.txt", string(b))
			}},
		{name: "all done already", tag: "v1.0.0", want: "",
			before: func(t *testing.T, fake, dist string) {
				write(t, fake+"/state", "false\n")
				b, err := os.ReadFile(dist + "/checksums.txt")
				if err != nil {
					t.Fatal(err)
				}
				write(t, fake+"/assets/checksums.txt", string(b))
				id, err := exec.Command("git", "hash-object", dist+"/homebrew/Casks/aimd.rb").Output()
				if err != nil {
					t.Fatal(err)
				}
				write(t, fake+"/cask", string(id))
			}},
		{name: "public, with other files", tag: "v1.0.0", fails: true,
			before: func(t *testing.T, fake, _ string) {
				write(t, fake+"/state", "false\n")
				write(t, fake+"/assets/checksums.txt", "other")
			}},
		{name: "upload fails", tag: "v1.0.0", want: "create", fails: true,
			before: func(t *testing.T, fake, _ string) { write(t, fake+"/broken", "") }},
		{name: "no connection", tag: "v1.0.0", fails: true,
			before: func(t *testing.T, fake, _ string) { write(t, fake+"/offline", "") }},
		{name: "changed package", tag: "v1.0.0", fails: true,
			before: func(t *testing.T, _, dist string) { write(t, dist+"/a.deb", "other") }},
		{name: "package without a checksum", tag: "v1.0.0", fails: true,
			before: func(t *testing.T, _, dist string) { write(t, dist+"/b.deb", "new") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, dist := t.TempDir(), t.TempDir()
			write(t, fake+"/bin/gh", fakeRelease)
			write(t, fake+"/cask", "0000\n")
			write(t, fake+"/assets/.keep", "")
			sums := ""
			for _, name := range []string{"a.deb", "a.tar.gz"} {
				write(t, dist+"/"+name, name)
				sums += fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(name)), name)
			}
			write(t, dist+"/checksums.txt", sums)
			write(t, dist+"/CHANGELOG.md", "## Changelog\n")
			write(t, dist+"/homebrew/Casks/aimd.rb", "cask\n")
			if tc.before != nil {
				tc.before(t, fake, dist)
			}
			cmd := exec.Command("sh", script, tc.tag, dist)
			cmd.Env = append(os.Environ(), "FAKE="+fake, "PATH="+fake+"/bin:"+os.Getenv("PATH"),
				"GITHUB_REPOSITORY=acme/aimd", "GH_TOKEN=repo", "HOMEBREW_TAP_TOKEN=tap")
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.fails {
				t.Errorf("publish.sh: %v\n%s", err, out)
			}
			b, _ := os.ReadFile(fake + "/log")
			log := strings.TrimSpace(string(b))
			var steps []string
			for line := range strings.Lines(log) {
				steps = append(steps, strings.Fields(line)[0])
			}
			if got := strings.Join(steps, " "); got != tc.want {
				t.Errorf("steps = %q, want %q\n%s", got, tc.want, out)
			}
			if strings.HasPrefix(log, "create") {
				line, _, _ := strings.Cut(log, "\n")
				if pre := strings.Contains(line, "--prerelease "); pre != strings.Contains(tc.tag, "-") || !strings.Contains(line, "--draft") {
					t.Errorf("created with %q", line)
				}
			}
			if strings.Contains(tc.want, "publish") {
				for _, name := range []string{"a.deb", "a.tar.gz", "checksums.txt"} {
					if _, err := os.Stat(fake + "/assets/" + name); err != nil {
						t.Errorf("not uploaded: %v", err)
					}
				}
			}
		})
	}
}

// An update must replace the version that is installed.
func TestInstallReplacesAnRPM(t *testing.T) {
	script, err := filepath.Abs("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "log")
	// Only these, because the script prefers dpkg where there is one.
	for _, name := range []string{"sh", "mktemp", "rm", "awk", "cut", "sha256sum", "shasum", "perl", "cat"} {
		if path, err := exec.LookPath(name); err == nil {
			if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("package\n")))
	for name, text := range map[string]string{
		"uname": "echo x86_64", "id": "echo 0", "rpm": `echo "$1 $2 $3" >` + log,
		"curl": `while [ "$1" != -o ]; do shift; done
case "$2" in *checksums.txt) echo "` + sum + `  aimd_1.0.0_linux_amd64.rpm";; *) echo package;; esac >"$2"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+text+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", script)
	cmd.Env = []string{"PATH=" + bin, "VERSION=1.0.0", "TMPDIR=" + t.TempDir()}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(log); err != nil || string(b) != "-U --oldpackage --replacepkgs\n" {
		t.Errorf("rpm got %q, %v", b, err)
	}
}
