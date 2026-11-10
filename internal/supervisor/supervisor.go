// Package supervisor starts, stops and inspects dev-server processes.
//
// Each server is launched detached in its own process group (Setpgid) so it
// survives the CLI/TUI exiting. Output is captured to a per-site logfile, and
// the live pid/port is recorded in the state package. Stopping signals the
// whole process group, so child processes (e.g. npm -> node) die too.
package supervisor

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/launcher"
	"github.com/reidransom/servd/internal/netcheck"
	"github.com/reidransom/servd/internal/registration"
	"github.com/reidransom/servd/internal/state"
)

// Status is a site's current runtime status.
type Status int

const (
	Stopped  Status = iota // no supervised runtime entry
	Starting               // process alive but port not yet accepting
	Running                // process alive and port accepting connections
	Error                  // static or runtime failure
)

func (s Status) String() string {
	switch s {
	case Running:
		return "running"
	case Starting:
		return "starting"
	case Error:
		return "error"
	default:
		return "stopped"
	}
}

// LogPath returns the per-site logfile path.
func LogPath(slug string) string {
	return filepath.Join(config.LogDir(), slug+".log")
}

// Start launches the site's dev server detached. It resolves the next command
// before returning a no-op for a running site so invalid configuration is
// reported without disturbing that process.
func Start(site config.Site, settings config.Settings) error {
	st, err := state.Load()
	if err != nil {
		return err
	}
	res, err := launcher.Resolve(site, settings)
	if err != nil {
		return err
	}
	if e, ok := st.Get(site.Slug); ok && state.EntryAlive(e) {
		return nil
	}

	reg, err := config.LoadRegistry()
	if err != nil {
		return err
	}
	if registered := reg.Find(site.Slug); registered != nil && registered.Port != site.Port {
		site.Port = registered.Port
		res, err = launcher.Resolve(site, settings)
		if err != nil {
			return err
		}
	}
	reserved, err := registration.ReservedPorts(settings, st)
	if err != nil {
		return err
	}

	if reserved[site.Port] || !netcheck.PortFree(settings.BindHost, site.Port) {
		err := config.MutateRegistry(func(reg *config.Registry) error {
			registered := reg.Find(site.Slug)
			if registered == nil {
				return fmt.Errorf("site %q is no longer registered", site.Slug)
			}
			// Another start may already have replaced the saved port.
			port := registered.Port
			if reserved[port] || !netcheck.PortFree(settings.BindHost, port) {
				var err error
				port, err = registration.NextFreePort(reg, settings, reserved)
				if err != nil {
					return err
				}
			}
			site.Port = port
			var err error
			res, err = launcher.Resolve(site, settings)
			if err != nil {
				return err
			}
			registered.Port = port
			return nil
		})
		if err != nil {
			return err
		}
	}

	if err := os.MkdirAll(config.LogDir(), 0o755); err != nil {
		return startFailure(site, res, fmt.Sprintf("could not prepare log directory: %v", err), err)
	}
	logf, err := os.OpenFile(LogPath(site.Slug), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return startFailure(site, res, fmt.Sprintf("could not open log: %v", err), err)
	}
	defer func() { _ = logf.Close() }()

	header := fmt.Sprintf("\n=== servd starting %q at %s ===\n$ %s\n",
		site.Slug, time.Now().Format(time.RFC3339), res.Cmd)
	_, _ = logf.WriteString(header)

	cmd := newShellCommand(res.Cmd)
	cmd.Dir = res.Dir
	cmd.Env = append(os.Environ(),
		"PORT="+strconv.Itoa(site.Port),
		"HOST="+settings.BindHost,
	)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.Stdin = nil
	prepareCommand(cmd)

	if err := cmd.Start(); err != nil {
		return startFailure(site, res, fmt.Sprintf("could not start command: %v", err), err)
	}
	pid := cmd.Process.Pid
	pgid := processGroupID(pid)
	identity, err := state.ProcessIdentity(pid)
	if err != nil {
		_ = cmd.Process.Kill()
		startErr := fmt.Errorf("identify process %d: %w", pid, err)
		return startFailure(site, res, startErr.Error(), startErr)
	}

	// Verify the process survives a brief grace period. A dev server that
	// fails to bind its port (e.g. address already in use) exits almost
	// immediately; catch that and surface the log tail instead of silently
	// reporting success. The Wait goroutine also reaps the child if it exits.
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case werr := <-waited:
		_ = logf.Sync()
		failure := fmt.Sprintf("process exited on startup: %v", werr)
		startErr := fmt.Errorf("%s exited on startup: %v", site.Slug, werr)
		if tail := lastLines(LogPath(site.Slug), 12); tail != "" {
			startErr = fmt.Errorf("%w:\n%s", startErr, tail)
		}
		return startFailure(site, res, failure, startErr)
	case <-time.After(600 * time.Millisecond):
		// Still alive — leave the Wait goroutine running; when we exit, init reaps.
	}

	return state.Mutate(func(s *state.State) error {
		if e, ok := s.Get(site.Slug); ok && state.EntryAlive(e) && e.PID != pid {
			// Someone else started this site while we were spawning; keep
			_ = terminateProcess(state.Entry{PID: pid, PGID: pgid, Identity: identity}, false)
			return nil
		}
		s.Entries[site.Slug] = state.Entry{
			Slug:      site.Slug,
			PID:       pid,
			PGID:      pgid,
			Identity:  identity,
			Port:      site.Port,
			Cmd:       res.Cmd,
			Log:       LogPath(site.Slug),
			StartedAt: time.Now(),
		}
		return nil
	})
}

func startFailure(site config.Site, res launcher.Resolved, failure string, startErr error) error {
	if err := recordFailedStart(site, res, failure); err != nil {
		return fmt.Errorf("%w; could not record startup failure: %v", startErr, err)
	}
	return startErr
}

func recordFailedStart(site config.Site, res launcher.Resolved, failure string) error {
	return state.Mutate(func(s *state.State) error {
		if existing, ok := s.Get(site.Slug); ok && state.EntryAlive(existing) {
			return nil
		}
		s.Entries[site.Slug] = state.Entry{
			Slug:     site.Slug,
			Port:     site.Port,
			Cmd:      res.Cmd,
			Log:      LogPath(site.Slug),
			Failure:  failure,
			FailedAt: time.Now(),
		}
		return nil
	})
}

// Stop requests graceful termination for the site's process tree, then forces
// termination after a grace period, and finally clears its state entry.
//
// The state lock is only taken for the final entry removal — never across the
// signal/poll window.
func Stop(slug string) error {
	st, err := state.Load()
	if err != nil {
		return err
	}
	e, ok := st.Get(slug)
	if !ok {
		return nil
	}
	if !state.EntryAlive(e) {
		return state.Delete(slug)
	}
	_ = terminateProcess(e, false)
	if waitDead(e, 5*time.Second) {
		return state.Delete(slug)
	}
	_ = terminateProcess(e, true)
	if waitDead(e, 2*time.Second) {
		return state.Delete(slug)
	}
	return fmt.Errorf("%s (pid %d) survived forced termination; keeping its state entry", slug, e.PID)
}

// waitDead polls until e's process dies or the timeout elapses.
func waitDead(e state.Entry, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !state.EntryAlive(e) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// WaitReady blocks until the site's port accepts connections or its health
// becomes an error. Any error carries the log tail when available.
func WaitReady(site config.Site, settings config.Settings, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		st, err := state.Load()
		if err != nil {
			return err
		}
		if entry, ok := st.Get(site.Slug); ok {
			site.Port = entry.Port
		}
		status := Evaluate(site, settings, st)
		switch status.Kind {
		case Running:
			return nil
		case Stopped:
			return waitErr(site.Slug, "exited before accepting connections")
		case Error:
			return waitErr(site.Slug, status.Reason)
		}
		if time.Now().After(deadline) {
			return waitErr(site.Slug, fmt.Sprintf("still not accepting connections on :%d after %s", site.Port, timeout))
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// waitErr builds a WaitReady failure, appending the site's log tail if any.
func waitErr(slug, msg string) error {
	if tail := lastLines(LogPath(slug), 12); tail != "" {
		return fmt.Errorf("%s %s:\n%s", slug, msg, tail)
	}
	return fmt.Errorf("%s %s", slug, msg)
}

// Restart stops then starts the site.
func Restart(site config.Site, settings config.Settings) error {
	if err := Stop(site.Slug); err != nil {
		return err
	}
	return Start(site, settings)
}

// lastLines returns the last n non-empty-trimmed lines of a file.
func lastLines(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// Uptime returns how long the site has been running, or 0 if stopped.
func Uptime(slug string, st *state.State) time.Duration {
	e, ok := st.Get(slug)
	if !ok || !state.EntryAlive(e) {
		return 0
	}
	return time.Since(e.StartedAt)
}
