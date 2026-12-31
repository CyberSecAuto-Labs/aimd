// Package history keeps saved files as Git commits in the private store. The
// commit is the save: everything else in the store can be rebuilt from it.
package history

import (
	"crypto/sha1" //nolint:gosec // git's own object format, not a security measure
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Errors that callers explain or act on.
var (
	ErrNoStore       = errors.New("there is no aimd store here yet")
	ErrOldFormat     = errors.New("this store was written by an older version of aimd; start fresh with a new, empty private repository")
	ErrOtherAddress  = errors.New("the store already belongs to another address")
	ErrUnfinishedGit = errors.New("the store has an unfinished git operation; finish or abort it there first")
	ErrNotOnMain     = errors.New("the store is not on its main branch")
	ErrNothingSaved  = errors.New("nothing is saved for this project")
)

const (
	format     = 1
	mainRef    = "refs/heads/main"
	remoteRefs = "refs/aimd/remote/"
	remoteMain = remoteRefs + "main"
	projects   = "projects/"
	infoName   = "project.json"
	filesName  = "files/"
	// oldRegistry is in every commit of the versions that used symlinks. Those
	// also wrote format 1, so the number cannot tell the two apart.
	oldRegistry = ".aimd/registry.json"
	// rawBytes switches off every conversion git could apply to a readable copy
	// because of a saved .gitattributes. This file has the last word.
	rawBytes = "* -text -eol -ident -filter -working-tree-encoding\n"
)

// CommitID names a commit in the store.
type CommitID string

// BlobID names the content of a file in the store.
type BlobID string

// File is one saved file.
type File struct {
	Blob BlobID
	Exec bool
}

// Tree is the saved files of a project, by path inside the project with "/".
type Tree map[string]File

// Tracked is a file or folder the user asked aimd to save.
type Tracked struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir,omitempty"`
}

// Info describes a project in the store.
type Info struct {
	Format    int       `json:"format"`
	Key       string    `json:"-"` // the name of its folder
	Name      string    `json:"name"`
	RemoteURL string    `json:"remoteUrl,omitempty"`
	Tracked   []Tracked `json:"tracked"`
	Except    []string  `json:"except,omitempty"` // no longer saved, inside a tracked folder
}

// Store is the private repository on this machine.
type Store struct {
	// Quiet makes transfers fail instead of asking for a password.
	Quiet bool

	dir     string
	address string
	sha256  bool
	problem string
	known   map[BlobID]bool // blobs certainly in the store

	beforeMove func() // for tests
}

// Init creates the store at dir for the private repository at address, with the
// history the repository already has. A store that exists is opened. If anything
// fails, dir is left as it was.
func Init(dir, address string) (_ *Store, err error) {
	if address == "" || strings.HasPrefix(address, "-") {
		return nil, fmt.Errorf("%q is not a repository address", address)
	}
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		return Open(dir, address)
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return nil, fmt.Errorf("%s already contains other files", dir)
	}

	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("creating %s: %w", parent, err)
	}
	// Mode 0700. Built aside, so that a failure leaves no half-made store.
	tmp, err := os.MkdirTemp(parent, "."+filepath.Base(dir)+"-new-*")
	if err != nil {
		return nil, fmt.Errorf("creating the store: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tmp)
		}
	}()

	s := &Store{dir: tmp, address: address, known: map[BlobID]bool{}}
	if err := s.create(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return nil, fmt.Errorf("putting the store in place: %w", err)
	}
	s.dir = dir
	return s, nil
}

func (s *Store) create() error {
	// The remote decides the object format, and an unreachable one must not be
	// mistaken for an empty one.
	out, err := command{dir: s.dir, args: []string{"ls-remote", "--heads", "--", s.address}, limit: networkTimeout}.run()
	if err != nil {
		return fmt.Errorf("reaching your private repository: %w", err)
	}
	objects, hasMain := "sha1", false
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		id, ref, _ := strings.Cut(l, "\t")
		if len(id) == sha256.Size*2 {
			objects = "sha256"
		}
		hasMain = hasMain || ref == mainRef
	}
	if len(out) > 0 && !hasMain {
		return errors.New("your private repository has branches but no main branch; use a new, empty one")
	}

	if _, err := s.git("init", "-q", "-b", "main", "--template=", "--object-format="+objects); err != nil {
		return err
	}
	attributes := filepath.Join(s.dir, ".git", "info", "attributes")
	if err := os.MkdirAll(filepath.Dir(attributes), 0o700); err != nil {
		return fmt.Errorf("creating the store: %w", err)
	}
	if err := os.WriteFile(attributes, []byte(rawBytes), 0o600); err != nil {
		return fmt.Errorf("creating the store: %w", err)
	}
	if _, err := s.git("config", "remote.origin.url", s.address); err != nil {
		return err
	}
	s.sha256 = objects == "sha256"
	if !hasMain {
		return nil
	}
	if err := s.fetch(); err != nil {
		return fmt.Errorf("reading your private repository: %w", err)
	}
	tip, err := s.remoteTip()
	if err != nil {
		return err
	}
	if err := s.refuseOld(tip); err != nil {
		return err
	}
	if err := s.moveBranch(tip, ""); err != nil {
		return err
	}
	return s.RefreshCopies()
}

// Open opens the store at dir, which must belong to address.
func Open(dir, address string) (*Store, error) {
	if fi, err := os.Stat(filepath.Join(dir, ".git")); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("%s: %w", dir, ErrNoStore)
	}
	s := &Store{dir: dir, address: address, known: map[BlobID]bool{}}
	recorded, err := s.line("config", "--local", "--get", "remote.origin.url")
	if err != nil && !exitedWith(err, 1) {
		return nil, err
	}
	if recorded != address {
		return nil, fmt.Errorf("%s: %w", dir, ErrOtherAddress)
	}
	objects, err := s.line("rev-parse", "--show-object-format")
	if err != nil {
		return nil, err
	}
	s.sha256 = objects == "sha256"
	if err := s.Check(); err != nil {
		return nil, err
	}
	return s, nil
}

// Check returns an error if the store is not in a state to save into: an
// unfinished git operation, another branch, or the format of an older aimd.
func (s *Store) Check() error {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-merge", "rebase-apply", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(s.dir, ".git", name)); err == nil {
			return ErrUnfinishedGit
		}
	}
	branch, err := s.line("symbolic-ref", "-q", "HEAD")
	if err != nil && !exitedWith(err, 1) {
		return err
	}
	if branch != mainRef {
		return ErrNotOnMain
	}
	head, err := s.Head()
	if err != nil {
		return err
	}
	tip, err := s.remoteTip()
	if err != nil {
		return err
	}
	return errors.Join(s.refuseOld(head), s.refuseOld(tip))
}

func (s *Store) refuseOld(at CommitID) error {
	if at == "" {
		return nil
	}
	out, err := s.git("ls-tree", "-z", string(at), "--", oldRegistry)
	if err != nil {
		return err
	}
	if len(out) > 0 {
		return ErrOldFormat
	}
	return nil
}

// Head returns the last save, or "" when there is none.
func (s *Store) Head() (CommitID, error) { return s.ref(mainRef) }

// remoteTip returns the remote's last save as of the last fetch, or "".
func (s *Store) remoteTip() (CommitID, error) { return s.ref(remoteMain) }

func (s *Store) ref(name string) (CommitID, error) {
	id, err := s.line("rev-parse", "--verify", "--quiet", name+"^{commit}")
	if exitedWith(err, 1) {
		return "", nil
	}
	return CommitID(id), err
}

var shortID = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

// Resolve returns the save that short, the start of a version id, stands for.
func (s *Store) Resolve(short string) (CommitID, error) {
	unknown := fmt.Errorf("there is no saved version %q", short)
	if !shortID.MatchString(short) {
		return "", unknown
	}
	id, err := s.line("rev-parse", "--verify", "--quiet", short+"^{commit}")
	if err != nil {
		return "", unknown
	}
	if ok, err := s.isAncestor(CommitID(id), mainRef); err != nil || !ok {
		return "", errors.Join(unknown, err)
	}
	return CommitID(id), nil
}

func (s *Store) isAncestor(a CommitID, b string) (bool, error) {
	_, err := s.git("merge-base", "--is-ancestor", string(a), b)
	if exitedWith(err, 1) {
		return false, nil
	}
	return err == nil, err
}

// entry is a file in a commit, as git lists it.
type entry struct{ mode, id string }

const (
	modeFile = "100644"
	modeExec = "100755"
)

// entries lists every file in the store at a commit, or those below prefix.
func (s *Store) entries(at CommitID, prefix string) (map[string]entry, error) {
	found := map[string]entry{}
	if at == "" {
		return found, nil
	}
	args := []string{"--literal-pathspecs", "ls-tree", "-r", "-z", "--full-tree", string(at)}
	if prefix != "" {
		args = append(args, "--", prefix)
	}
	out, err := s.git(args...)
	if err != nil {
		return nil, err
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, path, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			return nil, fmt.Errorf("unexpected entry in the store: %q", rec)
		}
		found[path] = entry{mode: f[0], id: f[2]}
	}
	return found, nil
}

// Load returns what was saved for a project at a commit.
func (s *Store) Load(at CommitID, key string) (Info, Tree, error) {
	if err := checkKey(key); err != nil {
		return Info{}, nil, fmt.Errorf("project key %q: %w", key, err)
	}
	root := projects + key + "/"
	found, err := s.entries(at, root)
	if err != nil {
		return Info{}, nil, err
	}
	e, ok := found[root+infoName]
	if !ok {
		return Info{}, nil, ErrNothingSaved
	}
	data, err := s.ReadBlob(BlobID(e.id))
	if err != nil {
		return Info{}, nil, err
	}
	info, err := parseInfo(data)
	if err != nil {
		return Info{}, nil, fmt.Errorf("project %s in the store: %w", key, err)
	}
	info.Key = key

	tree := Tree{}
	for p, e := range found {
		rel, ok := strings.CutPrefix(p, root+filesName)
		if !ok {
			continue
		}
		if e.mode != modeFile && e.mode != modeExec {
			return Info{}, nil, fmt.Errorf("project %s in the store: %q is not an ordinary file", key, rel)
		}
		if err := CheckPath(rel); err != nil {
			return Info{}, nil, fmt.Errorf("project %s in the store: %q: %w", key, rel, err)
		}
		tree[rel] = File{Blob: BlobID(e.id), Exec: e.mode == modeExec}
		s.known[BlobID(e.id)] = true
	}
	return info, tree, nil
}

func parseInfo(data []byte) (Info, error) {
	var info Info
	if err := json.Unmarshal(data, &info); err != nil {
		return Info{}, fmt.Errorf("reading its description: %w", err)
	}
	if info.Format > format {
		return Info{}, errors.New("it was saved by a newer version of aimd; upgrade aimd")
	}
	if info.Format < format {
		return Info{}, errors.New("its description has no valid format number")
	}
	return info, checkInfo(info)
}

// checkInfo refuses paths that lead out of the project: the store can be changed
// from elsewhere, and these paths decide what is read and written here.
func checkInfo(info Info) error {
	for _, t := range info.Tracked {
		if err := CheckPath(t.Path); err != nil {
			return fmt.Errorf("tracked path %q: %w", t.Path, err)
		}
	}
	for _, p := range info.Except {
		if err := CheckPath(p); err != nil {
			return fmt.Errorf("path %q: %w", p, err)
		}
	}
	return nil
}

// Keys lists the projects saved at a commit.
func (s *Store) Keys(at CommitID) ([]string, error) {
	trees, err := s.projectTrees(at)
	if err != nil {
		return nil, err
	}
	return sortedKeys(trees), nil
}

// projectTrees returns the id of each project's folder at a commit.
func (s *Store) projectTrees(at CommitID) (map[string]string, error) {
	trees := map[string]string{}
	if at == "" {
		return trees, nil
	}
	out, err := s.git("ls-tree", "-z", "--full-tree", string(at), "--", projects)
	if err != nil {
		return nil, err
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		meta, path, ok := strings.Cut(rec, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 && f[1] == "tree" {
			trees[strings.TrimPrefix(path, projects)] = f[2]
		}
	}
	return trees, nil
}

// blobID computes git's name for content.
func (s *Store) blobID(b []byte) BlobID {
	header := fmt.Sprintf("blob %d\x00", len(b))
	if s.sha256 {
		h := sha256.New()
		h.Write([]byte(header))
		h.Write(b)
		return BlobID(hex.EncodeToString(h.Sum(nil)))
	}
	h := sha1.New() //nolint:gosec // git's own object format
	h.Write([]byte(header))
	h.Write(b)
	return BlobID(hex.EncodeToString(h.Sum(nil)))
}

// WriteBlob stores content exactly as given, without saving it yet.
func (s *Store) WriteBlob(b []byte) (BlobID, error) {
	want := s.blobID(b)
	if s.known[want] {
		return want, nil
	}
	out, err := command{dir: s.dir, args: []string{"hash-object", "-w", "--no-filters", "--stdin"}, in: b}.run()
	if err != nil {
		return "", err
	}
	if got := BlobID(strings.TrimSpace(string(out))); got != want {
		return "", fmt.Errorf("git stored %s instead of %s", got, want)
	}
	s.known[want] = true
	return want, nil
}

// ReadBlob returns stored content.
func (s *Store) ReadBlob(id BlobID) ([]byte, error) {
	return s.git("cat-file", "blob", string(id))
}
