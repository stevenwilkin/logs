package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const prefix = "2026-12-01T17:21:00.123456+00:00 host api: "

func TestIsError(t *testing.T) {
	tests := []struct {
		line string
		want bool
	}{
		{prefix + `time=2026-12-01T17:21:00.123Z level=ERROR msg="db down" err="dial tcp: refused"` + "\n", true},
		{prefix + `time=2026-12-01T17:21:00.123Z level=ERROR+4 msg=fatal`, true},
		{prefix + `time=2026-12-01T17:21:00.123Z level=INFO msg=started`, false},
		{prefix + `time=2026-12-01T17:21:00.123Z level=WARN msg="retrying"`, false},
		// "level=ERROR" inside a quoted value is not the entry's level.
		{prefix + `time=2026-12-01T17:21:00.123Z level=INFO msg="saw level=ERROR in upstream"`, false},
		{prefix + `time=2026-12-01T17:21:00.123Z level=INFO msg="escaped \" level=ERROR"`, false},
		// A grouped attr named level is not the entry's level.
		{prefix + `time=2026-12-01T17:21:00.123Z level=INFO req.level=ERROR`, false},
		// logrus TextFormatter.
		{prefix + `time="2026-12-01T17:21:00Z" level=error msg="db down" error="dial tcp: refused"`, true},
		{prefix + `time="2026-12-01T17:21:00Z" level=fatal msg="cannot start"`, true},
		{prefix + `time="2026-12-01T17:21:00Z" level=panic msg=boom`, true},
		{prefix + `time="2026-12-01T17:21:00Z" level=warning msg="slow query"`, false},
		{prefix + `time="2026-12-01T17:21:00Z" level=info msg="saw level=error upstream"`, false},
		{prefix + `time="2026-12-01T17:21:00Z" level=Error msg=mixed`, true},
		// Not slog or logrus output.
		{prefix + `panic: runtime error: ERROR`, false},
	}
	for _, tt := range tests {
		if got := isError(tt.line); got != tt.want {
			t.Errorf("isError(%q) = %v, want %v", tt.line, got, tt.want)
		}
	}
}

const (
	info  = prefix + "time=t level=INFO msg=ok\n"
	err1  = prefix + "time=t level=ERROR msg=one\n"
	err2  = prefix + "time=t level=ERROR msg=two\n"
	err3  = prefix + "time=t level=ERROR msg=three\n"
	err4  = prefix + "time=t level=ERROR msg=four\n"
	errNL = prefix + "time=t level=ERROR msg=partial" // no newline yet
)

type harness struct {
	t     *testing.T
	dir   string
	state string
}

func newHarness(t *testing.T) *harness {
	d := t.TempDir()
	return &harness{t: t, dir: filepath.Join(d, "logs"), state: filepath.Join(d, "state", "state.json")}
}

func (h *harness) appendTo(name, s string) {
	h.t.Helper()
	os.MkdirAll(h.dir, 0o755)
	f, err := os.OpenFile(filepath.Join(h.dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		h.t.Fatal(err)
	}
}

// run passes each entry's line to the handler; fail, if set, rejects
// entries whose line it returns true for.
func (h *harness) runWith(skipExisting bool, fail func(Entry) bool) (string, string, error) {
	h.t.Helper()
	var out, errOut bytes.Buffer
	handle := func(e Entry) error {
		if e.Service != "api" && e.Service != "web" {
			h.t.Errorf("unexpected service %q", e.Service)
		}
		if fail != nil && fail(e) {
			return errors.New("handler failed")
		}
		if !skipExisting {
			out.WriteString(e.Line + "\n")
		}
		return nil
	}
	err := run(h.dir, h.state, handle, &errOut)
	return out.String(), errOut.String(), err
}

func (h *harness) run(skipExisting bool) (string, string) {
	h.t.Helper()
	out, warn, err := h.runWith(skipExisting, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return out, warn
}

func (h *harness) expect(want string) {
	h.t.Helper()
	if got, _ := h.run(false); got != want {
		h.t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestOnlyNewEntriesReported(t *testing.T) {
	h := newHarness(t)
	h.appendTo("api.log", info+err1)
	h.appendTo("web.log", err2)
	h.expect(err1 + err2)

	h.expect("")

	h.appendTo("api.log", err3+info)
	h.expect(err3)
}

func TestPartialLineWaitsForNewline(t *testing.T) {
	h := newHarness(t)
	h.appendTo("api.log", err1+errNL)
	h.expect(err1)

	h.appendTo("api.log", "\n")
	h.expect(errNL + "\n")
}

func TestRotationFinishesOldFile(t *testing.T) {
	h := newHarness(t)
	h.appendTo("api.log", err1)
	h.expect(err1)

	// Written after the last run, then logrotate moves the file aside.
	h.appendTo("api.log", err2)
	os.Rename(filepath.Join(h.dir, "api.log"), filepath.Join(h.dir, "api.log.1"))
	h.appendTo("api.log", err3)

	h.expect(err2 + err3)
	h.expect("")
}

func TestRotatedFileGoneWarns(t *testing.T) {
	h := newHarness(t)
	h.appendTo("api.log", err1)
	h.expect(err1)

	os.Remove(filepath.Join(h.dir, "api.log"))
	h.appendTo("api.log", err3)

	out, warn := h.run(false)
	if out != err3 || warn == "" {
		t.Errorf("got out %q warn %q; want %q and a warning", out, warn, err3)
	}
}

func TestTruncatedFileReadFromStart(t *testing.T) {
	h := newHarness(t)
	h.appendTo("api.log", err1+err2)
	h.expect(err1 + err2)

	os.Truncate(filepath.Join(h.dir, "api.log"), 0)
	h.appendTo("api.log", err4)
	h.expect(err4)
}

func TestInitSkipsExistingEntries(t *testing.T) {
	h := newHarness(t)
	h.appendTo("api.log", err1)
	if out, _ := h.run(true); out != "" {
		t.Errorf("init printed %q", out)
	}
	h.appendTo("api.log", err2)
	h.expect(err2)
}

func TestHandlerFailureRetriesEntry(t *testing.T) {
	h := newHarness(t)
	h.appendTo("api.log", err1+err2+err3)
	h.appendTo("web.log", err4)
	h.expect(err1 + err2 + err3 + err4)

	h.appendTo("api.log", err1+err2+err3)
	h.appendTo("web.log", err4)
	isTwo := func(e Entry) bool { return e.Line+"\n" == err2 }
	out, _, err := h.runWith(false, isTwo)
	if err == nil || out != err1 {
		t.Fatalf("got out %q err %v; want %q and an error", out, err, err1)
	}

	// The failed entry and everything after it, including other files, comes next.
	h.expect(err2 + err3 + err4)
}

func TestHandlerFailureInRotatedFile(t *testing.T) {
	h := newHarness(t)
	h.appendTo("api.log", err1)
	h.expect(err1)

	h.appendTo("api.log", err2)
	os.Rename(filepath.Join(h.dir, "api.log"), filepath.Join(h.dir, "api.log.1"))
	h.appendTo("api.log", err3)

	isTwo := func(e Entry) bool { return e.Line+"\n" == err2 }
	if _, _, err := h.runWith(false, isTwo); err == nil {
		t.Fatal("want error")
	}
	h.expect(err2 + err3)
}
