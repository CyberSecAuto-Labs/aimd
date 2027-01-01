package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/hide"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/projfs"
)

// RestoreRequest says what to put back. Paths are inside the project. Without any,
// only missing files are put back. Without a version, it is the last save.
type RestoreRequest struct {
	Paths   []string
	Version string
}

// RestoreReport is what a restore did.
type RestoreReport struct {
	Source history.CommitID // the version that was restored
	When   time.Time        // when that was saved
	Backup history.CommitID // the save that holds what was replaced, "" if nothing was
	// Restored was replaced or created. LeftAlone exists and differs from the last
	// save, but was not asked for. Newer is in a restored folder and not in the version.
	Restored, LeftAlone, Newer []string
	// InGit was not restored, because the project's own git has it and would show it.
	InGit   []string
	Visible []string // tracked, but git shows it because of a rule in the project
	// Unsaved was not replaced, because its present content cannot be saved.
	Unsaved map[string]capture.Reason
	// Late has edits that came in at the last moment: the save that holds them, or
	// the file where they are if they could not be saved.
	Late        map[string]string
	Kept        []projfs.Leftover
	Push        history.PushState
	PushProblem string
}

// restoring is a restore at work.
type restoring struct {
	*session
	r       RestoreReport
	source  history.Tree
	info    history.Info // with paths that are tracked again
	replace map[string]projfs.Content
	create  []string
	// answers are those about secrets that are missing, and will be back.
	answers map[string]home.Answer
}

// Restore puts saved files back. Whatever it replaces is saved first, and a problem
// that can be known beforehand stops it before anything changes.
func (e *Engine) Restore(p Project, req RestoreRequest) (RestoreReport, error) {
	s, err := e.begin(p)
	if err != nil {
		return RestoreReport{}, err
	}
	defer s.end()
	if !s.inStore {
		return RestoreReport{}, fmt.Errorf("%s: %w", s.p.Root, ErrNotTracked)
	}
	w := &restoring{session: s, replace: map[string]projfs.Content{}, answers: map[string]home.Answer{}}
	w.r.Unsaved, w.r.Late = map[string]capture.Reason{}, map[string]string{}
	err = w.run(req)
	return w.r, err
}

func (w *restoring) run(req RestoreRequest) error {
	// Settled first, so that what this command saves cannot become "the last save".
	if err := w.choose(req); err != nil {
		return err
	}
	if err := w.plan(req.Paths); err != nil {
		return err
	}
	if w.e.DryRun {
		w.dropUnsaved()
		w.r.Restored = slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Keys(w.replace)), w.create)))
		return nil
	}
	var err error
	if w.r.Kept, err = w.tidy(); err != nil {
		return err
	}
	if len(w.replace)+len(w.create) == 0 {
		w.info = w.session.info
		return w.finishRestore() // an earlier try may have been stopped before that
	}
	// What appears in place of a missing file is not what the user answered about.
	if err := w.changeAnswers(func(known map[string]home.Answer) {
		for p := range w.answers {
			delete(known, p)
		}
	}); err != nil {
		return err
	}
	if err := w.hideTargets(); err != nil {
		return err
	}
	if err := w.backUp(); err != nil {
		return err
	}
	if err := w.unchanged(); err != nil {
		return fmt.Errorf("the project changed meanwhile: %w", err)
	}
	w.dir.Guard = w.hidden
	for _, p := range slices.Sorted(maps.Keys(w.replace)) {
		if err := w.replaceOne(p); err != nil {
			return err
		}
	}
	for _, p := range w.create {
		if err := w.createOne(p); err != nil {
			return err
		}
	}
	slices.Sort(w.r.Restored)
	if err := w.changeAnswers(func(known map[string]home.Answer) {
		for p, a := range w.answers {
			if slices.Contains(w.r.Restored, p) {
				known[p] = a
			}
		}
	}); err != nil {
		return err
	}
	return w.finishRestore()
}

// finishRestore does what can be done again at any time.
func (w *restoring) finishRestore() error {
	if err := w.searchable(); err != nil {
		return err
	}
	out := Report{Commit: w.head}
	err := w.publish(&out)
	w.r.Push, w.r.PushProblem = out.Push, out.PushProblem
	return err
}

func (w *restoring) changeAnswers(change func(known map[string]home.Answer)) error {
	if len(w.answers) == 0 {
		return nil
	}
	known := maps.Clone(w.record.Answers[w.p.Key])
	if known == nil {
		known = map[string]home.Answer{}
	}
	change(known)
	return w.remember(known)
}

// choose settles which version is restored.
func (w *restoring) choose(req RestoreRequest) (err error) {
	store := w.e.Store
	switch {
	case req.Version == "":
		w.r.Source, _, err = store.LastSave(w.p.Key, backupVerb)
	case len(req.Paths) == 0:
		return errors.New("name the file or folder to restore from that version")
	default:
		w.r.Source, err = store.Resolve(req.Version)
	}
	if err != nil {
		return fmt.Errorf("finding the version: %w", err)
	}
	if w.r.Source == "" {
		return fmt.Errorf("%s: %w", w.p.Name, history.ErrNothingSaved)
	}
	if w.r.When, err = store.When(w.r.Source); err != nil {
		return fmt.Errorf("finding the version: %w", err)
	}
	info, files, err := store.Load(w.r.Source, w.p.Key)
	if err != nil {
		return fmt.Errorf("reading version %s: %w", w.r.Source, err)
	}
	w.source, w.info = files, w.session.info
	for _, rel := range req.Paths {
		if err := w.trackAgain(rel, info); err != nil {
			return err
		}
	}
	return nil
}

// trackAgain adds a path that was untracked since that version. Restored without
// that, it would be visible to git.
func (w *restoring) trackAgain(rel string, then history.Info) error {
	if i := slices.IndexFunc(w.info.Except, func(x string) bool { return underSpelled(rel, x) }); i >= 0 {
		if x := w.info.Except[i]; onThisSystem(x) != onThisSystem(rel) {
			return fmt.Errorf("%s is inside %s, which you untracked; restore that instead", rel, x)
		}
		w.info.Except = slices.Delete(slices.Clone(w.info.Except), i, i+1)
	}
	for _, t := range then.Tracked {
		add := t
		switch {
		case under(rel, t.Path) && rel != t.Path: // a part of what was tracked
			_, isFile := w.source[rel]
			add = history.Tracked{Path: rel, Dir: !isFile}
		case !under(t.Path, rel) && rel != "":
			continue
		}
		if covered(w.info, add.Path) {
			continue
		}
		if err := w.refuseName(add.Path); err != nil {
			return err
		}
		w.info.Tracked = w.without(w.info.Tracked, add.Path)
		w.info.Tracked = append(w.info.Tracked, add)
	}
	return nil
}

// targets returns the files of the version that were asked for, without those that
// the user untracked inside a tracked folder.
func (w *restoring) targets(rels []string) ([]string, error) {
	var targets []string
	paths := slices.Sorted(maps.Keys(w.source))
	for _, p := range paths {
		asked := slices.ContainsFunc(rels, func(rel string) bool { return rel == "" || under(p, rel) })
		switch {
		case !asked && (len(rels) > 0 || !covered(w.info, p)):
		case !excepted(w.info, p):
			targets = append(targets, p)
		case asked && exists(filepath.Join(w.p.Root, p)):
			w.r.LeftAlone = append(w.r.LeftAlone, p)
		}
	}
	for _, rel := range rels {
		if !slices.ContainsFunc(paths, func(p string) bool { return rel == "" || under(p, rel) }) {
			return nil, fmt.Errorf("%s is not in version %s; `aimd log` lists the versions that have it", rel, short(w.r.Source))
		}
	}
	return targets, nil
}

// plan finds out what to replace and create, and checks that all of it is possible.
func (w *restoring) plan(rels []string) error {
	targets, err := w.targets(rels)
	if err != nil {
		return err
	}
	if err := clash(targets); err != nil {
		return err
	}
	for _, p := range targets {
		if err := w.fits(p); err != nil {
			if len(rels) == 0 {
				w.r.LeftAlone = append(w.r.LeftAlone, p)
				continue
			}
			return err
		}
		if err := w.compare(p, len(rels) > 0); err != nil {
			return err
		}
	}
	for _, rel := range rels {
		if err := w.newer(rel); err != nil {
			return err
		}
	}
	if err := w.leaveToGit(); err != nil {
		return err
	}
	// Half a folder of one version and half of another helps nobody.
	blobs := map[history.BlobID]bool{}
	for _, p := range slices.Concat(slices.Collect(maps.Keys(w.replace)), w.create) {
		blobs[w.source[p].Blob] = true
	}
	if err := w.e.Store.CheckBlobs(blobs); err != nil {
		return fmt.Errorf("reading the saved files: %w", err)
	}
	if len(w.replace)+len(w.create) == 0 || w.e.DryRun { // finding out takes writing
		return nil
	}
	canSwap := w.e.canSwap
	if canSwap == nil {
		canSwap = func(d *projfs.Dir, rels []string) error { return d.CanSwap(rels...) }
	}
	if err := canSwap(w.dir, slices.Concat(slices.Collect(maps.Keys(w.replace)), w.create)); err != nil {
		return fmt.Errorf("files here cannot be replaced safely: %w", err)
	}
	return nil
}

// clash returns an error if this system takes two of the names on the way to these
// files for one: git on Linux can save notes/a beside notes/A/z.
func clash(files []string) error {
	if !projfs.FoldsNames {
		return nil
	}
	type name struct {
		path   string
		folder bool
	}
	seen := map[string]name{}
	for _, p := range files {
		for i := 0; i <= len(p); i++ {
			if i < len(p) && p[i] != '/' {
				continue
			}
			now := name{path: p[:i], folder: i < len(p)}
			if other, ok := seen[projfs.Fold(now.path)]; ok && other != now {
				return fmt.Errorf("%s and %s are one name on this system", other.path, now.path)
			}
			seen[projfs.Fold(now.path)] = now
		}
	}
	return nil
}

// leaveToGit takes out what the project's own git has: it would show the private
// content as a change, and commit it.
func (w *restoring) leaveToGit() error {
	if !w.p.Git || len(w.replace)+len(w.create) == 0 {
		return nil
	}
	known, err := hide.InProjectGit(w.p.Root, w.info.Tracked)
	if err != nil {
		return fmt.Errorf("looking into the project's git: %w", err)
	}
	for _, p := range slices.Concat(slices.Collect(maps.Keys(w.replace)), w.create) {
		if slices.ContainsFunc(known, func(k string) bool { return onThisSystem(k) == onThisSystem(p) }) {
			w.r.InGit = append(w.r.InGit, p)
			delete(w.replace, p)
			w.create = slices.DeleteFunc(w.create, func(c string) bool { return c == p })
		}
	}
	slices.Sort(w.r.InGit)
	return nil
}

func short(id history.CommitID) string { return string(id[:min(len(id), 10)]) }

// fits returns an error if p cannot be put back without replacing a folder by a
// file, or the reverse, or without ending up in another project.
func (w *restoring) fits(p string) error {
	parts := strings.Split(p, "/")
	for i := range parts {
		at := strings.Join(parts[:i+1], "/")
		found, _, err := w.dir.List(at, func(projfs.Entry) bool { return false })
		if errors.Is(err, fs.ErrNotExist) {
			return nil // it will be created
		}
		if err != nil || len(found) == 0 {
			return fmt.Errorf("%s cannot be read: %w", at, errors.Join(err, errUnreadable(found)))
		}
		if now, err := w.dir.Spelling(at); err != nil || now != at {
			return fmt.Errorf("%s is called %s now; restore or rename that first", at, now)
		}
		kind, last := found[0].Kind, i == len(parts)-1
		if last && kind == projfs.File || !last && kind == projfs.Folder {
			if last {
				return nil
			}
			if is, err := w.dir.IsCheckout(at); err != nil || is {
				return errors.Join(fmt.Errorf("%s is a git checkout of its own now", at), err)
			}
			continue
		}
		return fmt.Errorf("there is a %s at %s now; move it away first", kind, at)
	}
	return nil
}

// compare decides what to do with one file.
func (w *restoring) compare(p string, wanted bool) error {
	c, err := w.dir.Read(p, projfs.SizeLimit)
	same := err == nil && w.isSource(p, c)
	switch {
	case same:
	case errors.Is(err, fs.ErrNotExist):
		w.create = append(w.create, p)
		if a, ok := w.record.Answers[w.p.Key][p]; ok {
			w.answers[p] = a
		}
	case !wanted:
		w.r.LeftAlone = append(w.r.LeftAlone, p)
	case errors.Is(err, projfs.ErrTooBig):
		w.r.Unsaved[p] = capture.TooBig
	case errors.Is(err, projfs.ErrChanging):
		w.r.Unsaved[p] = capture.Changing
	case err != nil:
		return fmt.Errorf("reading %s: %w", p, err)
	default:
		w.replace[p] = c
	}
	return nil
}

func (w *restoring) isSource(p string, c projfs.Content) bool {
	return w.source[p] == history.File{Blob: w.e.Store.BlobID(c.Bytes), Exec: c.Exec}
}

// newer lists the files in a restored folder that the version does not have.
func (w *restoring) newer(rel string) error {
	if _, isFile := w.source[rel]; isFile {
		return nil
	}
	starts := []string{rel}
	if rel == "" {
		starts = nil
		for _, t := range w.info.Tracked {
			starts = append(starts, t.Path)
		}
	}
	for _, start := range starts {
		found, _, err := w.dir.List(start, func(e projfs.Entry) bool {
			is, err := w.dir.IsCheckout(e.Path)
			return err == nil && !is && !capture.Ignorable(e.Path)
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("listing %s: %w", start, err)
		}
		for _, e := range found {
			if _, known := w.source[e.Path]; !known && e.Kind == projfs.File && !capture.Ignorable(e.Path) {
				w.r.Newer = append(w.r.Newer, e.Path)
			}
		}
	}
	return nil
}

// hideTargets hides everything before anything is created, and asks git about each
// file, since a rule in the project may cancel the hiding of a single one.
func (w *restoring) hideTargets() error {
	var all Report
	if err := w.hide(&all, w.info.Tracked, true); err != nil {
		return err
	}
	w.r.Visible = all.Visible
	if w.p.Git {
		if err := w.wantHidden(slices.Concat(slices.Sorted(maps.Keys(w.replace)), w.create)...); err != nil {
			return err
		}
	}
	return w.e.step("hidden")
}

// wantHidden returns an error if git would show one of these files. An ignore file
// may only be in a folder that is hidden as a whole, since it can show what is beside it.
func (w *restoring) wantHidden(files ...string) error {
	probes := files
	for _, p := range files {
		if !isIgnoreFile(p) {
			continue
		}
		for _, t := range w.info.Tracked {
			if t.Dir && under(p, t.Path) {
				probes = append(slices.Clone(probes), hide.Probes([]history.Tracked{t})...)
			}
		}
	}
	visible, err := hide.Check(w.p.Root, probes)
	if err != nil {
		return fmt.Errorf("checking what git sees: %w", err)
	}
	if len(visible) > 0 {
		return &hide.VisibleError{Paths: visible}
	}
	return nil
}

// hidden checks one file again right before it is put into the project: rules may
// have changed since, and repositories may have appeared around the file.
func (w *restoring) hidden(p string) error {
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if is, err := w.dir.IsCheckout(dir); err != nil || is {
			return errors.Join(fmt.Errorf("%s is a git checkout of its own now", dir), err)
		}
	}
	if !w.p.Git {
		for dir := w.p.Root; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if isRoot(dir) {
				return movedTo(w.p.Root, "the folder is in a git repository now")
			}
		}
		return nil
	}
	known, err := hide.InProjectGit(w.p.Root, []history.Tracked{{Path: p}})
	if err != nil {
		return fmt.Errorf("looking into the project's git: %w", err)
	}
	if len(known) > 0 {
		return fmt.Errorf("%s was just added to the project's git", p)
	}
	return w.wantHidden(p)
}

// dropUnsaved finds out what backUp would not save, without writing answers down.
func (w *restoring) dropUnsaved() {
	known := maps.Clone(w.record.Answers[w.p.Key])
	if known == nil {
		known = map[string]home.Answer{}
	}
	for _, p := range slices.Sorted(maps.Keys(w.replace)) {
		if why, ok := capture.MaySave(p, w.replace[p].Bytes, known, w.e.Ask); !ok {
			w.r.Unsaved[p] = why
			delete(w.replace, p)
		}
	}
}

// backUp saves the files that are going to be replaced, and only those: a missing
// file must not become a recorded deletion here.
func (w *restoring) backUp() error {
	files := maps.Clone(w.files)
	for _, p := range slices.Sorted(maps.Keys(w.replace)) {
		c := w.replace[p]
		why, ok, err := w.maySave(p, c)
		if err != nil {
			return err
		}
		if !ok {
			w.r.Unsaved[p] = why
			delete(w.replace, p)
			continue
		}
		id, err := w.e.Store.WriteBlob(c.Bytes)
		if err != nil {
			return fmt.Errorf("saving %s: %w", p, err)
		}
		files[p] = history.File{Blob: id, Exec: c.Exec}
	}
	if err := w.e.step("commit"); err != nil {
		return err
	}
	if _, err := w.commit(w.info, files, backupVerb); err != nil {
		return err
	}
	if len(w.replace) > 0 {
		w.r.Backup = w.head
	}
	return nil
}

func (w *restoring) content(p string) (projfs.Content, error) {
	f := w.source[p]
	b, err := w.e.Store.ReadBlob(f.Blob)
	if err != nil {
		return projfs.Content{}, fmt.Errorf("reading the saved %s: %w", p, err)
	}
	return projfs.Content{Bytes: b, Exec: f.Exec}, nil
}

func (w *restoring) note(p string) projfs.Note {
	return projfs.Note{Key: w.p.Key, Path: p, Source: w.r.Source, Backup: w.r.Backup, At: w.e.now()}
}

func (w *restoring) replaceOne(p string) error {
	c, err := w.content(p)
	if err != nil {
		return err
	}
	proof, err := w.e.Store.Prove(w.p.Key, p, w.r.Backup)
	if err != nil {
		return fmt.Errorf("checking the save of %s: %w", p, err)
	}
	out, err := w.dir.Replace(p, c, proof, w.e.Store.Verify, w.note(p))
	if out.NoteID != "" {
		w.r.Restored = append(w.r.Restored, p)
		if lateErr := w.late(p, out); lateErr != nil {
			return errors.Join(err, lateErr)
		}
	}
	if err != nil {
		return fmt.Errorf("restoring %s: %w", p, err)
	}
	return nil
}

// late deals with an edit that came in between the backup and the swap.
func (w *restoring) late(p string, out projfs.Outcome) error {
	if out.Expected {
		return nil
	}
	w.r.Late[p] = out.Where
	if out.Displaced == nil {
		return nil
	}
	at, err := w.saveLate(p, *out.Displaced)
	if at != "" {
		w.r.Late[p] = string(at)
	}
	return err
}

func (w *restoring) createOne(p string) error {
	c, err := w.content(p)
	if err != nil {
		return err
	}
	err = w.dir.Create(p, c, w.note(p))
	if errors.Is(err, projfs.ErrExists) {
		w.r.LeftAlone = append(w.r.LeftAlone, p) // somebody just made one
		return nil
	}
	if err != nil {
		return fmt.Errorf("restoring %s: %w", p, err)
	}
	w.r.Restored = append(w.r.Restored, p)
	return nil
}

// searchable renews the rules for search. Reading the files again tells which ones
// must stay out of it.
func (w *restoring) searchable() error {
	look, err := w.look(w.session.info, nil)
	if err != nil {
		return err
	}
	if _, err := hide.Searchable(w.dir, searchRules(w.info, look)); err != nil {
		return fmt.Errorf("restored, but keeping the files searchable failed: %w", err)
	}
	return nil
}

// look compares the project with the last save without saving or asking anything.
func (s *session) look(info history.Info, ask capture.Asker) (capture.Result, error) {
	r, err := capture.Scan(capture.Input{
		Dir: s.dir, Info: info, Last: s.last, Answers: s.knownAnswers(), Moved: s.moved, Ask: ask,
		Unrestored: s.record.Projects[s.p.Key].Unrestored,
		Write:      func(b []byte) (history.BlobID, error) { return s.e.Store.BlobID(b), nil },
	})
	if err != nil {
		return r, fmt.Errorf("reading the tracked files: %w", err)
	}
	return r, nil
}
