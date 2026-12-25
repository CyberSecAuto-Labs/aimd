package output

import (
	"bytes"
	"fmt"
	"os"
	"testing"
)

func TestSafeWriter(t *testing.T) {
	cases := map[string]string{
		"✓ plain\ttext\n":               "✓ plain\ttext\n",
		"\x1b[32m✓\x1b[0m ok\n":         "\x1b[32m✓\x1b[0m ok\n",
		"a\x1b]0;title\x07b\x1b[2Jc\rd": "a?]0;title?b?[2Jc?d",
		"c1\u009b2J rtl\u202egpj":       "c1?2J rtl?gpj",
		"to https://u:tok@h/r.git\n":    "to https://h/r.git\n",
		"bad\x9bbyte":                   "bad\ufffdbyte",
	}
	for in, want := range cases {
		var buf bytes.Buffer
		n, err := fmt.Fprint(NewSafeWriter(&buf), in)
		if err != nil || n != len(in) {
			t.Errorf("Write(%q) = %d, %v", in, n, err)
		}
		if buf.String() != want {
			t.Errorf("wrote %q, want %q", buf.String(), want)
		}
	}
}

func TestLineReplacesLineBreaks(t *testing.T) {
	if got := Line("app\n✓ forged\t"); got != "app?✓ forged?" {
		t.Errorf("Line = %q", got)
	}
}

func TestTTYDetectionSeesThroughSafeWriter(t *testing.T) {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	if isTTY(NewSafeWriter(null)) != isTTY(null) {
		t.Error("wrapping changed terminal detection")
	}
}
