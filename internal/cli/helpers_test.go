package cli

import (
	"io"
	"strings"
	"testing"
	"time"
)

func TestReadRawLineSharesBufferedInput(t *testing.T) {
	c := &CLI{in: strings.NewReader("one\ntwo\nthree"), out: io.Discard, errOut: io.Discard}
	for _, want := range []string{"one", "two", "three"} {
		got, err := c.readRawLine()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	if _, err := c.readRawLine(); err == nil {
		t.Fatal("expected EOF error after input is exhausted")
	}
}

func TestReadSecretNonTTY(t *testing.T) {
	c := &CLI{in: strings.NewReader("secret-value\n"), out: io.Discard, errOut: io.Discard}
	got, err := c.readSecret("密码: ", false)
	if err != nil {
		t.Fatal(err)
	}
	if got != "secret-value" {
		t.Fatalf("secret = %q", got)
	}
	empty := &CLI{in: strings.NewReader("\n"), out: io.Discard, errOut: io.Discard}
	if _, err := empty.readSecret("密码: ", false); err == nil {
		t.Fatal("empty password should be rejected")
	}
}

func TestConfirm(t *testing.T) {
	cases := []struct {
		input string
		def   bool
		want  bool
	}{
		{"y\n", false, true},
		{"no\n", true, false},
		{"\n", true, true},
		{"\n", false, false},
	}
	for _, tc := range cases {
		c := &CLI{in: strings.NewReader(tc.input), out: io.Discard, errOut: io.Discard}
		got, err := c.confirm("继续？", tc.def)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("input %q default %v: got %v, want %v", tc.input, tc.def, got, tc.want)
		}
	}
}

func TestParseDurationArg(t *testing.T) {
	cases := map[string]time.Duration{
		"30d": 30 * 24 * time.Hour,
		"2w":  14 * 24 * time.Hour,
		"12h": 12 * time.Hour,
		"90m": 90 * time.Minute,
		"45s": 45 * time.Second,
	}
	for input, want := range cases {
		got, err := parseDurationArg(input)
		if err != nil {
			t.Errorf("%s: %v", input, err)
			continue
		}
		if got != want {
			t.Errorf("%s = %s, want %s", input, got, want)
		}
	}
	if _, err := parseDurationArg("tomorrow"); err == nil {
		t.Fatal("expected error for invalid duration")
	}
}

func TestParseTimeArg(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if got, err := parseTimeArg("", now); err != nil || got != nil {
		t.Fatalf("empty: %v %v", got, err)
	}
	if got, err := parseTimeArg("30d", now); err != nil || got == nil ||
		!got.Equal(now.Add(-30*24*time.Hour)) {
		t.Fatalf("30d: %v %v", got, err)
	}
	if got, err := parseTimeArg("2026-01-02", now); err != nil || got == nil ||
		!got.Equal(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("date: %v %v", got, err)
	}
	if got, err := parseTimeArg("2026-01-02T03:04:05Z", now); err != nil || got == nil ||
		!got.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("rfc3339: %v %v", got, err)
	}
	if _, err := parseTimeArg("not-a-date", now); err == nil {
		t.Fatal("expected error for invalid time")
	}
}

func TestNormalizeServerURL(t *testing.T) {
	cases := []struct {
		input    string
		wantURL  string
		wantAddr string
	}{
		{"192.168.1.2:7443", "https://192.168.1.2:7443", "192.168.1.2:7443"},
		{"https://example.test", "https://example.test:7443", "example.test:7443"},
		{"https://[::1]:7443", "https://[::1]:7443", "[::1]:7443"},
		{"https://example.test/path", "https://example.test:7443", "example.test:7443"},
	}
	for _, tc := range cases {
		u, addr, err := normalizeServerURL(tc.input)
		if err != nil {
			t.Errorf("%s: %v", tc.input, err)
			continue
		}
		if u != tc.wantURL || addr != tc.wantAddr {
			t.Errorf("%s => %q %q, want %q %q", tc.input, u, addr, tc.wantURL, tc.wantAddr)
		}
	}
	for _, input := range []string{"", "http://example.test", "https://"} {
		if _, _, err := normalizeServerURL(input); err == nil {
			t.Errorf("%q should be rejected", input)
		}
	}
}

func TestNormalizeFingerprint(t *testing.T) {
	if got := normalizeFingerprint("aa:bb: cc-de"); got != "AABBCCDE" {
		t.Fatalf("normalized = %q", got)
	}
}

func TestValidatePasswordClient(t *testing.T) {
	if err := validatePasswordClient("short"); err == nil {
		t.Fatal("short password accepted")
	}
	if err := validatePasswordClient("LongEnough123"); err != nil {
		t.Fatal(err)
	}
}

func TestMapToValues(t *testing.T) {
	values := mapToValues(map[string]string{"a": "1", "b": ""})
	if values.Get("a") != "1" || values.Get("b") != "" {
		t.Fatalf("values = %v", values)
	}
}

func TestRootHasExpectedCommands(t *testing.T) {
	root := NewRoot()
	want := []string{
		"join", "login", "logout", "status", "whoami", "passwd",
		"repos", "sync", "commits", "directions", "bugs", "memos",
		"items", "board", "members", "invites", "audit", "settings", "server",
	}
	have := map[string]bool{}
	for _, cmd := range root.Commands() {
		have[cmd.Name()] = true
	}
	for _, name := range want {
		if !have[name] {
			t.Errorf("missing root command %q", name)
		}
	}
}
