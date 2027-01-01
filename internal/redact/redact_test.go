package redact

import "testing"

func TestURL(t *testing.T) {
	cases := map[string]string{
		"https://user:tok@github.com/o/r.git": "https://github.com/o/r.git",
		"https://tok@github.com/o/r.git":      "https://github.com/o/r.git",
		"https://u:p@ss@host/o/r":             "https://host/o/r",
		"https://u:p@host":                    "https://host",
		"https://host/o/r@v1":                 "https://host/o/r@v1",
		"ssh://git:pw@host:22/o/r":            "ssh://git@host:22/o/r",
		"ssh://git@host/o/r":                  "ssh://git@host/o/r",
		"git@github.com:o/r.git":              "git@github.com:o/r.git",
		"/srv/a@b/store.git":                  "/srv/a@b/store.git",
		"":                                    "",
		"HTTPS://tok@host/o/r":                "HTTPS://host/o/r",
		"https://host/o/r?token=tok":          "https://host/o/r",
		"https://u:p@host/o/r.git#tok":        "https://host/o/r.git",
		"ftps://u:p@host/o/r?x":               "ftps://host/o/r",
		"foo::https://u:p@host/r":             "foo::https://host/r",
		"file:///srv/a#b":                     "file:///srv/a#b",
	}
	for in, want := range cases {
		if got := URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestText(t *testing.T) {
	in := "fatal: unable to access 'https://u:tok@h/r.git/': no\nsee https://h/x and mail a@b.c"
	want := "fatal: unable to access 'https://h/r.git/': no\nsee https://h/x and mail a@b.c"
	if got := Text(in); got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	if got := Text("unable to access 'HTTPS://h/r?token=tok/': no"); got != "unable to access 'HTTPS://h/r': no" {
		t.Errorf("Text = %q", got)
	}
}
