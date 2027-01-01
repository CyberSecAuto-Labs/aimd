// Package notify shows desktop notifications.
package notify

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/CyberSecAuto-Labs/aimd/internal/output"
)

// script shows what it is given as arguments, so that no text can become a part of it.
var script = []string{
	"on run argv",
	"display notification (item 2 of argv) with title (item 1 of argv)",
	"end run",
}

// markup escapes what desktops on Linux would take for formatting.
var markup = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// Send shows a notification. It fails if the system has no program for that.
func Send(title, text string) error { return send(runtime.GOOS, title, text) }

func send(system, title, text string) error {
	title, text = output.Line(title), output.Line(text)
	name, args := "notify-send", []string{"--app-name=aimd", "--", title, markup.Replace(text)}
	if system == "darwin" {
		name, args = "osascript", nil
		for _, line := range script {
			args = append(args, "-e", line)
		}
		args = append(args, title, text)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil { //nolint:gosec // fixed programs, and never through a shell
		return fmt.Errorf("showing a notification: %w %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
