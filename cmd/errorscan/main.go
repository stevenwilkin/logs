// Command errorscan passes each ERROR-level log/slog entry that has been
// added to the per-service log files since it last ran to a handler (see
// handler.go). It is meant to be run from cron.
//
// To avoid reporting the same entry twice it keeps a state file holding,
// for each log file, the file's inode and the byte offset it has read up
// to. When logrotate replaces a file (new inode) it first finishes reading
// the rotated copy (api.log.1, which delaycompress leaves uncompressed)
// from the saved offset, then reads the new file from the start.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

type fileState struct {
	Inode  uint64 `json:"inode"`
	Offset int64  `json:"offset"`
}

// state maps a log file path to how far it has been read.
type state map[string]fileState

func main() {
	dir := flag.String("dir", "/var/log/services", "directory holding the per-service *.log files")
	statePath := flag.String("state", "/var/lib/errorscan/state.json", "file recording how far each log has been read")
	skipExisting := flag.Bool("init", false, "record the current end of every log without handling any entries (run once on install to skip old entries)")
	flag.Parse()

	var h Handler = logHandler(os.Stdout)
	if *skipExisting {
		h = func(Entry) error { return nil }
	}
	if err := run(*dir, *statePath, h, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "errorscan:", err)
		os.Exit(1)
	}
}

func run(dir, statePath string, handle Handler, stderr io.Writer) error {
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		return err
	}

	// Stop overlapping cron runs from handling the same entries.
	unlock, err := lock(statePath + ".lock")
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil // another run is in progress; it will cover these entries
	} else if err != nil {
		return err
	}
	defer unlock()

	prev, err := loadState(statePath)
	if err != nil {
		return err
	}

	paths, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil {
		return err
	}
	sort.Strings(paths)

	next := state{}
	for _, path := range paths {
		fs, err := scanFile(path, prev, handle, stderr)
		next[path] = fs
		if err != nil {
			// Save progress so far; files not reached yet keep their old
			// position, and the failed entry is retried next run.
			for _, p := range paths {
				if _, done := next[p]; !done {
					if old, ok := prev[p]; ok {
						next[p] = old
					}
				}
			}
			if serr := saveState(statePath, next); serr != nil {
				return serr
			}
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return saveState(statePath, next)
}

// scanFile handles the new ERROR entries in path and returns how far it
// got. On error the returned state points just before the entry that
// failed, so the next run starts with it.
func scanFile(path string, prev state, handle Handler, stderr io.Writer) (fileState, error) {
	p, seen := prev[path]
	fi, err := os.Stat(path)
	if err != nil {
		return p, err
	}
	ino := inode(fi)
	service := strings.TrimSuffix(filepath.Base(path), ".log")

	var start int64
	if seen {
		switch {
		case p.Inode == ino && fi.Size() >= p.Offset:
			start = p.Offset
		case p.Inode != ino:
			// Rotated: finish the old file before starting the new one.
			if old := findByInode(path, p.Inode); old != "" {
				off, err := scan(old, p.Offset, true, service, handle)
				if err != nil {
					// Keep pointing at the old file so it is resumed next run.
					return fileState{Inode: p.Inode, Offset: off}, fmt.Errorf("%s: %w", old, err)
				}
			} else {
				fmt.Fprintf(stderr, "errorscan: %s was rotated and the previous file was not found; entries written just before rotation may have been missed\n", path)
			}
		}
		// Same inode but smaller: truncated in place, so read from the start.
	}

	off, err := scan(path, start, false, service, handle)
	return fileState{Inode: ino, Offset: off}, err
}

// scan passes each ERROR line in path, from offset start, to handle. It
// returns the offset just after the last line it finished with, or on a
// handler error, the offset of the line that failed. Unless final is set,
// a trailing line without a newline is left for the next run, as rsyslog
// may still be writing it.
func scan(path string, start int64, final bool, service string, handle Handler) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return start, err
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return start, err
	}

	r := bufio.NewReader(f)
	off := start
	for {
		line, err := r.ReadString('\n')
		if err == io.EOF && (len(line) == 0 || !final) {
			return off, nil
		} else if err != nil && err != io.EOF {
			return off, err
		}
		if isError(line) {
			if herr := handle(Entry{Service: service, Line: strings.TrimRight(line, "\r\n")}); herr != nil {
				return off, herr
			}
		}
		off += int64(len(line))
		if err == io.EOF {
			return off, nil
		}
	}
}

// isError reports whether line is an entry at error level or above, from
// either of the text formats services use:
//
//   - log/slog TextHandler: level=ERROR, and level=ERROR+n above it
//   - logrus TextFormatter: level=error, and level=fatal / level=panic above it
//
// Levels are compared case-insensitively.
func isError(line string) bool {
	lvl, ok := level(line)
	if !ok {
		return false
	}
	lvl = strings.ToLower(lvl)
	return lvl == "error" || strings.HasPrefix(lvl, "error+") ||
		lvl == "fatal" || lvl == "panic"
}

// level returns the value of the first top-level "level" key in line.
//
// Lines look like:
//
//	2026-12-01T17:21:00.123456+00:00 host api: time=... level=ERROR msg="..." k=v
//
// The line is split on spaces, except inside double-quoted values, so a
// message such as msg="saw level=ERROR" is not mistaken for the level.
func level(line string) (string, bool) {
	for _, field := range fields(line) {
		if v, ok := strings.CutPrefix(field, "level="); ok {
			return v, true
		}
	}
	return "", false
}

// fields splits s on spaces that are not inside a double-quoted string.
func fields(s string) []string {
	s = strings.TrimRight(s, "\r\n")
	var out []string
	start, inQuote, escaped := -1, false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case inQuote && c == '\\':
			escaped = true
		case c == '"':
			inQuote = !inQuote
		case c == ' ' && !inQuote:
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

// findByInode looks for the rotated copy of path (path.1, path.2, ...)
// with the given inode. Compressed copies cannot be resumed, so are skipped.
func findByInode(path string, ino uint64) string {
	matches, _ := filepath.Glob(path + ".*")
	for _, m := range matches {
		if strings.HasSuffix(m, ".gz") {
			continue
		}
		if fi, err := os.Stat(m); err == nil && inode(fi) == ino {
			return m
		}
	}
	return ""
}

func inode(fi os.FileInfo) uint64 {
	return uint64(fi.Sys().(*syscall.Stat_t).Ino)
}

func lock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func loadState(path string) (state, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state{}, nil
	} else if err != nil {
		return nil, err
	}
	var s state
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return s, nil
}

// saveState writes the state atomically, so a crash never leaves it half written.
func saveState(path string, s state) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
