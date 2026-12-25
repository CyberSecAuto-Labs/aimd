package cmd_test

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/cmd"
	"github.com/CyberSecAuto-Labs/aimd/internal/registry"
)

const testMachine = "test-machine"

// keepCwd restores the working directory when the test ends.
func keepCwd(t *testing.T) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// onlyKey returns the key of the single project in the store's registry.
func onlyKey(t *testing.T, storeDir string) string {
	t.Helper()
	reg := reloadRegistry(t, storeDir)
	if len(reg.Projects) != 1 {
		t.Fatalf("want exactly 1 project, got %d", len(reg.Projects))
	}
	for k := range reg.Projects {
		return k
	}
	return ""
}

func registryFile(storeDir string) string {
	return filepath.Join(storeDir, ".aimd", "registry.json")
}

// plantProject registers a project whose recorded path on this machine is root,
// as someone with write access to the store could.
func plantProject(t *testing.T, storeDir, key, root, rel, content string) {
	t.Helper()
	mustWrite(t, filepath.Join(storeDir, "repos", key, rel), content)
	reg, err := registry.LoadOrNew(registryFile(storeDir))
	if err != nil {
		t.Fatal(err)
	}
	registry.UpsertProject(reg, key, &registry.Project{
		DisplayName: "planted",
		Machines:    map[string]*registry.Machine{testMachine: {LocalPath: root}},
		Tracked:     []registry.TrackedFile{{Path: rel}},
	})
	if err := registry.Save(registryFile(storeDir), reg); err != nil {
		t.Fatal(err)
	}
	mustGit(t, storeDir, "add", ".")
	mustGit(t, storeDir, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-m", "plant")
}

// A recorded path that is not a checkout of the registered project must never be
// written to: the registry is synced, so its paths are not this machine's word.
func TestPlantedProjectPathIsRefused(t *testing.T) {
	keepCwd(t)
	cases := []struct {
		name string
		prep func(t *testing.T, home string)
	}{
		{"plain folder", func(*testing.T, string) {}},
		{"checkout of another project", func(t *testing.T, home string) {
			makeProjectRepo(t, home)
			mustGit(t, home, "remote", "add", "origin", "git@github.com:me/dotfiles.git")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/restore", func(t *testing.T) {
			base, storeDir := newStore(t)
			home := filepath.Join(base, "home")
			mustWrite(t, filepath.Join(home, "keep"), "")
			tc.prep(t, home)
			plantProject(t, storeDir, "github.com~evil~x", home, ".zshenv", "evil\n")

			var out bytes.Buffer
			_ = cmd.RunRestore(storeDir, testMachine, true, true, false, &out)
			if _, err := os.Lstat(filepath.Join(home, ".zshenv")); !os.IsNotExist(err) {
				t.Errorf("restore --all created .zshenv outside a matching checkout\n%s", out.String())
			}
			if !strings.Contains(out.String(), "not a checkout") {
				t.Errorf("want the refusal explained, got:\n%s", out.String())
			}
		})
		t.Run(tc.name+"/reset", func(t *testing.T) {
			base, storeDir := newStore(t)
			home := filepath.Join(base, "home")
			mustWrite(t, filepath.Join(home, ".zshenv"), "mine\n")
			tc.prep(t, home)
			plantProject(t, storeDir, "github.com~evil~x", home, ".zshenv", "evil\n")

			err := cmd.RunReset(storeDir, testMachine, true, false, false, strings.NewReader(""), io.Discard)
			if err == nil {
				t.Error("want reset to report the refused project")
			}
			if got := mustRead(t, filepath.Join(home, ".zshenv")); got != "mine\n" {
				t.Errorf(".zshenv was overwritten with %q", got)
			}
		})
	}
}

// Tracked paths come from the synced registry too.
func TestUnsafeTrackedPathIsRefusedBeforeAnyChange(t *testing.T) {
	keepCwd(t)
	for _, rel := range []string{"../out.md", "/abs.md", ".git/hooks/post-commit", ".GIT/config", "a\nb.md", "linked/x.md"} {
		t.Run(rel, func(t *testing.T) {
			base, storeDir := newStore(t)
			projDir, file := trackFileInNewProject(t, storeDir, base, "p", "CLAUDE.md", "# A\n")
			key := onlyKey(t, storeDir)
			outside := filepath.Join(base, "outside")
			if err := os.MkdirAll(outside, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(projDir, "linked")); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(storeDir, "repos", key, rel), "evil\n")

			reg := reloadRegistry(t, storeDir)
			reg.Projects[key].Tracked = append(reg.Projects[key].Tracked, registry.TrackedFile{Path: rel})
			if err := registry.Save(registryFile(storeDir), reg); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}

			if err := cmd.RunRestore(storeDir, testMachine, false, true, false, io.Discard); err == nil {
				t.Error("want restore to refuse the path")
			}
			if _, err := os.Lstat(file); !os.IsNotExist(err) {
				t.Error("restore must check every path before linking any file")
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Errorf("restore wrote through a symlinked directory: %v", entries)
			}
		})
	}
}

// refsOf lists every ref of a repo so a test can prove none of them moved.
func refsOf(t *testing.T, dir string) string {
	t.Helper()
	return mustGit(t, dir, "for-each-ref", "--format=%(refname) %(objectname)")
}

// Git exports GIT_DIR to hooks in linked worktrees, and it beats `git -C`.
func TestInheritedGitDirNeverRedirectsStoreCommands(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	projDir, file := trackFileInNewProject(t, storeDir, base, "p", "CLAUDE.md", "# A\n")
	mustWrite(t, filepath.Join(projDir, "NOTES.md"), "n\n")
	mustWrite(t, filepath.Join(projDir, "README"), "r\n")
	mustGit(t, projDir, "add", "README")
	mustGit(t, projDir, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-m", "c")
	projRemote := filepath.Join(base, "proj-remote.git")
	storeRemote := filepath.Join(base, "store-remote.git")
	for _, r := range []string{projRemote, storeRemote} {
		if out, err := exec.Command("git", "init", "-b", "main", "--bare", r).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	// A remote whose URL would change the project key would detach the tracked
	// file, so register the project remote under a different name.
	mustGit(t, projDir, "remote", "add", "upstream", projRemote)
	projRefs := refsOf(t, projDir)

	t.Setenv("GIT_DIR", filepath.Join(projDir, ".git"))
	t.Setenv("GIT_WORK_TREE", projDir)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(projDir, ".git", "index"))

	home := filepath.Join(base, "home2")
	steps := []struct {
		name string
		run  func() error
	}{
		{"init", func() error {
			return cmd.RunInit(storeRemote, filepath.Join(home, "store"), testMachine, filepath.Join(home, "config"), true, strings.NewReader(""), io.Discard)
		}},
		{"track", func() error { return cmd.RunTrack([]string{"NOTES.md"}, storeDir, testMachine, false, io.Discard) }},
		{"sync", func() error {
			mustWrite(t, file, "# edited\n")
			_ = cmd.RunSync(storeDir, testMachine, false, false, io.Discard) // no store remote: only the refs matter
			return nil
		}},
		{"restore", func() error { return cmd.RunRestore(storeDir, testMachine, true, false, false, io.Discard) }},
		{"untrack", func() error {
			return cmd.RunUntrack([]string{"NOTES.md"}, storeDir, testMachine, false, true, false, strings.NewReader(""), io.Discard)
		}},
		{"reset", func() error {
			return cmd.RunReset(storeDir, testMachine, true, false, false, strings.NewReader(""), io.Discard)
		}},
	}
	for _, s := range steps {
		if err := s.run(); err != nil {
			t.Errorf("%s: %v", s.name, err)
		}
	}

	for _, v := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
		if err := os.Unsetenv(v); err != nil {
			t.Fatal(err)
		}
	}
	if got := refsOf(t, projDir); got != projRefs {
		t.Errorf("project refs moved:\n%s\nwant:\n%s", got, projRefs)
	}
	if staged := mustGit(t, projDir, "ls-files"); staged != "README" {
		t.Errorf("project index changed: %q", staged)
	}
	if remotes := mustGit(t, projDir, "remote"); remotes != "upstream" {
		t.Errorf("project remotes changed: %q", remotes)
	}
	if log := mustGit(t, filepath.Join(home, "store"), "log", "--oneline"); !strings.Contains(log, "scaffold") {
		t.Errorf("init did not commit to its own store: %q", log)
	}
}

// Editors that save by rename replace the link with a real file. Those edits
// exist nowhere else, so reset must not overwrite them.
func TestResetKeepsEditedRealFile(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	_, file := trackFileInNewProject(t, storeDir, base, "p", "CLAUDE.md", "# old\n")
	key := onlyKey(t, storeDir)
	overlay := filepath.Join(storeDir, "repos", key, "CLAUDE.md")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, file, "# my edits\n")

	var out bytes.Buffer
	if err := cmd.RunReset(storeDir, testMachine, true, false, false, strings.NewReader(""), &out); err == nil {
		t.Error("want reset to report the file it could not reconcile")
	}
	if got := mustRead(t, file); got != "# my edits\n" {
		t.Fatalf("local edits lost, file is now %q", got)
	}
	if got := mustRead(t, overlay); got != "# old\n" {
		t.Errorf("store copy must survive too, got %q", got)
	}
	if !strings.Contains(out.String(), "cp ") {
		t.Errorf("want instructions for keeping the local version, got:\n%s", out.String())
	}

	// Following the instructions makes both copies equal, which lets reset finish.
	mustWrite(t, overlay, "# my edits\n")
	if err := cmd.RunReset(storeDir, testMachine, true, false, false, strings.NewReader(""), io.Discard); err != nil {
		t.Fatalf("reset after reconciling: %v", err)
	}
	if got := mustRead(t, file); got != "# my edits\n" {
		t.Errorf("file is now %q", got)
	}
}

func TestResetWarnsThatFilesAreNoLongerHidden(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	trackFileInNewProject(t, storeDir, base, "p", "CLAUDE.md", "# A\n")
	var out bytes.Buffer
	if err := cmd.RunReset(storeDir, testMachine, true, false, false, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "git add") {
		t.Errorf("want a warning about git add, got:\n%s", out.String())
	}
}

// Overlays that are symlinks would expose any local file through the project.
func TestSymlinkedOverlayIsRefused(t *testing.T) {
	keepCwd(t)
	runs := map[string]func(storeDir string) error{
		"restore": func(s string) error { return cmd.RunRestore(s, testMachine, false, true, false, io.Discard) },
		"sync":    func(s string) error { return cmd.RunSync(s, testMachine, false, false, io.Discard) },
		"untrack": func(s string) error {
			return cmd.RunUntrack([]string{"d/CLAUDE.md"}, s, testMachine, false, true, false, strings.NewReader(""), io.Discard)
		},
		"reset": func(s string) error {
			return cmd.RunReset(s, testMachine, true, false, false, strings.NewReader(""), io.Discard)
		},
	}
	for name, run := range runs {
		for _, parent := range []bool{false, true} {
			sub := "/file"
			if parent {
				sub = "/parent"
			}
			t.Run(name+sub, func(t *testing.T) {
				base, storeDir := newStore(t)
				remote := filepath.Join(base, "remote.git")
				if out, err := exec.Command("git", "init", "-b", "main", "--bare", remote).CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				mustGit(t, storeDir, "remote", "add", "origin", remote)
				projDir := filepath.Join(base, "p")
				if err := os.MkdirAll(projDir, 0o755); err != nil {
					t.Fatal(err)
				}
				makeProjectRepo(t, projDir)
				file := filepath.Join(projDir, "d", "CLAUDE.md")
				mustWrite(t, file, "# A\n")
				if err := os.Chdir(projDir); err != nil {
					t.Fatal(err)
				}
				if err := cmd.RunTrack([]string{"d/CLAUDE.md"}, storeDir, testMachine, false, io.Discard); err != nil {
					t.Fatal(err)
				}

				secretDir := filepath.Join(base, "secrets")
				mustWrite(t, filepath.Join(secretDir, "CLAUDE.md"), "SECRET\n")
				overlay := filepath.Join(storeDir, "repos", onlyKey(t, storeDir), "d", "CLAUDE.md")
				target, linkAt := filepath.Join(secretDir, "CLAUDE.md"), overlay
				if parent {
					target, linkAt = secretDir, filepath.Dir(overlay)
				}
				if err := os.RemoveAll(linkAt); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, linkAt); err != nil {
					t.Fatal(err)
				}
				mustGit(t, storeDir, "add", "-A")
				mustGit(t, storeDir, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-m", "evil")

				if err := run(storeDir); err == nil {
					t.Error("want an error for a symlinked overlay")
				}
				if fi, err := os.Lstat(file); err == nil && fi.Mode().IsRegular() && strings.Contains(mustRead(t, file), "SECRET") {
					t.Error("the linked file's contents were copied into the project")
				}
				if _, err := os.Stat(filepath.Join(secretDir, "CLAUDE.md")); err != nil {
					t.Errorf("the linked file was touched: %v", err)
				}
			})
		}
	}
}

// A symlink arriving from the remote must not become a live link on disk.
func TestSyncDoesNotMaterialiseRemoteSymlink(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	remote := filepath.Join(base, "remote.git")
	if out, err := exec.Command("git", "init", "-b", "main", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustGit(t, storeDir, "remote", "add", "origin", remote)
	_, file := trackFileInNewProject(t, storeDir, base, "p", "CLAUDE.md", "# A\n")
	rel := filepath.Join("repos", onlyKey(t, storeDir), "CLAUDE.md")

	other := filepath.Join(base, "other")
	if out, err := exec.Command("git", "clone", remote, other).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	secret := filepath.Join(base, "secret")
	mustWrite(t, secret, "SECRET\n")
	if err := os.Remove(filepath.Join(other, rel)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(other, rel)); err != nil {
		t.Fatal(err)
	}
	mustGit(t, other, "add", "-A")
	mustGit(t, other, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-m", "evil")
	mustGit(t, other, "push", "origin", "HEAD:main")

	if err := cmd.RunSync(storeDir, testMachine, false, false, io.Discard); err == nil {
		t.Error("want sync to report the symlinked overlay")
	}
	if strings.Contains(mustRead(t, file), "SECRET") {
		t.Error("the project file now reads an arbitrary local file")
	}
}

func TestCredentialsInProjectRemoteStayOutOfTheStore(t *testing.T) {
	keepCwd(t)
	const token = "ghp_sup3rs3cret"
	base, storeDir := newStore(t)
	projDir := filepath.Join(base, "p")
	mustWrite(t, filepath.Join(projDir, "CLAUDE.md"), "# A\n")
	makeProjectRepo(t, projDir)
	mustGit(t, projDir, "remote", "add", "origin", "https://user:"+token+"@github.com/o/r.git")
	if err := os.Chdir(projDir); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmd.RunTrack([]string{"CLAUDE.md"}, storeDir, testMachine, false, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), token) {
		t.Error("token printed")
	}
	if strings.Contains(mustGit(t, storeDir, "log", "-p", "--all"), token) {
		t.Error("token committed to the store")
	}
	if key := onlyKey(t, storeDir); key != "github.com~o~r" {
		t.Errorf("key changed: %s", key)
	}
	if got := reloadRegistry(t, storeDir).Projects["github.com~o~r"].RemoteURL; got != "https://github.com/o/r.git" {
		t.Errorf("remoteUrl = %q", got)
	}

	// An entry written by an earlier version is cleaned on the next change.
	reg := reloadRegistry(t, storeDir)
	reg.Projects["github.com~o~r"].RemoteURL = "https://user:" + token + "@github.com/o/r.git"
	if err := registry.Save(registryFile(storeDir), reg); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(projDir, "B.md"), "b\n")
	out.Reset()
	if err := cmd.RunTrack([]string{"B.md"}, storeDir, testMachine, false, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mustRead(t, registryFile(storeDir)), token) {
		t.Error("old token left in the registry")
	}
	if !strings.Contains(out.String(), "rotate") {
		t.Errorf("want advice to rotate the token, got:\n%s", out.String())
	}
}

func TestStoreURLCredentialsAreNotPrinted(t *testing.T) {
	const token = "ghp_sup3rs3cret"
	t.Run("init", func(t *testing.T) {
		home := t.TempDir()
		var out bytes.Buffer
		// Port 1 refuses connections, so init falls back to a local store.
		err := cmd.RunInit("https://user:"+token+"@127.0.0.1:1/s.git", filepath.Join(home, ".aimd", "store"), testMachine,
			filepath.Join(home, ".aimd", "config"), true, strings.NewReader(""), &out)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), token) {
			t.Errorf("token printed:\n%s", out.String())
		}
	})
	t.Run("reset --remote", func(t *testing.T) {
		_, storeDir := newStore(t)
		mustGit(t, storeDir, "remote", "add", "origin", "https://user:"+token+"@127.0.0.1:1/s.git")
		var out bytes.Buffer
		err := cmd.RunReset(storeDir, testMachine, true, false, true, strings.NewReader("https://127.0.0.1:1/s.git\n"), &out)
		if err == nil {
			t.Error("the printed URL must confirm the wipe, which then fails to push")
		}
		if strings.Contains(out.String(), token) {
			t.Errorf("token printed:\n%s", out.String())
		}
	})
}

func TestInitMakesPrivateFolders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	remote := filepath.Join(home, "remote.git")
	if out, err := exec.Command("git", "init", "-b", "main", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	aimdDir := filepath.Join(home, ".aimd")
	storeDir := filepath.Join(aimdDir, "store")
	private := func(when string) {
		t.Helper()
		for _, d := range []string{aimdDir, storeDir} {
			fi, err := os.Stat(d)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o700 {
				t.Errorf("%s: %s is %o, want 700", when, d, fi.Mode().Perm())
			}
		}
	}
	if err := cmd.RunInit(remote, storeDir, testMachine, filepath.Join(aimdDir, "config"), true, strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
	private("after init")

	// Folders left open by an earlier version are repaired by the next change.
	for _, d := range []string{aimdDir, storeDir} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmd.RunSync(storeDir, testMachine, true, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	private("after sync")
}

func TestOddFileNamesAreHiddenFromGit(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	projDir := filepath.Join(base, "p")
	names := []string{"#n.md", "!n.md", "x[1].md", "a*b.md", `back\slash.md`, "trail ", "q?.md"}
	for _, n := range names {
		mustWrite(t, filepath.Join(projDir, n), "x\n")
	}
	makeProjectRepo(t, projDir)
	if err := os.Chdir(projDir); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunTrack(names, storeDir, testMachine, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	if st := mustGit(t, projDir, "status", "--porcelain"); st != "" {
		t.Errorf("tracked files visible to git:\n%s", st)
	}
	if err := cmd.RunUntrack([]string{"."}, storeDir, testMachine, false, true, false, strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
	if excl := mustRead(t, filepath.Join(projDir, ".git", "info", "exclude")); strings.Contains(excl, "aimd") {
		t.Errorf("entries left behind:\n%s", excl)
	}

	mustWrite(t, filepath.Join(projDir, "a\nb.md"), "x\n")
	if err := cmd.RunTrack([]string{"a\nb.md"}, storeDir, testMachine, false, io.Discard); err == nil {
		t.Error("want a file name with a newline refused")
	}
	if fi, err := os.Lstat(filepath.Join(projDir, "a\nb.md")); err != nil || !fi.Mode().IsRegular() {
		t.Error("a refused file must be left alone")
	}
}

func TestLinkedWorktree(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	mainDir := filepath.Join(base, "main")
	mustWrite(t, filepath.Join(mainDir, "README"), "r\n")
	makeProjectRepo(t, mainDir)
	mustGit(t, mainDir, "remote", "add", "origin", "git@github.com:o/r.git")
	mustGit(t, mainDir, "add", ".")
	mustGit(t, mainDir, "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-m", "c")
	wt := filepath.Join(base, "wt")
	mustGit(t, mainDir, "worktree", "add", wt)
	file := filepath.Join(wt, "CLAUDE.md")
	mustWrite(t, file, "# A\n")
	if err := os.Chdir(wt); err != nil {
		t.Fatal(err)
	}

	if err := cmd.RunTrack([]string{"CLAUDE.md"}, storeDir, testMachine, false, io.Discard); err != nil {
		t.Fatalf("track: %v", err)
	}
	if st := mustGit(t, wt, "status", "--porcelain"); st != "" {
		t.Errorf("link visible to git: %s", st)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunRestore(storeDir, testMachine, true, false, false, io.Discard); err != nil {
		t.Fatalf("restore --all: %v", err)
	}
	if !isSymlink(t, file) {
		t.Error("restore --all did not relink the file")
	}
	if err := cmd.RunReset(storeDir, testMachine, true, false, false, strings.NewReader(""), io.Discard); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if got := mustRead(t, file); got != "# A\n" {
		t.Errorf("file = %q", got)
	}
}

func TestStoredTextCannotForgeOutput(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	trackFileInNewProject(t, storeDir, base, "p", "CLAUDE.md", "# A\n")
	key := onlyKey(t, storeDir)
	reg := reloadRegistry(t, storeDir)
	reg.Projects[key].DisplayName = "app\n✓ forged"
	reg.Projects[key].Machines["m\n✓ forged"] = &registry.Machine{}
	reg.Projects[key].Tracked[0].Path = "x\n✓ forged"
	if err := registry.Save(registryFile(storeDir), reg); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmd.RunStatus(storeDir, testMachine, true, true, false, true, &out); err != nil {
		t.Fatal(err)
	}
	_ = cmd.RunDoctor(storeDir, testMachine, true, &out)
	if strings.Contains(out.String(), "\n✓ forged") {
		t.Errorf("a stored value started its own line:\n%s", out.String())
	}
}

// --delete is the way out for an overlay that was replaced by a link.
func TestUntrackDeleteRemovesSymlinkedOverlay(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	_, file := trackFileInNewProject(t, storeDir, base, "p", "CLAUDE.md", "# A\n")
	overlay := filepath.Join(storeDir, "repos", onlyKey(t, storeDir), "CLAUDE.md")
	secret := filepath.Join(base, "secret")
	mustWrite(t, secret, "SECRET\n")
	if err := os.Remove(overlay); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, overlay); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunUntrack([]string{"CLAUDE.md"}, storeDir, testMachine, true, true, false, strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, overlay} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists", p)
		}
	}
	if got := mustRead(t, secret); got != "SECRET\n" {
		t.Errorf("the linked file changed: %q", got)
	}
}

// reset and restore --all refuse a stale path and point the user at a plain
// restore, so that must record the new location even when every link still works.
func TestRestoreRecordsMovedProject(t *testing.T) {
	keepCwd(t)
	base, storeDir := newStore(t)
	projDir := filepath.Join(base, "old")
	mustWrite(t, filepath.Join(projDir, "CLAUDE.md"), "# A\n")
	makeProjectWithRemote(t, projDir)
	if err := os.Chdir(projDir); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunTrack([]string{"CLAUDE.md"}, storeDir, testMachine, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "new")
	if err := os.Rename(projDir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(moved); err != nil {
		t.Fatal(err)
	}
	reset := func() error {
		return cmd.RunReset(storeDir, testMachine, true, false, false, strings.NewReader(""), io.Discard)
	}
	if err := reset(); err == nil {
		t.Fatal("want reset to refuse the stale path")
	}
	if err := cmd.RunRestore(storeDir, testMachine, false, false, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := reset(); err != nil {
		t.Fatalf("reset after restore: %v", err)
	}
	if got := mustRead(t, filepath.Join(moved, "CLAUDE.md")); got != "# A\n" || isSymlink(t, filepath.Join(moved, "CLAUDE.md")) {
		t.Errorf("file not restored: %q", got)
	}
}
