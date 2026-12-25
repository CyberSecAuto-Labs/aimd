package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/exclude"
	"github.com/CyberSecAuto-Labs/aimd/internal/link"
	"github.com/CyberSecAuto-Labs/aimd/internal/project"
	"github.com/CyberSecAuto-Labs/aimd/internal/registry"
	"github.com/CyberSecAuto-Labs/aimd/internal/store"
)

var (
	restoreForce bool
	restoreAll   bool
)

var restoreCmd = &cobra.Command{
	Use:     "restore",
	GroupID: "tracking",
	Short:   "Restore tracked files as symlinks in the current project",
	Long: `Pull the latest store state, then re-create symlinks for every tracked
file that belongs to the current project.

Use --all to restore every project already checked out on this machine in one
pass — handy when the symlinks have been cleared locally, instead of visiting
each project directory and running restore there. Only projects this machine has
checked out before are restored; one registered solely on another machine is
skipped, since the registry has no working-tree path for it here. On a brand-new
machine, cd into each project and run a plain restore there once to register it.

By default restore warns and skips any destination that is an existing real
file. Use --force to replace real files with store overlays.`,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return RunRestore(storePath, machine, restoreAll, restoreForce, dryRun, cmd.OutOrStdout())
	},
}

// RunRestore is the testable core of the restore command.
//
// storeDir is the resolved path to ~/.aimd/store.
// machineName identifies the current machine.
// all restores every project checked out on this machine instead of just the
// current one (detected from the working directory).
// force replaces existing real files when true.
// dryRun prints what would happen without making changes.
// out receives all user-facing output.
func RunRestore(storeDir, machineName string, all, force, dryRun bool, out io.Writer) error {
	// Pre-check: store must exist and be a git repo before anything else.
	if err := verifyStore(storeDir); err != nil {
		return err
	}

	// Hold the exclusive store lock across pull → restore → commit/push so no
	// other aimd process mutates the store concurrently. A dry-run mutates
	// nothing, so it skips the lock.
	if !dryRun {
		release, lockErr := lockStoreExclusive(storeDir)
		if lockErr != nil {
			return lockErr
		}
		defer release()
	}

	// Pull the store (warn on failure, continue).
	pullOut, pullErr := store.Pull(storeDir)
	if pullErr != nil {
		_, _ = fmt.Fprintf(out, "warning: could not pull store — restoring from local state: %s\n", pullOut)
	}

	// Determine link mode from config (fail fast on an unsupported mode, before
	// any destructive file replacement under --force).
	linkMode, err := loadLinkMode()
	if err != nil {
		return fmt.Errorf("link mode: %w", err)
	}

	registryPath := filepath.Join(storeDir, ".aimd", "registry.json")
	reg, err := registry.LoadOrNew(registryPath)
	if err != nil {
		return fmt.Errorf("loading registry: %w", err)
	}

	if all {
		return restoreAllProjects(storeDir, machineName, force, dryRun, reg, registryPath, linkMode, out)
	}

	// Single project: detect from the current working directory.
	proj, err := project.Detect()
	if err != nil {
		return fmt.Errorf("detecting project: %w", err)
	}

	projEntry, ok := registry.GetProject(reg, proj.Key)
	if !ok || len(projEntry.Tracked) == 0 {
		_, _ = fmt.Fprintf(out, "No tracked files for project %q.\n", proj.Key)
		return nil
	}

	if dryRun {
		_, _ = fmt.Fprintf(out, "dry-run: would restore %d file(s) for %s\n", len(projEntry.Tracked), proj.Key)
		return nil
	}

	n, err := restoreProjectFiles(storeDir, proj.Key, proj.Root, machineName, force, reg, projEntry, registryPath, linkMode, out)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "✓ Restored %d file(s) in %s\n", n, filepath.Base(proj.Root))
	return nil
}

// restoreAllProjects restores every project checked out on this machine, into
// each project's recorded working-tree path. Per-project failures are reported
// and do not abort the rest (restore is idempotent, so a re-run picks up where a
// failure left off).
func restoreAllProjects(storeDir, machineName string, force, dryRun bool, reg *registry.Registry, registryPath string, linkMode link.LinkMode, out io.Writer) error {
	local, _ := machineLocalProjects(reg, machineName)
	if len(local) == 0 {
		_, _ = fmt.Fprintf(out, "No projects checked out on %q — nothing to restore.\n", machineName)
		return nil
	}

	if dryRun {
		var totalFiles int
		for _, p := range local {
			totalFiles += len(p.proj.Tracked)
		}
		_, _ = fmt.Fprintf(out, "dry-run: would restore %d file(s) across %d project(s)\n", totalFiles, len(local))
		return nil
	}

	var totalFiles, doneProjects int
	for _, p := range local {
		name := displayOr(p.proj.DisplayName, p.key)
		if err := project.VerifyCheckout(p.localPath, p.key); err != nil {
			_, _ = fmt.Fprintf(out, "⚠ %s: skipped — %v. If you moved it, run `aimd restore` from its new location.\n", name, err)
			continue
		}
		n, err := restoreProjectFiles(storeDir, p.key, p.localPath, machineName, force, reg, p.proj, registryPath, linkMode, out)
		if err != nil {
			_, _ = fmt.Fprintf(out, "⚠ %s: %v\n", name, err)
			continue
		}
		totalFiles += n
		doneProjects++
		_, _ = fmt.Fprintf(out, "✓ Restored %d file(s) in %s\n", n, name)
	}
	_, _ = fmt.Fprintf(out, "✓ Restored %d file(s) across %d project(s).\n", totalFiles, doneProjects)
	return nil
}

// restoreProjectFiles re-creates the symlinks for one project's tracked files
// under root, refreshes the .git/info/exclude entries, and persists via the
// shared ritual only when a link or the recorded location changed (so an idempotent re-run
// neither writes the registry nor creates an empty commit). It returns the
// number of files that were (re)linked.
func restoreProjectFiles(storeDir, key, root, machineName string, force bool, reg *registry.Registry, projEntry *registry.Project, registryPath string, linkMode link.LinkMode, out io.Writer) (int, error) {
	// Check every file before changing any, so a refusal leaves nothing half done.
	for _, tf := range projEntry.Tracked {
		if err := checkTrackedPath(tf.Path); err != nil {
			return 0, err
		}
		if err := checkProjectParents(root, tf.Path); err != nil {
			return 0, err
		}
		if _, err := store.CheckOverlay(storeDir, key, tf.Path); err != nil {
			return 0, fmt.Errorf("checking the store: %w", err)
		}
	}
	excludePath, err := project.ExcludePath(root)
	if err != nil {
		return 0, fmt.Errorf("preparing to hide files from git: %w", err)
	}

	var restoredPaths []string
	for _, tf := range projEntry.Tracked {
		overlaySrc := filepath.Join(storeDir, "repos", key, tf.Path)
		projectDst := filepath.Join(root, tf.Path)

		restored, err := restoreFile(overlaySrc, projectDst, tf.Path, linkMode, force, out)
		if err != nil {
			return 0, err
		}
		if restored {
			restoredPaths = append(restoredPaths, tf.Path)
		}
	}

	for _, tf := range projEntry.Tracked {
		if err := exclude.AppendEntry(excludePath, tf.Path); err != nil {
			return 0, fmt.Errorf("updating .git/info/exclude for %s: %w", tf.Path, err)
		}
	}

	// Links survive moving the project folder, so record a new location even when
	// nothing needed relinking.
	known := projEntry.Machines[machineName]
	moved := known == nil || known.LocalPath != root
	if len(restoredPaths) > 0 || moved {
		if perr := persistChange(storeDir, key, root, "restore", machineName, reg, projEntry, registryPath, restoredPaths, out); perr != nil {
			return 0, perr
		}
	}
	return len(restoredPaths), nil
}

func init() {
	restoreCmd.Flags().BoolVar(&restoreForce, "force", false, "Replace existing real files with store overlays")
	restoreCmd.Flags().BoolVar(&restoreAll, "all", false, "Restore every project checked out on this machine, not just the current one")
	rootCmd.AddCommand(restoreCmd)
}

// verifyStore returns an error if storeDir is absent or is not a git repository.
func verifyStore(storeDir string) error {
	if _, err := os.Stat(storeDir); os.IsNotExist(err) {
		return fmt.Errorf("store not found at %s — run `aimd init` first", storeDir)
	}
	if _, err := os.Stat(filepath.Join(storeDir, ".git")); os.IsNotExist(err) {
		return fmt.Errorf("store at %s is not a git repository — run `aimd init` first", storeDir)
	}
	return nil
}

// restoreFile handles all possible destination states for a single tracked file.
// Returns true if a new symlink was created (i.e. something changed).
func restoreFile(overlaySrc, projectDst, tfPath string, linkMode link.LinkMode, force bool, out io.Writer) (bool, error) {
	if _, statErr := os.Stat(overlaySrc); os.IsNotExist(statErr) {
		_, _ = fmt.Fprintf(out, "warning: %s not in store, skipping\n", tfPath)
		return false, nil
	}

	fi, lstatErr := os.Lstat(projectDst)

	if os.IsNotExist(lstatErr) {
		if err := os.MkdirAll(filepath.Dir(projectDst), 0o755); err != nil { //nolint:gosec // an ordinary project folder, not private data
			return false, fmt.Errorf("creating parent directory for %s: %w", tfPath, err)
		}
		if err := link.CreateLink(overlaySrc, projectDst, linkMode); err != nil {
			return false, fmt.Errorf("creating link for %s: %w", tfPath, err)
		}
		return true, nil
	}

	if lstatErr != nil {
		return false, fmt.Errorf("stat %s: %w", tfPath, lstatErr)
	}

	if fi.Mode()&os.ModeSymlink != 0 {
		ok, verifyErr := link.VerifyLink(projectDst, overlaySrc, linkMode)
		if verifyErr == nil && ok {
			return false, nil
		}
		if err := os.Remove(projectDst); err != nil {
			return false, fmt.Errorf("removing broken symlink %s: %w", tfPath, err)
		}
		if err := link.CreateLink(overlaySrc, projectDst, linkMode); err != nil {
			return false, fmt.Errorf("creating link for %s: %w", tfPath, err)
		}
		return true, nil
	}

	if fi.IsDir() {
		_, _ = fmt.Fprintf(out, "warning: %s is a directory; remove it manually to restore the symlink\n", tfPath)
		return false, nil
	}

	if !force {
		_, _ = fmt.Fprintf(out, "warning: %s is a real file; use --force to replace with store overlay\n", tfPath)
		return false, nil
	}

	// Copy-first: read the user's real file into memory so it can be restored if
	// linking fails. Unlike a naive remove-then-link, this never leaves the user
	// with no file when CreateLink errors.
	backup, readErr := os.ReadFile(projectDst)
	if readErr != nil {
		return false, fmt.Errorf("reading real file %s before replacing: %w", tfPath, readErr)
	}
	if err := os.Remove(projectDst); err != nil {
		return false, fmt.Errorf("removing real file %s: %w", tfPath, err)
	}
	if err := link.CreateLink(overlaySrc, projectDst, linkMode); err != nil {
		// Roll back: put the user's real file back from the in-memory backup.
		if restoreErr := os.WriteFile(projectDst, backup, fi.Mode().Perm()); restoreErr != nil { //nolint:gosec // puts the original back where it was
			return false, fmt.Errorf("creating link for %s failed (%w) and restoring the real file failed: %w", tfPath, err, restoreErr)
		}
		return false, fmt.Errorf("creating link for %s: %w", tfPath, err)
	}
	return true, nil
}
