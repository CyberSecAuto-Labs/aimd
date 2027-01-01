// Package history keeps saved files as Git commits in the private store. The
// commit is the save: everything else in the store can be rebuilt from it.
package history

import (
	"bufio"
	"crypto/sha1" //nolint:gosec // git's own object format, not a security measure
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/CyberSecAuto-Labs/aimd/internal/redact"
)

// Errors that callers explain or act on.
var (
	ErrNoStore       = errors.New("there is no aimd store here yet")
	ErrOldFormat     = errors.New("this store was written by an older version of aimd; start fresh with a new, empty private repository")
	ErrForeign       = errors.New("this repository holds other files than aimd's, and may be one that others can read; use a new, empty private repository")
	ErrOtherAddress  = errors.New("the store already belongs to another address")
	ErrUnfinishedGit = errors.New("the store has an unfinished git operation; finish or abort it there first")
	ErrNotOnMain     = errors.New("the store is not on its main branch")
	ErrStoreChanged  = errors.New("the store was changed by something else meanwhile; try again")
	ErrNothingSaved  = errors.New("nothing is saved for this project")

	errNoInfo = errors.New("it has files but no " + infoName)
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

	mu    sync.Mutex      // guards known: a look at the store may run beside a save
	known map[BlobID]bool // blobs certainly in the store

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
	// Asked first, because an unreachable remote must not be mistaken for an empty one.
	out, err := command{dir: s.dir, args: []string{"ls-remote", "--heads", "--", s.address}, fresh: true, limit: networkTimeout}.run()
	if err != nil {
		return fmt.Errorf("reaching your private repository: %w", err)
	}
	hasMain := strings.Contains(string(out), "\t"+mainRef+"\n")
	if len(out) > 0 && !hasMain {
		return errors.New("your private repository has branches but no main branch; use a new, empty one")
	}

	// A clone also takes over the remote's object format, which an empty remote
	// does not show otherwise.
	clone := []string{"clone", "-q", "--no-checkout", "--no-tags", "--origin=origin", "--template=", "--", s.address, s.dir}
	if _, err := (command{dir: s.dir, args: clone, fresh: true, limit: networkTimeout}).run(); err != nil {
		return fmt.Errorf("copying your private repository: %w", err)
	}
	if _, err := s.git("config", "remote.origin.url", s.address); err != nil {
		return err
	}
	if _, err := s.git("symbolic-ref", "HEAD", mainRef); err != nil {
		return err
	}
	if err := s.readFormat(); err != nil {
		return err
	}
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
	if err := errors.Join(s.refuseOld(tip), s.refuseForeign(tip)); err != nil {
		return err
	}
	// The clone made the branch already, unless the remote's default is another one.
	head, err := s.Head()
	if err != nil {
		return err
	}
	if head != tip {
		if err := s.moveBranch(tip, head); err != nil {
			return err
		}
	}
	return s.RefreshCopies()
}

func (s *Store) readFormat() error {
	objects, err := s.line("rev-parse", "--show-object-format")
	s.sha256 = objects == "sha256"
	return err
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
	if err := s.readFormat(); err != nil {
		return nil, err
	}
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
	unmerged, err := s.git("ls-files", "--unmerged", "-z")
	if err != nil {
		return err
	}
	if len(unmerged) > 0 {
		return ErrUnfinishedGit
	}
	if err := s.checkAddress(); err != nil {
		return err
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

// checkAddress refuses settings of the store that make git use another address than
// the one it is given. The user's own settings for all repositories still apply:
// rewriting https to ssh there is common, and deliberate.
func (s *Store) checkAddress() error {
	out, err := s.git("config", "--includes", "--show-scope", "-z", "--name-only", "--list")
	if err != nil {
		return err
	}
	// Pairs of where a setting comes from and its name.
	fields := strings.Split(string(out), "\x00")
	for ; len(fields) >= 2; fields = fields[2:] {
		from, name := fields[0], fields[1]
		if from != "local" && from != "worktree" {
			continue
		}
		if strings.HasPrefix(name, "url.") || strings.HasPrefix(name, "remote."+s.address+".") {
			return fmt.Errorf("the store's git settings redirect its address (%s); remove that setting first", redact.Text(name))
		}
	}
	return nil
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

// refuseForeign refuses a repository that holds something, but no project of aimd.
func (s *Store) refuseForeign(at CommitID) error {
	found, err := s.entries(at, "")
	if err != nil || len(found) == 0 {
		return err
	}
	for p, e := range found {
		key, ok := strings.CutSuffix(strings.TrimPrefix(p, projects), "/"+infoName)
		if !ok || !strings.HasPrefix(p, projects) || strings.Contains(key, "/") {
			continue
		}
		data, err := s.ReadBlob(BlobID(e.id))
		if err != nil {
			return err
		}
		// Only whether aimd wrote it. Whether this version can read it is for later.
		var info Info
		if json.Unmarshal(data, &info) == nil && info.Format > 0 {
			return nil
		}
	}
	return ErrForeign
}

// BlobID returns the ID content has in the store, without saving it.
func (s *Store) BlobID(content []byte) BlobID { return s.blobID(content) }

// Address returns the address of the private repository.
func (s *Store) Address() string { return s.address }

// Dir returns the store's folder.
func (s *Store) Dir() string { return s.dir }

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
	head, err := s.Head()
	if err != nil || head == "" {
		return "", errors.Join(unknown, err)
	}
	// Compare with the saves themselves: git would also find a tag of that name.
	out, err := s.git("rev-list", string(head))
	if err != nil {
		return "", err
	}
	var match CommitID
	for _, id := range strings.Fields(string(out)) {
		if !strings.HasPrefix(id, short) {
			continue
		}
		if match != "" {
			return "", fmt.Errorf("%q stands for more than one saved version; use more characters", short)
		}
		match = CommitID(id)
	}
	if match == "" {
		return "", unknown
	}
	return match, nil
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
	if !ok && len(found) > 0 {
		return Info{}, nil, fmt.Errorf("project %s in the store: %w", key, errNoInfo)
	}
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
	}
	return info, tree, s.markPresent(tree)
}

// markPresent remembers which of a tree's blobs the store really has, so that
// WriteBlob can skip those.
func (s *Store) markPresent(tree Tree) error {
	var ids strings.Builder
	for _, f := range tree {
		ids.WriteString(string(f.Blob) + "\n")
	}
	out, err := command{dir: s.dir, args: []string{"cat-file", "--batch-check"}, in: []byte(ids.String())}.run()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[1] == "blob" {
			s.known[BlobID(f[0])] = true
		} else if len(f) > 0 {
			delete(s.known, BlobID(f[0]))
		}
	}
	return nil
}

// Sizes returns the sizes that the given contents have, as a set.
func (s *Store) Sizes(ids []BlobID) (map[int64]bool, error) {
	var in strings.Builder
	for _, id := range ids {
		in.WriteString(string(id) + "\n")
	}
	out, err := command{dir: s.dir, args: []string{"cat-file", "--batch-check"}, in: []byte(in.String())}.run()
	if err != nil {
		return nil, err
	}
	sizes := map[int64]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[1] == "blob" {
			n, err := strconv.ParseInt(f[2], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("reading the size of %s: %w", f[0], err)
			}
			sizes[n] = true
		}
	}
	return sizes, nil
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
	h := s.newBlobHash(int64(len(b)))
	h.Write(b)
	return BlobID(hex.EncodeToString(h.Sum(nil)))
}

func (s *Store) newBlobHash(size int64) hash.Hash {
	h := sha1.New() //nolint:gosec // git's own object format
	if s.sha256 {
		h = sha256.New()
	}
	_, _ = fmt.Fprintf(h, "blob %d\x00", size)
	return h
}

// WriteBlob stores content exactly as given, without saving it yet.
func (s *Store) WriteBlob(b []byte) (BlobID, error) {
	want := s.blobID(b)
	s.mu.Lock()
	known := s.known[want]
	s.mu.Unlock()
	if known {
		return want, nil
	}
	out, err := command{dir: s.dir, args: []string{"hash-object", "-w", "--no-filters", "--stdin"}, in: b}.run()
	if err != nil {
		return "", err
	}
	if got := BlobID(strings.TrimSpace(string(out))); got != want {
		return "", fmt.Errorf("git stored %s instead of %s", got, want)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.known[want] = true
	return want, nil
}

// ReadBlob returns stored content.
func (s *Store) ReadBlob(id BlobID) ([]byte, error) {
	b, err := s.git("cat-file", "blob", string(id))
	if err != nil {
		return nil, err
	}
	if s.blobID(b) != id {
		return nil, fmt.Errorf("the store is damaged: %s has other content", id)
	}
	return b, nil
}

// CheckBlobs reads blobs back and returns an error unless each has its content.
func (s *Store) CheckBlobs(ids map[BlobID]bool) error {
	if len(ids) == 0 {
		return nil
	}
	var in strings.Builder
	for id := range ids {
		in.WriteString(string(id) + "\n")
	}
	r, w := io.Pipe()
	go func() {
		_, err := command{dir: s.dir, args: []string{"cat-file", "--batch"}, in: []byte(in.String()), out: w}.run()
		w.CloseWithError(err)
	}()
	defer func() { _ = r.Close() }()
	buf := bufio.NewReader(r)
	for range ids {
		header, err := buf.ReadString('\n')
		if err != nil {
			return fmt.Errorf("the store in %s is damaged: %w", s.dir, err)
		}
		f := strings.Fields(header)
		if len(f) != 3 || f[1] != "blob" {
			return fmt.Errorf("the store in %s is damaged: %s", s.dir, strings.TrimSpace(header))
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			return fmt.Errorf("the store in %s is damaged: %w", s.dir, err)
		}
		h := s.newBlobHash(size)
		if _, err := io.CopyN(h, buf, size); err != nil {
			return fmt.Errorf("the store in %s is damaged: %w", s.dir, err)
		}
		if _, err := buf.Discard(1); err != nil {
			return fmt.Errorf("the store in %s is damaged: %w", s.dir, err)
		}
		if hex.EncodeToString(h.Sum(nil)) != f[0] {
			return fmt.Errorf("the store in %s is damaged: %s has other content", s.dir, f[0])
		}
	}
	return nil
}
