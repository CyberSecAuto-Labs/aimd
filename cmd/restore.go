package cmd

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
)

func (a *app) restoreCmd() *cobra.Command {
	var version string
	c := a.yesFlag(&cobra.Command{
		Use:     "restore [<path>...]",
		GroupID: "saving",
		Short:   "Put saved files back",
		Long: `Without a path, put back tracked files that are missing, from the last save. Files
that exist are left alone.

With a path, replace that file or folder with the last save, or with the version given
by --version (see 'aimd log <path>'). Your current version is saved first, so you can
always go back.`,
		RunE: func(_ *cobra.Command, args []string) error {
			e, err := a.openToWrite()
			if err != nil {
				return err
			}
			return a.restore(e, args, version)
		},
	})
	c.Flags().StringVar(&version, "version", "", "The saved version to restore, from 'aimd log'")
	return c
}

func (a *app) restore(e *engine.Engine, args []string, version string) error {
	p, _, err := e.ProjectFor(".")
	if err != nil && len(args) == 0 {
		return err //nolint:wrapcheck // says what to do
	}
	req := engine.RestoreRequest{Version: version}
	for i, arg := range args {
		in, rel, err := e.Locate(arg)
		if err != nil {
			return err //nolint:wrapcheck // says what to do
		}
		if i > 0 && in.Root != p.Root {
			return fmt.Errorf("%s is in another project than %s; restore them one after the other", arg, args[0])
		}
		p, req.Paths = in, append(req.Paths, rel)
	}
	r, err := e.Restore(p, req)
	if errors.Is(err, engine.ErrNotTracked) {
		a.notTracked(p.Name)
		return nil
	}
	a.restored(r, len(args) > 0, err != nil)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	if a.dryRun {
		return a.dry()
	}
	if len(args) > 0 && len(r.Unsaved)+len(r.InGit) > 0 {
		return errors.New("some files were not restored")
	}
	return nil
}

func (a *app) restored(r engine.RestoreReport, asked, failed bool) {
	if r.Backup != "" {
		a.ok("Saved your current version first (%s)", short(r.Backup))
	}
	word := map[bool]string{true: "Would restore", false: "Restored"}[a.dryRun]
	not := map[bool]string{true: "would not be", false: "was not"}[a.dryRun]
	const most = 10
	switch {
	case len(r.Restored) > most && !a.verbose:
		a.ok("%s %s from %s: %s", word, files(len(r.Restored)), ago(r.When), list(r.Restored))
	default:
		for _, p := range r.Restored {
			a.ok("%s %s from %s", word, p, ago(r.When))
		}
	}
	if len(r.Restored)+len(r.Unsaved)+len(r.InGit) == 0 && (!asked || len(r.LeftAlone) == 0) && r.Source != "" && !failed {
		if asked {
			a.ok("Nothing to restore: the files are the same as in that version")
		} else {
			a.ok("Nothing is missing")
		}
	}
	for _, p := range slices.Sorted(maps.Keys(r.Unsaved)) {
		why := reason(r.Unsaved[p])
		if r.Unsaved[p] == capture.LikelySecret {
			why += ". Run it in a terminal to decide"
		}
		a.warn("%s "+not+" replaced, because its present content is not saved: %s", p, why)
	}
	for _, p := range r.InGit {
		a.warn("%s "+not+" restored: it is in this project's Git, which would show your private version", p)
	}
	for _, p := range slices.Sorted(maps.Keys(r.Late)) {
		a.warn("An edit to %s came in during the restore. It is kept in %s", p, r.Late[p])
	}
	a.pushed(r.Push, r.PushProblem)
	a.visible(r.Visible, nil)
	if n := len(r.LeftAlone); n == 1 {
		a.warn("%s differs from the last save and was left alone. `aimd restore <path>` replaces it", r.LeftAlone[0])
	} else if n > 1 {
		a.warn("%s differ from the last save and were left alone: %s. `aimd restore <path>` replaces them", files(n), list(r.LeftAlone))
	}
	if len(r.Newer) == 1 {
		a.info("%s is newer than that version and stays", r.Newer[0])
	} else if len(r.Newer) > 1 {
		a.info("%s are newer than that version and stay: %s", files(len(r.Newer)), list(r.Newer))
	}
	a.kept(r.Kept)
}
