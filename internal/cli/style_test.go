package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/creack/pty"
	"golang.org/x/term"
)

func presentationTTY(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		master.Close()
		slave.Close()
	})
	if _, err := term.MakeRaw(int(slave.Fd())); err != nil {
		t.Fatal(err)
	}
	return master, slave
}

func expectTTY(t *testing.T, master, slave *os.File, want string) {
	t.Helper()
	slave.Close()
	data, err := io.ReadAll(master)
	if err != nil && len(data) == 0 {
		t.Fatal(err)
	}
	if got := string(data); got != want {
		t.Fatalf("output:\n%q\nwant:\n%q", got, want)
	}
}

func TestCLIColorPreferences(t *testing.T) {
	_, tty := presentationTTY(t)
	for _, tt := range []struct {
		name, noColor, term string
		args                []string
		pipe, want          bool
	}{
		{name: "terminal", term: "xterm", want: true},
		{name: "piped", term: "xterm", pipe: true},
		{name: "NO_COLOR", term: "xterm", noColor: "1"},
		{name: "dumb terminal", term: "dumb"},
		{name: "no color flag", term: "xterm", args: []string{"--no-color", "version"}},
		{name: "trailing flag", term: "xterm", args: []string{"version", "--no-color"}},
		{name: "JSON flag", term: "xterm", args: []string{"--json", "version"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("NO_COLOR", tt.noColor)
			t.Setenv("TERM", tt.term)
			c := &cli{out: tty}
			if tt.pipe {
				c.out = &bytes.Buffer{}
			}
			if tt.args != nil {
				if err := c.run(tt.args); err != nil {
					t.Fatal(err)
				}
			}
			if got := c.useColor(); got != tt.want {
				t.Fatalf("useColor() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestCLIStatusStyle(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")
	_, tty := presentationTTY(t)
	c := &cli{out: tty}
	for _, tt := range []struct{ input, want string }{
		{"Running", "\x1b[32mRunning\x1b[0m"},
		{"starting", "\x1b[33mstarting\x1b[0m"},
		{"sleeping", "\x1b[33msleeping\x1b[0m"},
		{"offline", "\x1b[31moffline\x1b[0m"},
		{"custom", "custom"},
		{"", ""},
	} {
		if got := c.styleStatus(tt.input); got != tt.want {
			t.Errorf("styleStatus(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
	if got := (&cli{out: io.Discard}).styleStatus("running"); got != "running" {
		t.Errorf("non-TTY styleStatus() = %q", got)
	}
}

func TestCLITableAlignsStyledColumns(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")
	master, tty := presentationTTY(t)
	c := &cli{out: tty}
	rows := []any{
		map[string]any{"name": "東京", "state": "starting", "health": "offline"},
		map[string]any{"name": "Cafe\u0301", "state": "active", "health": "ready"},
	}
	if err := c.printAccess(rows, "name", "state", "health"); err != nil {
		t.Fatal(err)
	}
	expectTTY(t, master, tty, "\x1b[1;2mNAME\x1b[0m  \x1b[1;2mSTATE\x1b[0m     \x1b[1;2mHEALTH\x1b[0m\n"+
		"東京  \x1b[33mstarting\x1b[0m  \x1b[31moffline\x1b[0m\n"+
		"Cafe\u0301  \x1b[32mactive\x1b[0m    \x1b[32mready\x1b[0m\n")
}

func TestCLIObjectFormatting(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")
	master, tty := presentationTTY(t)
	c := &cli{out: tty}
	if err := c.print(map[string]any{"options": []any{map[string]any{"port": 443}}, "status": "ready"}); err != nil {
		t.Fatal(err)
	}
	expectTTY(t, master, tty, "\x1b[1moptions:\x1b[0m [\n           {\n             \"port\": 443\n           }\n         ]\n"+
		"\x1b[1mstatus:\x1b[0m  \x1b[32mready\x1b[0m\n")
}

func TestCLIPresentationPlainAndJSON(t *testing.T) {
	var out bytes.Buffer
	c := &cli{out: &out}
	if err := c.print([]any{}); err != nil || out.String() != "ID  NAME  STATUS  HOST\n" {
		t.Fatalf("empty records = %q (%v)", out.String(), err)
	}
	out.Reset()
	if err := c.print(map[string]any{}); err != nil || out.Len() != 0 {
		t.Fatalf("empty object = %q (%v)", out.String(), err)
	}
	if err := c.print(map[string]any{"state": "online", "nested": map[string]any{}}); err != nil || out.String() != "nested: {}\nstate: online\n" {
		t.Fatalf("plain object = %q (%v)", out.String(), err)
	}
	out.Reset()
	c.raw = true
	if err := c.printAccess([]any{map[string]any{"health": "healthy"}}, "health"); err != nil || out.String() != "[\n  {\n    \"health\": \"healthy\"\n  }\n]\n" {
		t.Fatalf("raw output = %q (%v)", out.String(), err)
	}
}

type presentationErrorWriter struct{ err error }

func (w presentationErrorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestCLIPresentationWriteErrors(t *testing.T) {
	want := errors.New("output unavailable")
	c := &cli{out: presentationErrorWriter{want}}
	for _, call := range []func() error{
		func() error { return c.print([]any{}) },
		func() error { return c.print(map[string]any{"id": "one"}) },
		c.printUsage,
	} {
		if err := call(); !errors.Is(err, want) {
			t.Fatalf("write error = %v, want %v", err, want)
		}
	}
}

func TestCLIGroupedHelp(t *testing.T) {
	var out bytes.Buffer
	c := &cli{out: &out}
	if err := c.run([]string{"help"}); err != nil {
		t.Fatal(err)
	}
	plain := out.String()
	for _, section := range []string{"Global options", "Auth & Account", "Workspaces & Projects", "Deployments & Logs",
		"Apps & Services", "Networking & Domains", "Access & Security", "System & Config"} {
		if !strings.Contains(plain, "\n\n"+section+"\n") {
			t.Errorf("missing section %q", section)
		}
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")
	master, tty := presentationTTY(t)
	c.out = tty
	output := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(master)
		output <- data
	}()
	if err := c.run(nil); err != nil {
		t.Fatal(err)
	}
	tty.Close()
	styled := string(<-output)
	if !strings.Contains(styled, "\x1b[1mAuth & Account\x1b[0m") || !strings.Contains(styled, "\x1b[36mlogin\x1b[0m") {
		t.Fatal("terminal help lacks styled heading or command")
	}
	if ansiCSI.ReplaceAllString(styled, "") != plain {
		t.Fatal("terminal help does not match plain help after removing style")
	}
}

func TestCLIErrorPrefixUsesStderrTerminal(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")
	c := &cli{out: io.Discard}
	master, tty := presentationTTY(t)
	err := errors.New("unknown command")
	c.printError(tty, err)
	expectTTY(t, master, tty, "\x1b[31merror:\x1b[0m unknown command\n")

	file, openErr := os.CreateTemp(t.TempDir(), "stderr")
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer file.Close()
	c.printError(file, err)
	data, readErr := os.ReadFile(file.Name())
	if readErr != nil || string(data) != "error: unknown command\n" {
		t.Fatalf("redirected stderr = %q (%v)", data, readErr)
	}
}
