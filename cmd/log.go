package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/engine"
	"github.com/CyberSecAuto-Labs/aimd/internal/history"
)

func (a *app) logCmd() *cobra.Command {
	var all bool
	var limit int
	c := &cobra.Command{
		Use:     "log [<path>]",
		GroupID: "inspect",
		Short:   "List the saved versions of this project, or of one file or folder",
		Long: `List saved versions, newest first, with the id that 'aimd restore <path> --version'
takes. With -v, also show on which machine and with which command they were saved.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			e, err := a.open()
			if err != nil {
				return err
			}
			if all {
				if len(args) > 0 {
					return errors.New("--all goes without a path")
				}
				return a.logAll(e, limit)
			}
			path := "."
			if len(args) > 0 {
				path = args[0]
			}
			p, rel, err := e.Locate(path)
			if err != nil {
				return err //nolint:wrapcheck // says what to do
			}
			n, err := a.log(e, p.Key, rel, limit)
			if err == nil && n == 0 && rel == "" {
				a.notTracked(p.Name)
			} else if err == nil && n == 0 {
				a.plain("There is no saved version of %s", rel)
			}
			return err
		},
	}
	c.Flags().BoolVar(&all, "all", false, "List every project")
	c.Flags().IntVar(&limit, "limit", 20, "The most versions to list per project, 0 for all")
	return c
}

func (a *app) logAll(e *engine.Engine, limit int) error {
	known, err := e.Projects()
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	for i, k := range known {
		if i > 0 {
			_, _ = fmt.Fprintln(a.Out)
		}
		a.plain("%s", k.Name)
		if _, err := a.log(e, k.Key, "", limit); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) log(e *engine.Engine, key, path string, limit int) (int, error) {
	versions, err := e.Store.Log(key, path, limit)
	if err != nil {
		return 0, fmt.Errorf("reading the history: %w", err)
	}
	for _, v := range versions {
		what := describe(v, path)
		if a.verbose {
			what += fmt.Sprintf("  (%s on %s)", v.Verb, v.Machine)
		}
		a.plain("%s  %-12s  %s", short(v.ID), ago(v.When), what)
	}
	return len(versions), nil
}

// describe says what a version changed.
func describe(v history.Version, path string) string {
	if len(v.Changes) == 1 && v.Changes[0].Path == path {
		return v.Changes[0].Kind.String()
	}
	var parts []string
	for _, kind := range []history.ChangeKind{history.Changed, history.Added, history.Deleted} {
		var paths []string
		for _, c := range v.Changes {
			if c.Kind == kind {
				paths = append(paths, c.Path)
			}
		}
		if len(paths) > 0 {
			parts = append(parts, kind.String()+" "+list(paths))
		}
	}
	return strings.Join(parts, "; ")
}
