package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/lock"
	"github.com/CyberSecAuto-Labs/aimd/internal/registry"
	"github.com/CyberSecAuto-Labs/aimd/internal/store"
	"github.com/CyberSecAuto-Labs/aimd/internal/watcher"
)

var (
	watchAll      bool
	watchDebounce int
)

var watchCmd = &cobra.Command{
	Use:     "watch",
	GroupID: "sync",
	Short:   "Watch tracked files and sync after a quiet period",
	Long: `Watch tracked AI context files and automatically sync each project to the
private store after a debounce window elapses.

By default watch follows only the current project (detected from the working
directory). Use --all to watch every registered project. Each change resets that
project's debounce timer; once the quiet period passes the project is synced.

Press Ctrl-C to stop — any project with pending changes is synced before exit.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return RunWatch(cmd.Context(), storePath, machine, watchDebounce, watchAll, cmd.OutOrStdout())
	},
}

// watchFile records the metadata needed to render a change for one watched
// overlay file.
type watchFile struct {
	key  string
	rel  string
	name string
}

// RunWatch is the testable core of the watch command.
//
// ctx is the parent context; cancelling it (or a SIGINT/SIGTERM delivered to the
// process) flushes any pending per-project syncs and returns.
// storeDir is the resolved path to ~/.aimd/store.
// machineName identifies the current machine.
// debounceSecs is the quiet period, in seconds, before syncing after a change.
// all watches every registered project instead of just the current one.
// out receives all user-facing output.
func RunWatch(ctx context.Context, storeDir, machineName string, debounceSecs int, all bool, out io.Writer) error {
	if err := verifyStore(storeDir); err != nil {
		return err
	}

	// Register this watcher's presence for the whole session so a teardown
	// (aimd reset) refuses while a watcher is running. Best-effort: if it can't
	// be taken, watch still functions — the per-sync store lock remains the
	// correctness guarantee; this only powers reset's "stop watch first" UX.
	if presence, perr := lock.AcquireWatchPresence(storeDir); perr != nil {
		_, _ = fmt.Fprintf(out, "warning: could not register watch presence: %v\n", perr)
	} else {
		defer func() { _ = presence.Release() }()
	}

	registryPath := filepath.Join(storeDir, ".aimd", "registry.json")
	reg, err := registry.LoadOrNew(registryPath)
	if err != nil {
		return fmt.Errorf("loading registry: %w", err)
	}

	targets, err := selectProjects(reg, machineName, all)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		_, _ = fmt.Fprintln(out, "No projects tracked. Run `aimd track <file>` to get started.")
		return nil
	}

	// Build the flat list of overlay files to watch, keyed by cleaned-abs path.
	overlays, byKey := collectOverlays(storeDir, reg, targets, out)

	debounce := time.Duration(debounceSecs) * time.Second

	// syncer serializes syncs: OnSync may fire concurrently from per-project
	// timer goroutines, but every project pushes to the single shared store, so
	// its mutex funnels concurrent commits/pushes into one at-a-time sequence.
	syncer := &watchSyncer{
		storeDir:     storeDir,
		machineName:  machineName,
		registryPath: registryPath,
		byKey:        byKey,
		dryRun:       dryRun,
		out:          out,
	}
	// syncOne returns the error so callers that need it (the shutdown sweep) can
	// surface a failure as the command result. The live debounce path discards
	// it after logging because the watcher stays alive and retries next event.
	syncOne := syncer.sync
	onSync := func(key string) {
		_ = syncer.sync(key)
	}

	onChange := func(e watcher.Event) {
		wf, ok := overlays[e.Path]
		if !ok {
			return
		}
		_, _ = fmt.Fprintf(out, "[%s] %s/%s modified — syncing in %s\n",
			e.Time.Format("15:04:05"), wf.name, wf.rel, formatDebounce(debounce))
	}

	w, err := watcher.NewOld(watcher.OldConfig{Debounce: debounce, OnChange: onChange, OnSync: onSync})
	if err != nil {
		return fmt.Errorf("creating watcher: %w", err)
	}

	contributing := make(map[string]struct{})
	for overlay, wf := range overlays {
		if aerr := w.Add(overlay, wf.key); aerr != nil {
			_, _ = fmt.Fprintf(out, "warning: not watching %s/%s: %v\n", wf.name, wf.rel, aerr)
			continue
		}
		contributing[wf.key] = struct{}{}
	}

	// Header.
	keys := make([]string, 0, len(targets))
	for _, t := range targets {
		keys = append(keys, t.key)
	}
	remote := resolveRemote(reg, keys)
	_, _ = fmt.Fprintf(out, "aimd watch • %s → %s\n", machineName, remote)
	watchedCount := len(overlays)
	projectCount := len(contributing)
	if projectCount == 0 {
		projectCount = len(targets)
	}
	_, _ = fmt.Fprintf(out, "watching %d files across %d projects  (debounce: %s)\n",
		watchedCount, projectCount, formatDebounce(debounce))

	// Derive a cancellable context from OS signals. Cancelling ctx (via signal or
	// the parent) makes Run flush pending timers before returning — the graceful
	// shutdown path.
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	runErr := w.Run(sigCtx)

	// Final dirty sweep on shutdown. w.Run's flush only covers projects with a
	// pending debounce timer; a file written just before Ctrl-C can have its
	// fsnotify event still queued (never debounced) when ctx cancellation wins
	// Run's select. Sweep every watched project so any dirty overlay is synced
	// before exit. Projects the flush already synced are clean here and skipped.
	//
	// Unlike the live path, shutdown has no retry: surface dirty-check and sync
	// failures as the command result so a non-zero exit honestly reflects that the
	// promised shutdown sync did not complete.
	var sweepErr error
	for key := range contributing {
		dirty, derr := store.OverlayProjectDirty(storeDir, key)
		if derr != nil {
			_, _ = fmt.Fprintf(out, "[%s] error checking %s: %v\n", time.Now().Format("15:04:05"), key, derr)
			sweepErr = errors.Join(sweepErr, derr)
			continue
		}
		if !dirty {
			continue
		}
		if serr := syncOne(key); serr != nil {
			sweepErr = errors.Join(sweepErr, serr)
		}
	}

	closeErr := w.Close()
	_, _ = fmt.Fprintln(out, "aimd watch stopped")
	return errors.Join(runErr, sweepErr, closeErr)
}

// watchSyncer runs one project sync at a time for the watch command. Its mutex
// serializes the in-process timer goroutines; an exclusive store lock taken per
// sync serializes against other aimd processes.
type watchSyncer struct {
	storeDir     string
	machineName  string
	registryPath string
	byKey        map[string]projectTarget
	dryRun       bool
	out          io.Writer
	mu           sync.Mutex
}

// sync performs one serialized project sync, printing the live-log lines. It
// takes the exclusive store lock for the duration so a concurrent teardown
// (aimd reset) and this watcher never mutate the store at once, and re-validates
// the project against the on-disk registry under that lock so a project
// forgotten since startup is dropped rather than re-committed.
func (s *watchSyncer) sync(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	target, ok := s.byKey[key]
	if !ok {
		return nil
	}

	// If the store is busy (e.g. a reset is running), skip this sync and let the
	// next change retry — the watcher must not die because the store is
	// momentarily in use. A dry-run mutates nothing, so it skips the lock.
	if !s.dryRun {
		release, lockErr := lockStoreExclusive(s.storeDir)
		if lockErr != nil {
			_, _ = fmt.Fprintf(s.out, "[%s] store busy — skipping sync of %s for now\n",
				time.Now().Format("15:04:05"), key)
			return nil
		}
		defer release()
	}

	// Re-validate against the on-disk registry now that the lock is held: the
	// startup snapshot can be stale. Sync the fresh entry, or drop the project
	// entirely if it is gone — never re-commit state for a reset project.
	freshReg, rerr := registry.LoadOrNew(s.registryPath)
	if rerr != nil {
		_, _ = fmt.Fprintf(s.out, "[%s] error reloading registry: %v\n", time.Now().Format("15:04:05"), rerr)
		return fmt.Errorf("reloading registry: %w", rerr)
	}
	proj := freshReg.Projects[key]
	if proj == nil {
		_, _ = fmt.Fprintf(s.out, "[%s] %s is no longer tracked — skipping\n", time.Now().Format("15:04:05"), key)
		return nil
	}
	name := proj.DisplayName
	if name == "" {
		name = filepath.Base(target.root)
	}
	localPath := target.root
	if m, ok := proj.Machines[s.machineName]; ok && m.LocalPath != "" {
		localPath = m.LocalPath
	}
	_, _ = fmt.Fprintf(s.out, "[%s] ↑ syncing %s...\n", time.Now().Format("15:04:05"), name)
	if serr := syncProject(s.storeDir, key, name, proj, s.machineName, localPath, s.registryPath, s.dryRun, s.out); serr != nil {
		_, _ = fmt.Fprintf(s.out, "[%s] error syncing %s: %v\n", time.Now().Format("15:04:05"), name, serr)
		return serr
	}
	return nil
}

// collectOverlays builds the set of watchable overlay files keyed by their
// cleaned absolute path, plus a key→target index for OnSync lookups. Overlay
// files whose parent directory does not exist are skipped with a warning
// (watcher.Add needs the parent dir to exist).
func collectOverlays(storeDir string, reg *registry.Registry, targets []projectTarget, out io.Writer) (map[string]watchFile, map[string]projectTarget) {
	overlays := make(map[string]watchFile)
	byKey := make(map[string]projectTarget)
	for _, t := range targets {
		byKey[t.key] = t
		proj := reg.Projects[t.key]
		if proj == nil {
			continue
		}
		name := proj.DisplayName
		if name == "" {
			name = filepath.Base(t.root)
		}
		for _, tf := range proj.Tracked {
			overlay := filepath.Clean(filepath.Join(storeDir, "repos", t.key, tf.Path))
			if abs, aerr := filepath.Abs(overlay); aerr == nil {
				overlay = filepath.Clean(abs)
			}
			if _, serr := os.Stat(filepath.Dir(overlay)); serr != nil {
				_, _ = fmt.Fprintf(out, "warning: skipping %s/%s — overlay directory missing\n", name, tf.Path)
				continue
			}
			overlays[overlay] = watchFile{key: t.key, rel: tf.Path, name: name}
		}
	}
	return overlays, byKey
}

// formatDebounce renders a debounce duration compactly: whole minutes as "5m",
// whole seconds under a minute as "30s", otherwise time.Duration's own string.
func formatDebounce(d time.Duration) string {
	switch {
	case d >= time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d > 0 && d < time.Minute && d%time.Second == 0:
		return fmt.Sprintf("%ds", int(d/time.Second))
	default:
		return d.String()
	}
}

func init() {
	watchCmd.Flags().BoolVar(&watchAll, "all", false, "Watch all registered projects, not just the current one")
	watchCmd.Flags().IntVar(&watchDebounce, "debounce", 300, "Quiet period in seconds before syncing after a change")
	rootCmd.AddCommand(watchCmd)
}
