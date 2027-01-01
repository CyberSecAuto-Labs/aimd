package service

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// systemd is the service manager of most Linux systems, here the part that belongs to
// one user.
type systemd struct{}

func (systemd) render(_ string, d Definition) []byte {
	var b bytes.Buffer
	b.WriteString("# " + mark + `
[Unit]
Description=aimd: save private AI context files
StartLimitIntervalSec=0

[Service]
ExecStart=`)
	words := append([]string{d.Program}, d.Args...)
	if slices.ContainsFunc(words, func(w string) bool { return strings.Contains(w, "$") }) {
		words[0] = ":" + words[0] // no variables in this command; older systems do not know this sign
	}
	for i, w := range words {
		words[i] = quote(w)
	}
	b.WriteString(strings.Join(words, " ") + "\n")
	for _, k := range slices.Sorted(maps.Keys(d.Env)) {
		b.WriteString("Environment=" + quote(k+"="+d.Env[k]) + "\n")
	}
	fmt.Fprintf(&b, `Restart=always
RestartSec=5
TimeoutStopSec=%d
UMask=0077

[Install]
WantedBy=default.target
`, int(stopLimit.Seconds()))
	return b.Bytes()
}

var (
	quoted   = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%")
	unquoted = strings.NewReplacer(`\\`, `\`, `\"`, `"`, "%%", "%")
)

// quote writes a word so that systemd reads it unchanged.
func quote(s string) string { return `"` + quoted.Replace(s) + `"` }

func (systemd) program(definition []byte) string {
	_, line, found := strings.Cut(string(definition), "\nExecStart=\"")
	if !found {
		return ""
	}
	line, _, _ = strings.Cut(line, "\n")
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '"':
			return strings.TrimPrefix(unquoted.Replace(line[:i]), ":")
		}
	}
	return ""
}

func (systemd) load(name, _ string) error {
	for _, args := range [][]string{{"daemon-reload"}, {"enable", unit(name)}, {"restart", unit(name)}} {
		if _, err := run("systemctl", append([]string{"--user"}, args...)...); err != nil {
			return err
		}
	}
	return nil
}

func (s systemd) unload(name string) error {
	pid, err := s.pid(name)
	if err != nil || pid == 0 && !s.enabled(name) {
		return err
	}
	_, err = run("systemctl", "--user", "disable", "--now", unit(name))
	return err
}

func (systemd) enabled(name string) bool {
	_, err := run("systemctl", "--user", "is-enabled", "--quiet", unit(name))
	return err == nil
}

func (systemd) removed(string) error {
	_, err := run("systemctl", "--user", "daemon-reload")
	return err
}

func (systemd) pid(name string) (int, error) {
	out, err := run("systemctl", "--user", "show", "--property=MainPID", "--value", unit(name))
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("reading what systemctl says: %w", err)
	}
	return pid, nil
}

func unit(name string) string { return name + ".service" }
