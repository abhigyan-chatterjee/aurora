// Package run wraps every external process Aurora spawns.
//
// Two invariants live here and nowhere else:
//
//  1. Every subprocess has a deadline. A pacman invocation blocked on a
//     database lock, or a git clone against a stalled mirror, must fail with
//     a clear error instead of hanging the tool forever.
//  2. "exit code 1 means no matches" is a pacman query convention, so the
//     distinction between "ran and found nothing" and "did not run" is made
//     in exactly one place.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// QueryTimeout bounds read-only commands: pacman queries, vercmp, AUR lookups.
const QueryTimeout = 60 * time.Second

// BuildTimeout bounds operations that legitimately run for a long time: a full
// system upgrade, a package build, a self-update download.
const BuildTimeout = 2 * time.Hour

// ErrNotFound reports that the executable is not on PATH.
var ErrNotFound = exec.ErrNotFound

// Exists reports whether name resolves on PATH.
func Exists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// LookPath returns the absolute path to name, or an error naming it.
func LookPath(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s not found on PATH: %w", name, err)
	}
	return path, nil
}

// IsExitCode reports whether err is an *exec.ExitError carrying the given code.
func IsExitCode(err error, code int) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode() == code
	}
	return false
}

// configureProcessGroup puts cmd in its own process group so a timeout can
// kill the whole group (cmd.Cancel kills -pid) instead of only the direct
// child. Without this a grandchild such as `sleep` spawned by `sh -c` keeps
// the stdout/stderr pipes open and cmd.Run blocks until it exits on its own,
// long past the deadline. WaitDelay bounds the pipe-copy wait as a backstop.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if errors.Is(err, syscall.ESRCH) {
				return nil
			}
			return err
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
}

// Output runs the command with a deadline and returns its stdout.
//
// A nonzero exit is returned as an error, except that callers should use
// OutputOrEmpty for pacman queries where exit 1 is the documented "no matches".
func Output(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	configureProcessGroup(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return stdout.Bytes(), fmt.Errorf("`%s %v` timed out after %s", name, args, timeout)
		}
		msg := formatStderr(stderr.String())
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("`%s %v` failed: %w: %s", name, args, err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("`%s %v` failed: %w", name, args, err)
	}
	return stdout.Bytes(), nil
}

// OutputC runs the command with a cleaned environment based on os.Environ()
// where any existing LC_ALL, LANG and LANGUAGE entries are stripped and
// LC_ALL=C and LANG=C are set, so machine-parsed output (pacman, git, ...)
// is always in the English/C locale regardless of the user's locale.
func OutputC(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	configureProcessGroup(cmd)
	cmd.Env = cleanedCEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return stdout.Bytes(), fmt.Errorf("`%s %v` timed out after %s", name, args, timeout)
		}
		msg := formatStderr(stderr.String())
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("`%s %v` failed: %w: %s", name, args, err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("`%s %v` failed: %w", name, args, err)
	}
	return stdout.Bytes(), nil
}

func cleanedCEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "LC_ALL", "LANG", "LANGUAGE":
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "LC_ALL=C", "LANG=C")
	return out
}

func layeredEnv(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	idx := make(map[string]int, len(base)+len(extra))
	add := func(kv string) {
		key, _, _ := strings.Cut(kv, "=")
		if pos, ok := idx[key]; ok {
			out[pos] = kv
			return
		}
		idx[key] = len(out)
		out = append(out, kv)
	}
	for _, kv := range base {
		add(kv)
	}
	for _, kv := range extra {
		add(kv)
	}
	return out
}

// limitedWriter buffers at most limit bytes. On overflow it records the
// overflow, invokes onOverflow (typically cancelling the command context so
// the process stops producing output) and consumes the rest of the write so
// the copying goroutine can drain without blocking on a full pipe.
type limitedWriter struct {
	buf        bytes.Buffer
	limit      int64
	exceeded   bool
	onOverflow func()
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.exceeded {
		return len(p), nil
	}
	remaining := w.limit - int64(w.buf.Len())
	if remaining < 0 {
		remaining = 0
	}
	if int64(len(p)) > remaining {
		if n := int(remaining); n > 0 {
			w.buf.Write(p[:n])
		}
		w.exceeded = true
		if w.onOverflow != nil {
			w.onOverflow()
		}
		return len(p), nil
	}
	w.buf.Write(p)
	return len(p), nil
}

// OutputLimited runs the command with a deadline, optional extraEnv layered
// onto os.Environ() (overriding any matching key), and captures stdout into
// a bounded writer capped at maxBytes (stderr is bounded separately). If
// stdout exceeds maxBytes the command context is cancelled immediately and
// an error mentioning the limit is returned instead of exhausting memory.
func OutputLimited(timeout time.Duration, maxBytes int64, extraEnv []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	configureProcessGroup(cmd)
	cmd.Env = layeredEnv(os.Environ(), extraEnv)

	limit := maxBytes
	if limit < 0 {
		limit = 0
	}
	stdout := &limitedWriter{limit: limit, onOverflow: cancel}
	const maxStderrBytes = 64 << 10
	stderrLimit := int64(maxStderrBytes)
	if limit < stderrLimit {
		stderrLimit = limit
	}
	stderr := &limitedWriter{limit: stderrLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	out := stdout.buf.Bytes()
	if stdout.exceeded {
		return out, fmt.Errorf("output exceeded limit of %d bytes", maxBytes)
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded && !stdout.exceeded {
			return out, fmt.Errorf("`%s %v` timed out after %s", name, args, timeout)
		}
		msg := formatStderr(stderr.buf.String())
		if msg != "" {
			return out, fmt.Errorf("`%s %v` failed: %w: %s", name, args, err, msg)
		}
		return out, fmt.Errorf("`%s %v` failed: %w", name, args, err)
	}
	return out, nil
}

// OutputOrEmpty runs a query where exit code 1 means "no results".
//
// It returns (output, nil) for a successful run and for exit 1, and a real
// error for anything else (missing binary, timeout, broken database).
func OutputOrEmpty(timeout time.Duration, name string, args ...string) ([]byte, error) {
	out, err := Output(timeout, name, args...)
	if err == nil {
		return out, nil
	}
	if IsExitCode(err, 1) {
		return out, nil
	}
	return out, err
}

// Interactive runs a command with stdin, stdout and stderr attached, so an
// upgrade or a build can prompt the user directly.
func Interactive(timeout time.Duration, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("`%s %v` timed out after %s", name, args, timeout)
		}
		return fmt.Errorf("`%s %v` failed: %w", name, args, err)
	}
	return nil
}

// InteractiveDir is Interactive with a working directory, used for makepkg.
func InteractiveDir(timeout time.Duration, dir, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("`%s %v` timed out after %s", name, args, timeout)
		}
		return fmt.Errorf("`%s %v` failed: %w", name, args, err)
	}
	return nil
}

// Parallel runs fn for every index in [0,n) using at most workers goroutines
// at once and returns the first error encountered.
//
// This exists because a goroutine per package, each shelling out to a process,
// is a process storm on a machine with a few hundred packages.
func Parallel(n, workers int, fn func(i int) error) error {
	if n <= 0 {
		return nil
	}
	if workers < 1 {
		workers = 1
	}
	if workers > n {
		workers = n
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		sem      = make(chan struct{}, workers)
	)

	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(idx); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	return firstErr
}

// formatStderr keeps an error message readable when it is embedded in another
// error. The limit is in bytes, so a multi-byte character at the boundary may be
// split; that is cosmetic in a diagnostic and not worth a rune scan.
func formatStderr(s string) string {
	s = strings.TrimSpace(s)
	const max = 400
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}
