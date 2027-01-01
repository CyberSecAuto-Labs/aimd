package history

import (
	"errors"
	"fmt"
)

// Proof says that a file's exact content is in a save. Only Prove makes a useful
// one, and Verify checks it again before it is relied on.
type Proof struct {
	key, path string
	file      File
	commit    CommitID
	sum       func([]byte) BlobID
}

// Prove returns the proof that path was saved at a commit.
func (s *Store) Prove(key, path string, at CommitID) (Proof, error) {
	p := Proof{key: key, path: path, commit: at, sum: s.blobID}
	f, err := s.savedAt(p)
	if err != nil {
		return Proof{}, err
	}
	p.file = f
	return p, s.Verify(p)
}

func (s *Store) savedAt(p Proof) (File, error) {
	name := projects + p.key + "/" + filesName + p.path
	found, err := s.entries(p.commit, name)
	if err != nil {
		return File{}, err
	}
	e, ok := found[name]
	if !ok {
		return File{}, fmt.Errorf("%s is not in the save %s", p.path, p.commit)
	}
	if e.mode != modeFile && e.mode != modeExec {
		return File{}, fmt.Errorf("%s is not an ordinary file in the save %s", p.path, p.commit)
	}
	// It must be possible to get the content back, not only to name it.
	if err := s.CheckBlobs(map[BlobID]bool{BlobID(e.id): true}); err != nil {
		return File{}, err
	}
	return File{Blob: BlobID(e.id), Exec: e.mode == modeExec}, nil
}

// Verify returns an error unless the proof's commit is part of the saved history
// and holds that content at that path.
func (s *Store) Verify(p Proof) error {
	if p.commit == "" || p.file.Blob == "" {
		return errors.New("no proof that this content was saved")
	}
	ok, err := s.isAncestor(p.commit, mainRef)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the save %s is no longer in the history", p.commit)
	}
	f, err := s.savedAt(p)
	if err != nil {
		return err
	}
	if f != p.file {
		return fmt.Errorf("the save %s holds other content for %s", p.commit, p.path)
	}
	return nil
}

// Covers reports whether the proof is about exactly this content of this file.
func (p Proof) Covers(key, path string, content []byte, exec bool) bool {
	return p.sum != nil && p.key == key && p.path == path && p.file.Exec == exec && p.file.Blob == p.sum(content)
}

// Commit returns the save the proof is about.
func (p Proof) Commit() CommitID { return p.commit }
