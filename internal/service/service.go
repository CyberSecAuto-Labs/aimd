// Package service keeps a program running in the background for one user, through
// launchd on macOS and systemd on Linux.
package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CyberSecAuto-Labs/aimd/internal/home"
)

// stopLimit is how long the program may take to end. aimd needs up to 15 seconds for a
// last save, and launchd would otherwise kill it after 5.
const stopLimit = 30 * time.Second

// mark is in every definition that aimd wrote.
const mark = "Written by aimd service start. aimd service stop removes it."

// ErrUnsupported means that this system has neither launchd nor systemd.
var ErrUnsupported = errors.New("this system has no service manager that aimd knows; run `aimd watch` instead")

// Definition says what to run.
type Definition struct {
	Program string
	Args    []string
	Env     map[string]string
	Log     string // where the output goes, "" for the system's own log
}

// State is what the system says about a service.
type State struct {
	Installed bool // there is a definition
	AtLogin   bool // the system starts it at the next login
	Running   bool
	PID       int
	Program   string
}

// Service is one background service of this user.
type Service struct {
	name, path, log string
	sys             system
}

// system is the service manager.
type system interface {
	render(name string, d Definition) []byte
	// program returns the program of a definition, "" if it has none.
	program(definition []byte) string
	load(name, path string) error
	// unload stops a service and waits for its end. It may be stopped already.
	unload(name string) error
	// enabled reports whether a service with a definition starts at login.
	enabled(name string) bool
	// removed is called after the definition is gone.
	removed(name string) error
	// pid is 0 if the service does not run.
	pid(name string) (int, error)
}

// For returns the service for aimd's folder. Each folder has its own, so that several
// do not get in each other's way.
func For(dir string) (*Service, error) { return on(runtime.GOOS, dir) }

func on(goos, dir string) (*Service, error) {
	user, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("finding your home folder: %w", err)
	}
	name := "aimd"
	if dir = filepath.Clean(dir); dir != filepath.Join(user, ".aimd") {
		name += fmt.Sprintf("-%x", sha256.Sum256([]byte(dir)))[:9]
	}
	switch goos {
	case "darwin":
		return &Service{
			name: "com." + name, sys: launchd{},
			path: filepath.Join(user, "Library", "LaunchAgents", "com."+name+".plist"),
			log:  filepath.Join(user, "Library", "Logs", name+".log"),
		}, nil
	case "linux":
		if _, err := exec.LookPath("systemctl"); err != nil {
			return nil, ErrUnsupported
		}
		conf := os.Getenv("XDG_CONFIG_HOME")
		if !filepath.IsAbs(conf) {
			conf = filepath.Join(user, ".config")
		}
		return &Service{name: name, path: filepath.Join(conf, "systemd", "user", name+".service"), sys: systemd{}}, nil
	}
	return nil, ErrUnsupported
}

// Name is how the system calls the service.
func (s *Service) Name() string { return s.name }

// Path is the file with the definition.
func (s *Service) Path() string { return s.path }

// LogPath is a file for the output, "" if the system keeps it.
func (s *Service) LogPath() string { return s.log }

// Render returns the definition as it is written to Path.
func (s *Service) Render(d Definition) []byte { return s.render(d) }

func (s *Service) render(d Definition) []byte { return s.sys.render(s.name, d) }

// Ours reports whether there is a definition, and whether aimd wrote it.
func (s *Service) Ours() (exists, ours bool, err error) {
	b, err := s.read()
	return b != nil, strings.Contains(string(b), mark), err
}

func (s *Service) read() ([]byte, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(s.path); err == nil {
			return []byte{}, nil // a link to nowhere
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the service: %w", err)
	}
	return append([]byte{}, b...), nil
}

// Start runs the program now, after every login, and again whenever it ends. If the
// service runs already, it is started again with this definition.
func (s *Service) Start(d Definition) error {
	if err := s.Check(d); err != nil {
		return err
	}
	if err := s.sys.unload(s.name); err != nil {
		return err
	}
	if s.log != "" {
		if _, err := os.Stat(s.log); errors.Is(err, os.ErrNotExist) {
			if err := home.WriteFile(s.log, nil); err != nil { // only the user may read it
				return fmt.Errorf("starting a log: %w", err)
			}
		}
	}
	err := home.WriteFile(s.path, s.render(d))
	if err == nil {
		err = s.sys.load(s.name, s.path)
	}
	if err != nil {
		// Otherwise it would run after the next login, in spite of this error.
		return errors.Join(err, s.Stop())
	}
	return nil
}

// Stop ends the service, waits for it, and removes the definition.
func (s *Service) Stop() error {
	if err := s.sys.unload(s.name); err != nil {
		return err
	}
	b, err := s.read()
	if err != nil || b == nil {
		return err
	}
	if err := home.Remove(s.path); err != nil {
		return fmt.Errorf("removing the service: %w", err)
	}
	return s.sys.removed(s.name)
}

// State asks the system about the service. If that gives no answer, the error comes with
// what the definition says.
func (s *Service) State() (State, error) {
	b, err := s.read()
	if err != nil {
		return State{}, err
	}
	st := State{Installed: b != nil, Program: s.sys.program(b)}
	if st.PID, err = s.sys.pid(s.name); err != nil {
		return st, err
	}
	st.Running = st.PID != 0
	st.AtLogin = st.Installed && s.sys.enabled(s.name)
	return st, nil
}

// Check refuses what cannot be written down safely: a line break would start another
// setting in a systemd file, and XML has no way to write most control characters.
func (s *Service) Check(d Definition) error {
	if _, ok := s.sys.(systemd); ok && strings.ContainsAny(d.Program, `"'\`) {
		return fmt.Errorf("systemd cannot run %s, because of the quote or backslash in its path; move aimd somewhere else", d.Program)
	}
	all := append([]string{d.Program, d.Log}, d.Args...)
	for k, v := range d.Env {
		all = append(all, k, v)
	}
	for _, v := range all {
		if !utf8.ValidString(v) || strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return fmt.Errorf("%q cannot be used in a service, because of characters that are not text", v)
		}
	}
	return nil
}

// run runs a command of the service manager.
func run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), stopLimit+15*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...) //nolint:gosec // launchctl or systemctl, and never through a shell
	out, err := c.Output()
	if err != nil {
		text := ""
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			text = strings.TrimSpace(string(exit.Stderr))
		}
		return string(out), fmt.Errorf("%s %s: %w %s", name, args[0], err, text)
	}
	return string(out), nil
}
