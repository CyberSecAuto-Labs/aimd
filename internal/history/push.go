package history

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// PushState is what a push came to.
type PushState int

const (
	// NotPushed means that no push was tried.
	NotPushed PushState = iota
	// Pushed means the remote now has the last save.
	Pushed
	// NothingToPush means the remote already had it.
	NothingToPush
	// Offline means the remote could not be reached. The next push tries again.
	Offline
	// Rejected means the remote refused the push.
	Rejected
	// UnknownSaves means the remote has saves this store does not know. Nothing
	// is pushed until KeepMine.
	UnknownSaves
)

func (p PushState) String() string {
	return [...]string{"not pushed", "pushed", "nothing to push", "offline", "rejected", "unknown saves"}[p]
}

// fetch updates what is known about the remote. Only the approved address is
// used, whatever remotes the store's git settings contain.
func (s *Store) fetch() error {
	_, err := s.network("fetch", "-q", "--no-tags", "--no-write-fetch-head", "--prune", "--", s.address, "+refs/heads/*:"+remoteRefs+"*")
	return err
}

// Push sends the last save, which must be id, to the approved address. A failure to
// reach the remote or a refusal is a state, explained by PushProblem, and leaves the
// save in place.
func (s *Store) Push(id CommitID) (PushState, error) {
	s.problem = ""
	if err := s.checkAddress(); err != nil {
		return NotPushed, err
	}
	head, err := s.at(id)
	if err != nil {
		return NotPushed, err
	}
	if err := s.fetch(); err != nil {
		s.problem = err.Error()
		return Offline, nil //nolint:nilerr // a state, explained by PushProblem
	}
	tip, err := s.remoteTip()
	if err != nil {
		return NotPushed, err
	}
	if err := s.refuseOld(tip); err != nil {
		return NotPushed, err
	}
	if head == tip {
		return NothingToPush, nil
	}
	if tip != "" {
		if head == "" {
			return UnknownSaves, nil
		}
		known, err := s.isAncestor(tip, string(head))
		if err != nil {
			return NotPushed, err
		}
		if !known {
			return UnknownSaves, nil
		}
	}
	return s.send(head, nil)
}

// send pushes id. With instead, it replaces that commit on the remote, or an empty
// remote if that is "", and is rejected if the remote has another one by now.
func (s *Store) send(id CommitID, instead *CommitID) (PushState, error) {
	args := []string{"push", "--porcelain"}
	if instead != nil {
		args = append(args, "--force-with-lease="+mainRef+":"+string(*instead))
	}
	out, err := s.network(append(args, "--", s.address, string(id)+":"+mainRef)...)
	if err != nil {
		s.problem = err.Error()
		if strings.Contains(string(out), "[rejected]") || strings.Contains(string(out), "[remote rejected]") {
			return Rejected, nil
		}
		return Offline, nil
	}
	// Git does not record a push to a plain address.
	if _, err := s.git("update-ref", remoteMain, string(id)); err != nil {
		return Pushed, fmt.Errorf("recording the push: %w", err)
	}
	return Pushed, nil
}

// PushProblem says why the last push was Offline or Rejected.
func (s *Store) PushProblem() string { return s.problem }

// Pending compares the last save with the remote as of the last fetch: how many
// saves are not pushed, and whether the remote has saves this store lacks.
func (s *Store) Pending() (unpushed int, unknown bool, err error) {
	head, err := s.Head()
	if err != nil {
		return 0, false, err
	}
	tip, err := s.remoteTip()
	if err != nil {
		return 0, false, err
	}
	if head == "" {
		return 0, tip != "", nil
	}
	args := []string{"rev-list", "--count", string(head)}
	if tip != "" {
		known, err := s.isAncestor(tip, string(head))
		if err != nil {
			return 0, false, err
		}
		unknown = !known
		args = append(args, "^"+string(tip))
	}
	n, err := s.line(args...)
	if err != nil {
		return 0, false, err
	}
	unpushed, err = strconv.Atoi(n)
	if err != nil {
		return 0, false, fmt.Errorf("counting unpushed saves: %w", err)
	}
	return unpushed, unknown, nil
}

// PendingSince says when the oldest save was made that is not pushed, as of the last
// fetch. It is zero if all are.
func (s *Store) PendingSince() (time.Time, error) {
	head, tip, err := s.Tips()
	if err != nil || head == "" {
		return time.Time{}, err
	}
	args := []string{"rev-list", "--reverse", string(head)}
	if tip != "" {
		args = append(args, "^"+string(tip))
	}
	out, err := s.git(args...)
	if err != nil {
		return time.Time{}, err
	}
	oldest, _, _ := strings.Cut(string(out), "\n")
	if oldest == "" {
		return time.Time{}, nil
	}
	return s.When(CommitID(oldest))
}

// Differing lists the projects whose saved files on the remote, as of the last
// fetch, are not the same as here.
func (s *Store) Differing() ([]string, error) {
	head, err := s.Head()
	if err != nil {
		return nil, err
	}
	tip, err := s.remoteTip()
	if err != nil {
		return nil, err
	}
	here, err := s.projectTrees(head)
	if err != nil {
		return nil, err
	}
	there, err := s.projectTrees(tip)
	if err != nil {
		return nil, err
	}
	differ := map[string]bool{}
	for k, id := range here {
		if there[k] != id {
			differ[k] = true
		}
	}
	for k := range there {
		if _, ok := here[k]; !ok {
			differ[k] = true
		}
	}
	return sortedKeys(differ), nil
}

// KeepMine continues with this machine's files after UnknownSaves. The new commit
// has both histories as parents, so the other versions can still be restored. It
// covers the saves found by the last fetch, the ones the user was told about.
func (s *Store) KeepMine(machine string) (CommitID, error) {
	head, err := s.Head()
	if err != nil {
		return "", err
	}
	if head == "" {
		return "", ErrNothingSaved
	}
	tip, err := s.remoteTip()
	if err != nil {
		return "", err
	}
	if tip == "" {
		return "", errors.New("there are no saves from elsewhere")
	}
	known, err := s.isAncestor(tip, string(head))
	if err != nil {
		return "", err
	}
	if known {
		return "", errors.New("there are no saves from elsewhere")
	}
	id, err := s.commitTree(string(head)+"^{tree}", message("keep", "this machine's files", machine, ""), head, tip)
	if err != nil {
		return "", err
	}
	if err := s.moveBranch(id, head); err != nil {
		return "", err
	}
	return id, nil
}

// Tips returns the last save here and the one on the remote, as of the last fetch.
func (s *Store) Tips() (here, there CommitID, err error) {
	if here, err = s.Head(); err != nil {
		return "", "", err
	}
	there, err = s.remoteTip()
	return here, there, err
}

// Refresh asks the remote for its saves. It returns an error if it cannot be reached,
// or if an old aimd uses it.
func (s *Store) Refresh() error {
	if err := errors.Join(s.checkAddress(), s.fetch()); err != nil {
		return err
	}
	tip, err := s.remoteTip()
	if err != nil {
		return err
	}
	return s.refuseOld(tip)
}

// Reachable returns an error if the remote cannot be read.
func (s *Store) Reachable() error {
	_, err := s.network("ls-remote", "--heads", "--", s.address)
	return err
}

// Wipe replaces everything on the main branch, on the remote and here, with one empty
// save. It covers what Tips returns: if the remote has changed since, it is left alone.
func (s *Store) Wipe(machine string) error {
	if err := s.checkAddress(); err != nil {
		return err
	}
	head, tip, err := s.Tips()
	if err != nil {
		return err
	}
	if err := s.refuseOld(tip); err != nil {
		return err
	}
	out, err := s.git("mktree")
	if err != nil {
		return err
	}
	id, err := s.commitTree(strings.TrimSpace(string(out)), message("reset", "empty store", machine, ""))
	if err != nil {
		return err
	}
	state, err := s.send(id, &tip)
	if err != nil {
		return err
	}
	if state != Pushed {
		return fmt.Errorf("emptying your private repository: %s", s.problem)
	}
	if err := s.moveBranch(id, head); err != nil {
		return fmt.Errorf("your private repository is empty now, but the store here was changed meanwhile and still has its files: %w", err)
	}
	return s.RefreshCopies()
}
