package main

import (
	"fmt"
	"io"
)

// Entry is one ERROR-level log entry.
type Entry struct {
	// Service is the name of the log file it came from, without ".log".
	Service string
	// Line is the full log line as rsyslog wrote it, without the newline:
	//   2026-12-01T17:21:00.123456+00:00 host api: time=... level=ERROR msg="..."
	Line string
}

// Handler processes one entry. If it returns an error, errorscan stops
// and the same entry is passed to the handler again on the next run.
type Handler func(Entry) error

// logHandler is a placeholder: it writes each entry to w. Replace it with
// the real processing.
func logHandler(w io.Writer) Handler {
	return func(e Entry) error {
		_, err := fmt.Fprintf(w, "[%s] %s\n", e.Service, e.Line)
		return err
	}
}
