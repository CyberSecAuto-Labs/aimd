package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// launchd is the service manager of macOS.
type launchd struct{}

func (launchd) render(name string, d Definition) []byte {
	var b bytes.Buffer
	text := func(s string) string {
		var x bytes.Buffer
		_ = xml.EscapeText(&x, []byte(s)) // a buffer takes everything
		return x.String()
	}
	b.WriteString(xml.Header + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- ` + mark + ` -->
<plist version="1.0">
<dict>
`)
	key := func(k, value string) { fmt.Fprintf(&b, "\t<key>%s</key>\n\t%s\n", k, value) }
	str := func(s string) string { return "<string>" + text(s) + "</string>" }
	key("Label", str(name))
	args := "<array>\n"
	for _, a := range append([]string{d.Program}, d.Args...) {
		args += "\t\t" + str(a) + "\n"
	}
	key("ProgramArguments", args+"\t</array>")
	env := "<dict>\n"
	for _, k := range slices.Sorted(maps.Keys(d.Env)) {
		env += "\t\t<key>" + text(k) + "</key>\n\t\t" + str(d.Env[k]) + "\n"
	}
	key("EnvironmentVariables", env+"\t</dict>")
	key("RunAtLoad", "<true/>")
	key("KeepAlive", "<true/>")
	key("ExitTimeOut", fmt.Sprintf("<integer>%d</integer>", int(stopLimit.Seconds())))
	key("Umask", fmt.Sprintf("<integer>%d</integer>", 0o077))
	if d.Log != "" {
		key("StandardOutPath", str(d.Log))
		key("StandardErrorPath", str(d.Log))
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func (launchd) program(definition []byte) string {
	m := firstArgument.FindSubmatch(definition)
	if m == nil {
		return ""
	}
	return html.UnescapeString(string(m[1]))
}

// firstArgument matches what render writes, which needs no reader for all of XML.
var firstArgument = regexp.MustCompile(`<key>ProgramArguments</key>\s*<array>\s*<string>([^<]*)</string>`)

// domain is where the services of the user live who is logged in at the screen.
func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func (launchd) load(name, path string) error {
	_, err := run("launchctl", "bootstrap", domain(), path)
	if err == nil {
		return nil
	}
	// The user may have switched it off at some time. Now they want it.
	if _, err := run("launchctl", "enable", domain()+"/"+name); err != nil {
		return err
	}
	_, err = run("launchctl", "bootstrap", domain(), path)
	return err
}

func (l launchd) unload(name string) error {
	if _, loaded, err := l.print(name); err != nil || !loaded {
		return err
	}
	_, failed := run("launchctl", "bootout", domain()+"/"+name)
	// It returns before the program has ended.
	for end := time.Now().Add(stopLimit + 10*time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, loaded, err := l.print(name); err != nil || !loaded {
			return err
		}
		if time.Now().After(end) {
			return errors.Join(errors.New("the service does not stop"), failed)
		}
	}
}

// enabled does not ask whether the user has switched the service off by hand, because
// launchctl says that only in a text for people.
func (launchd) enabled(string) bool { return true }

func (launchd) removed(string) error { return nil }

func (l launchd) pid(name string) (int, error) {
	out, loaded, err := l.print(name)
	if err != nil || !loaded {
		return 0, err
	}
	m := pidLine.FindStringSubmatch(out)
	if m == nil {
		return 0, nil
	}
	pid, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, fmt.Errorf("reading what launchctl says: %w", err)
	}
	return pid, nil
}

// pidLine is the service's own line. Others are indented further.
var pidLine = regexp.MustCompile(`(?m)^\tpid = (\d+)$`)

// notLoaded is how launchctl exits if there is no such service.
const notLoaded = 113

// print describes a service.
func (launchd) print(name string) (out string, loaded bool, err error) {
	out, err = run("launchctl", "print", domain()+"/"+name)
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == notLoaded {
		return "", false, nil
	}
	return out, err == nil && strings.TrimSpace(out) != "", err
}
