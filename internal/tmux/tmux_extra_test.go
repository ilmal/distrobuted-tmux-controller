package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Quote builds remote ssh command lines. Anything it fails to quote correctly
// is either a broken attach or, worse, shell injection on the remote host.
func TestQuote(t *testing.T) {
	cases := []struct{ in, want string }{
		{"probe-a", "probe-a"},
		{"web", "web"},
		{"a_b.c:d@e/f=g", "a_b.c:d@e/f=g"},   // every allowed punctuation char
		{"", "''"},
		{"a b", "'a b'"},                      // space
		{"a;rm -rf x", "'a;rm -rf x'"},        // shell metacharacters
		{"$(whoami)", "'$(whoami)'"},          // command substitution
		{"a`id`b", "'a`id`b'"},                // backticks
		{"it's", `'it'\''s'`},                 // embedded single quote escaped
		{"x\ny", "'x\ny'"},
	}
	for _, c := range cases {
		if got := Quote(c.in); got != c.want {
			t.Errorf("Quote(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Sanitize strips escape sequences and control characters before a preview goes
// over the wire and is rendered in another terminal.
func TestSanitize(t *testing.T) {
	in := "\x1b[31mred\x1b[0m text\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\\x07\x00\x7f end"
	got := Sanitize(in)
	for _, bad := range []string{"\x1b", "\x07", "\x00", "\x7f", "[31m"} {
		if strings.Contains(got, bad) {
			t.Errorf("Sanitize left %q in %q", bad, got)
		}
	}
	if !strings.Contains(got, "red") || !strings.Contains(got, "link") {
		t.Errorf("Sanitize dropped visible text: %q", got)
	}
}

// tmux >= 3.3 escapes the 0x1f field separator in -F output as the literal text
// `\037`. If List() does not normalize it, every row parses as one field and the
// host silently reports zero sessions. This is that regression test.
func TestListNormalizesEscapedSeparator(t *testing.T) {
	// A row using the literal backslash-0-3-7 escape, as tmux 3.3+ emits it.
	row := `s1\0371\0371700000000\0371700000100\037green\037tag1\037title1`
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' '" + row + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	sessions, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("parsed %d sessions, want 1 (separator normalize regression)", len(sessions))
	}
	s := sessions[0]
	if s.Name != "s1" || !s.Attached || s.Color != "green" || s.Tag != "tag1" || s.Title != "title1" {
		t.Errorf("session = %+v", s)
	}
	if s.Created != 1700000000 || s.Activity != 1700000100 {
		t.Errorf("timestamps = %d/%d", s.Created, s.Activity)
	}
}

// A short/garbage line is skipped rather than crashing the whole heartbeat.
func TestListSkipsMalformedLines(t *testing.T) {
	dir := t.TempDir()
	// One good row and one truncated row (too few fields).
	good := strings.Join([]string{"ok", "0", "1", "1", "", "", ""}, "\x1f")
	script := "#!/bin/sh\nprintf '%s\\nbad\\037row\\n' '" + good + "'\n"
	os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	sessions, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Name != "ok" {
		t.Errorf("sessions = %+v, want just the good row", sessions)
	}
}
