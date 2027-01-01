package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
	"github.com/CyberSecAuto-Labs/aimd/internal/service"
)

func (a *app) serviceCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "service",
		GroupID: "saving",
		Short:   "Save every project in the background, without a terminal",
		Long: `Run 'aimd watch' in the background, now and after every login. A notification says when
something needs you: it names the project, never a file.

After an upgrade of aimd, the service changes to the new version by itself.`,
		Args: cobra.NoArgs,
	}
	c.AddCommand(
		a.yesFlag(&cobra.Command{
			Use: "start", Short: "Start the service, or start it again", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error { return a.serviceStart() },
		}),
		a.yesFlag(&cobra.Command{
			Use: "stop", Short: "Save what is waiting, then turn the service off until the next start", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error { return a.serviceStop() },
		}),
		&cobra.Command{
			Use: "status", Short: "Show whether the service runs, and where its log is", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error { return a.serviceStatus() },
		},
	)
	return c
}

func (a *app) serviceStart() error {
	e, err := a.openToWrite()
	if err != nil {
		return err
	}
	if _, err := e.Projects(); err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	s, err := service.For(a.home)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	d, err := a.definition(s)
	if err != nil {
		return err
	}
	if a.dryRun {
		a.ok("Would write %s and start it:", s.Path())
		_, _ = fmt.Fprintf(a.Out, "\n%s\n", s.Render(d))
		return a.dry()
	}
	if yes, err := a.mayReplace(s); err != nil || !yes {
		return err
	}
	if err := s.Start(d); err != nil {
		return fmt.Errorf("starting the service: %w", err)
	}
	if err := a.untilReady(s); err != nil {
		return errors.Join(err, s.Stop())
	}
	a.ok("aimd saves your projects in the background now, and after every login")
	a.info("log: %s", logOf(s))
	return nil
}

// definition says how the system has to run aimd.
func (a *app) definition(s *service.Service) (service.Definition, error) {
	program, err := a.program()
	if err != nil {
		return service.Definition{}, err
	}
	d := service.Definition{Program: program, Args: []string{"watch", "--service"}, Log: s.LogPath(),
		// The system's own PATH is short. Git or its sign-in helpers may not be on it. It
		// may also have another AIMD_HOME.
		Env: map[string]string{"PATH": os.Getenv("PATH"), "AIMD_HOME": a.home}}
	if d.Log != "" {
		d.Args = append(d.Args, "--log", d.Log)
	}
	if a.store != filepath.Join(a.home, "store") {
		d.Args = append(d.Args, "--store", a.store)
	}
	return d, s.Check(d) //nolint:wrapcheck // says what is wrong
}

// program returns the path of aimd as the user's shell finds it. Package managers keep
// that one in place, while the folder of one version goes away with an upgrade.
func (a *app) program() (string, error) {
	if a.Program != "" {
		return a.Program, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("finding aimd: %w", err)
	}
	if strings.Contains(exe, "/go-build") {
		return "", errors.New("this aimd is only built for one run; install it first")
	}
	if found, err := exec.LookPath("aimd"); err == nil && filepath.IsAbs(found) && sameFile(exe, found) {
		return found, nil
	}
	return exe, nil
}

func sameFile(a, b string) bool {
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(fa, fb)
}

// mayReplace asks before a definition is changed or removed that somebody else wrote.
func (a *app) mayReplace(s *service.Service) (bool, error) {
	exists, ours, err := s.Ours()
	if err != nil || !exists || ours {
		return err == nil, err //nolint:wrapcheck // says what happened
	}
	return a.mustConfirm(fmt.Sprintf("%s was not written by aimd. Replace or remove it?", s.Path()))
}

// untilReady waits until the service says that it watches.
func (a *app) untilReady(s *service.Service) error {
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		st, err := s.State()
		if err != nil {
			return err //nolint:wrapcheck // says what happened
		}
		now, err := home.LoadRunning(a.home)
		if err != nil {
			return err //nolint:wrapcheck // says what happened
		}
		if st.Running && st.PID == now.PID && now.Problem == "" {
			return nil
		}
	}
	why := "see " + logOf(s)
	if line := lastLine(s.LogPath()); line != "" {
		why = line
	}
	return fmt.Errorf("the service does not keep running, so it is off again: %s", why)
}

func lastLine(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return lines[len(lines)-1]
}

func logOf(s *service.Service) string {
	if s.LogPath() != "" {
		return s.LogPath()
	}
	return "journalctl --user -u " + s.Name()
}

func (a *app) serviceStop() error {
	s, err := service.For(a.home)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	st, err := s.State()
	if err != nil {
		return err //nolint:wrapcheck // says what happened
	}
	if !st.Installed && !st.Running {
		a.plain("The service is off already")
		return nil
	}
	if a.dryRun {
		a.ok("Would stop the service and remove %s", s.Path())
		return a.dry()
	}
	if yes, err := a.mayReplace(s); err != nil || !yes {
		return err
	}
	unsaved, err := a.turnOff(s)
	if err != nil {
		return err
	}
	a.ok("The service is off. Until `aimd service start`, only `aimd save` and `aimd watch` save your files")
	if unsaved != "" {
		a.warn("Its last save failed: %s. Run `aimd save --all`", unsaved)
	}
	return nil
}

// turnOff stops the service. If its last save failed, unsaved says why.
func (a *app) turnOff(s *service.Service) (unsaved string, err error) {
	if err := s.Stop(); err != nil {
		return "", fmt.Errorf("stopping the service: %w", err)
	}
	if last, err := home.LoadRunning(a.home); err == nil {
		unsaved = last.Unsaved
	}
	return unsaved, home.ForgetRunning(a.home) //nolint:wrapcheck // says what happened
}

func (a *app) serviceStatus() error {
	s, err := service.For(a.home)
	if err != nil {
		return err //nolint:wrapcheck // says what to do
	}
	st, err := s.State()
	if err != nil {
		return err //nolint:wrapcheck // says what happened
	}
	now, err := home.LoadRunning(a.home)
	if err != nil {
		return err //nolint:wrapcheck // says what happened
	}
	switch {
	case !st.Installed && !st.Running:
		a.plain("The service is off. `aimd service start` turns it on")
		return nil
	case st.Running && st.PID == now.PID && now.Problem != "":
		a.bad("aimd runs in the background, but cannot save: %s", now.Problem)
	case st.Running && st.PID == now.PID:
		version := ""
		if now.Version != "" {
			version = ", version " + now.Version
		}
		a.ok("aimd saves your projects in the background%s", version)
	default:
		a.bad("the service is set up, but it does not run properly. Its log says why")
	}
	if !st.AtLogin {
		a.warn("It won't start at the next login. Run `aimd service start`")
	}
	a.info("log: %s", logOf(s))
	return nil
}
