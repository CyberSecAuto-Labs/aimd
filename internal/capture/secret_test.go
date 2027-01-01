package capture_test

import (
	"slices"
	"testing"

	"github.com/CyberSecAuto-Labs/aimd/internal/capture"
)

// block returns a private key block. Its parts are joined here so that scanners do
// not take this file for a leaked key.
func block(kind, body string) string {
	return "-----BEGIN " + kind + "PRIVATE KEY-----\n" + body + "\n-----END " + kind + "PRIVATE KEY-----\n"
}

func TestSecretNames(t *testing.T) {
	t.Parallel()
	for _, p := range []string{".env", "a/.env", ".env.local", ".env.production", ".ENV", "id_rsa", "keys/id_rsa", "x.pem", "x.key", "x.p12", "X.PEM"} {
		if likely, _ := capture.Secret(p, nil); !likely {
			t.Errorf("%s is not a likely secret", p)
		}
	}
	for _, p := range []string{".env.example", "keyboard.md", "env.md", "id_rsa.pub", "key", "pem", "a.keys", ".environment", ".env/readme.md"} {
		if likely, _ := capture.Secret(p, []byte("PRIVATE KEY")); likely {
			t.Errorf("%s is a likely secret", p)
		}
	}
	seen := map[string]bool{}
	for _, content := range []string{
		block("", "a"), block("RSA ", "a"), block("OPENSSH ", "a"), block("ENCRYPTED ", "a"), block("", "b"),
		"text\n" + block("", "a") + block("", "c"), "-----BEGIN PGP " + "PRIVATE KEY BLOCK-----\nx\n-----END PGP " + "PRIVATE KEY BLOCK-----",
		"-----BEGIN " + "PRIVATE KEY-----\ncut off",
	} {
		likely, sum := capture.Secret("notes.md", []byte(content))
		if !likely || sum == "" || seen[sum] {
			t.Errorf("%q: likely %v, block %q", content, likely, sum)
		}
		seen[sum] = true
	}
	_, one := capture.Secret("notes.md", []byte("before "+block("", "a")))
	if _, two := capture.Secret("notes.md", []byte("other text "+block("", "a")+" after")); one != two {
		t.Error("text around the same block changes its sum")
	}
}

func TestRefusedSecretNeverStored(t *testing.T) {
	t.Parallel()
	p := newProject(t, "notes/")
	p.write("notes/.env=token", "notes/a")
	ask := &answers{secret: map[string]bool{"notes/.env": false}}
	r := p.save(ask)
	wantAsked(t, ask, "secret notes/.env")
	wantReasons(t, "Skipped", r.Skipped, reasons{"notes/.env": capture.Refused})
	wantReasons(t, "Held", r.Held, nil)
	p.want(r.Files, "notes/a")
	// The answer is remembered.
	ask = &answers{}
	r = p.save(ask)
	wantAsked(t, ask)
	wantReasons(t, "Skipped", r.Skipped, reasons{"notes/.env": capture.Refused})
	if slices.Contains(p.written, "token") {
		t.Error("the refused content was stored")
	}
}

func TestUnansweredSecretKeepsLastVersion(t *testing.T) {
	t.Parallel()
	p := newProject(t, "notes/")
	p.write("notes/a", "notes/b=plain")
	p.save(nil)
	p.write("notes/b="+block("", "x"), "notes/a=new", "notes/c")
	r := p.save(nil) // nobody to ask
	wantReasons(t, "Held", r.Held, reasons{"notes/b": capture.LikelySecret})
	p.want(r.Files, "notes/a=new", "notes/b=plain", "notes/c")
	if len(r.Deleted) != 0 {
		t.Errorf("deleted = %q", r.Deleted)
	}
	for _, w := range p.written {
		if likely, _ := capture.Secret("x", []byte(w)); likely {
			t.Error("the unanswered secret was stored")
		}
	}
}

func TestApprovedSecretIsSaved(t *testing.T) {
	t.Parallel()
	p := newProject(t, ".env")
	p.write(".env=1")
	p.save(&answers{secret: map[string]bool{".env": true}})
	p.write(".env=2")
	ask := &answers{}
	r := p.save(ask)
	wantAsked(t, ask)
	p.want(r.Files, ".env=2")
}

func TestAnswerForgottenAfterDelete(t *testing.T) {
	t.Parallel()
	p := newProject(t, "notes/")
	p.write("notes/.env=1", "notes/a")
	p.save(&answers{secret: map[string]bool{"notes/.env": true}})
	p.remove("notes/.env")
	r := p.save(nil)
	if len(r.Answers) != 0 {
		t.Errorf("answers = %v", r.Answers)
	}
	p.write("notes/.env=1")
	ask := &answers{}
	p.save(ask)
	wantAsked(t, ask, "secret notes/.env")
}

func TestChangedKeyBlockAsksAgain(t *testing.T) {
	t.Parallel()
	p := newProject(t, "k.md", ".env")
	p.write("k.md="+block("", "one"), ".env=A=1")
	ask := &answers{secret: map[string]bool{"k.md": true, ".env": true}}
	p.save(ask)
	p.write("k.md=more text " + block("", "one"))
	ask.asked = nil
	p.save(ask)
	wantAsked(t, ask)
	p.write("k.md="+block("", "two"), ".env="+block("", "three"))
	p.save(ask)
	wantAsked(t, ask, "secret k.md", "secret .env")
	p.want(p.last, "k.md="+block("", "two"), ".env="+block("", "three"))
}

// What was checked for secrets is what gets stored, not what the file holds later.
func TestCheckedContentIsWhatIsSaved(t *testing.T) {
	p := newProject(t, "notes/")
	p.write("notes/a=harmless")
	reads := 0
	p.onRead = func() {
		if reads++; reads == 2 {
			p.write("notes/a=" + block("", "x"))
		}
	}
	p.want(p.save(nil).Files, "notes/a=harmless")
	if len(p.written) != 1 {
		t.Errorf("stored %q", p.written)
	}
	p.onRead = nil
	p.write("notes/a=" + block("", "x"))
	wantReasons(t, "Held", p.save(nil).Held, reasons{"notes/a": capture.LikelySecret})
}
