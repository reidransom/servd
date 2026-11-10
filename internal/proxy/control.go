package proxy

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/flock"
	"github.com/reidransom/servd/internal/netcheck"
	"github.com/reidransom/servd/internal/state"
	"github.com/reidransom/servd/internal/supervisor"
)

// Slug is the reserved state key for the background proxy process.
const Slug = "__proxy"

// StartResult describes the listener selected for a background proxy.
type StartResult struct {
	Port           int
	AlreadyRunning bool
	UsedFallback   bool
	PreferredErr   error
}

func startConfiguredPort(port int, direct func(int) error, elevate func(int) error) (StartResult, error) {
	if err := direct(port); err == nil {
		return StartResult{Port: port}, nil
	} else if isPermissionError(err) && port < 1024 {
		if elevatedErr := elevate(port); elevatedErr == nil {
			return StartResult{Port: port}, nil
		} else {
			return StartResult{}, fmt.Errorf("could not bind configured proxy port %d: %w", port, elevatedErr)
		}
	} else {
		return StartResult{}, fmt.Errorf("could not bind configured proxy port %d: %w", port, err)
	}
}

func startFirstRunPort(direct func(int) error, elevate func(int) error) (StartResult, error) {
	if err := direct(80); err == nil {
		return StartResult{Port: 80}, nil
	} else {
		preferredErr := err
		if isPermissionError(err) {
			if elevatedErr := elevate(80); elevatedErr == nil {
				return StartResult{Port: 80}, nil
			} else {
				preferredErr = elevatedErr
			}
		}
		if fallbackErr := direct(8080); fallbackErr == nil {
			return StartResult{Port: 8080, UsedFallback: true, PreferredErr: preferredErr}, nil
		} else {
			return StartResult{}, fmt.Errorf("could not acquire port 80: %v; could not acquire port 8080: %w", preferredErr, fallbackErr)
		}
	}
}

// StartBackground starts the selected owned worker. Lifecycle ownership is locked
// separately from state mutations, which never span startup or shutdown waits.
func StartBackground(settings config.Settings) (StartResult, error) {
	var result StartResult
	err := withLifecycleLock(func() error {
		st, err := state.Load()
		if err != nil {
			return err
		}
		if entry, ok := st.Get(Slug); ok && state.EntryAlive(entry) {
			result = StartResult{Port: entry.Port, AlreadyRunning: true}
			return nil
		}
		if err := stopRecordedProxy(st); err != nil {
			return err
		}
		if err := settings.Validate(); err != nil {
			return err
		}
		if settings.Proxy.Engine == config.CaddyEngine {
			result, err = startCaddyBackground(settings)
			return err
		}
		// Native keeps its listener-only elevation and first-run fallback policy.
		result, err = startNativeBackground(settings)
		return err
	})
	return result, err
}

func withLifecycleLock(fn func() error) error {
	return flock.WithLock(filepath.Join(config.StateDir(), "proxy"), fn)
}

func startNativeBackground(settings config.Settings) (StartResult, error) {
	settings.Hostnames.TLDsFallback = slices.Clone(settings.Hostnames.TLDsFallback)

	_, source, err := config.LoadSettingsWithSource()
	if err != nil {
		return StartResult{}, err
	}

	var listener net.Listener
	var elevated workerProcess
	direct := func(port int) error {
		var bindErr error
		listener, bindErr = net.Listen("tcp", net.JoinHostPort(settings.BindHost, fmt.Sprint(port)))
		return bindErr
	}
	elevate := func(port int) error {
		var startErr error
		elevated, startErr = startElevatedWorker(settingsWithPort(settings, port))
		return startErr
	}
	var result StartResult
	if source.ConfigPresent {
		result, err = startConfiguredPort(settings.Hostnames.HTTPPort, direct, elevate)
	} else {
		result, err = startFirstRunPort(direct, elevate)
	}
	if err != nil {
		return result, err
	}

	settings = settingsWithPort(settings, result.Port)
	process := elevated
	if process.PID == 0 {
		process, err = startUserWorker(settings, listener)
		if err != nil {
			return result, err
		}
	}
	if err := recordProxyWorker(process, settings); err != nil {
		_ = terminateWorker(process)
		return result, err
	}
	return result, nil
}

func settingsWithPort(settings config.Settings, port int) config.Settings {
	settings.Hostnames.HTTPPort = port
	return settings
}

func recordProxyWorker(process workerProcess, settings config.Settings) error {
	return recordProxyRuntime(process, settings, state.NativeProxyRuntime(settings))
}

func recordProxyRuntime(process workerProcess, settings config.Settings, runtime *state.ProxyRuntime) error {
	return state.Mutate(func(s *state.State) error {
		if existing, ok := s.Get(Slug); ok && state.EntryAlive(existing) {
			return fmt.Errorf("proxy already running (pid %d)", existing.PID)
		}
		s.Entries[Slug] = state.Entry{
			Slug:      Slug,
			PID:       process.PID,
			PGID:      process.PGID,
			Identity:  process.Identity,
			Port:      settings.PublicPort(),
			Cmd:       "servd proxy",
			Log:       supervisor.LogPath(Slug),
			StartedAt: time.Now(),
			Proxy:     runtime,
		}
		return nil
	})
}

// EffectiveSettings overlays the live endpoint and hostname snapshot.
// Desired settings are retained by the caller for the next deliberate start.
func EffectiveSettings(settings config.Settings, st *state.State) config.Settings {
	if entry, ok := st.Get(Slug); ok && state.EntryAlive(entry) {
		if entry.Proxy != nil {
			if entry.Proxy.Validate(entry.Port) == nil {
				return entry.Proxy.Apply(settings)
			}
			settings.Hostnames.TLDsFallback = slices.Clone(settings.Hostnames.TLDsFallback)
			return settings
		}
		// Old records have no historical bind or hostname settings.
		settings.Proxy.Engine = config.NativeEngine
		settings.Hostnames.HTTPS = false
		settings.Hostnames.TLDsFallback = slices.Clone(settings.Hostnames.TLDsFallback)
		return settingsWithPort(settings, entry.Port)
	}
	settings.Hostnames.TLDsFallback = slices.Clone(settings.Hostnames.TLDsFallback)
	return settings
}

// StopBackground stops the recorded owned engine, not the desired next engine.
func StopBackground() error {
	return withLifecycleLock(func() error {
		st, err := state.Load()
		if err != nil {
			return err
		}
		return stopRecordedProxy(st)
	})
}

// Running reports whether the background proxy process is alive, with its pid.
func Running(st *state.State) (bool, int) {
	e, ok := st.Get(Slug)
	if ok && state.EntryAlive(e) && (e.Proxy == nil || e.Proxy.Validate(e.Port) == nil) {
		return true, e.PID
	}
	return false, 0
}

// Accepting checks all applicable public listeners, not trust or app health.
func Accepting(settings config.Settings) bool {
	host := localDialHost(settings.BindHost)
	if !netcheck.PortAccepting(host, settings.Hostnames.HTTPPort) {
		return false
	}
	return settings.Proxy.Engine != config.CaddyEngine || netcheck.PortAccepting(host, settings.Hostnames.HTTPSPort)
}

func currentWorkerProcess() (workerProcess, error) {
	identity, err := state.ProcessIdentity(os.Getpid())
	return workerProcess{PID: os.Getpid(), PGID: ownedControllerGroup(), Identity: identity}, err
}

func clearProxyWorker(process workerProcess) {
	_ = state.Mutate(func(st *state.State) error {
		if entry, ok := st.Get(Slug); ok && entry.PID == process.PID && entry.Identity == process.Identity {
			delete(st.Entries, Slug)
		}
		return nil
	})
}

func waitProcessDead(pid int, identity uint64, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for state.ProcessMatches(pid, identity) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
	return true
}

func stopRecordedProxy(st *state.State) error {
	entry, ok := st.Get(Slug)
	if !ok {
		return nil
	}
	if entry.Proxy == nil || entry.Proxy.Engine == config.NativeEngine {
		return supervisor.Stop(Slug)
	}
	child := *entry.Proxy.Caddy
	if state.ProcessMatches(child.PID, child.Identity) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, _ = caddyAdmin(ctx, child, "POST", "/stop", nil)
		cancel()
		if !waitProcessDead(child.PID, child.Identity, 2*time.Second) {
			if err := killOwnedChild(child); err != nil {
				return err
			}
			if !waitProcessDead(child.PID, child.Identity, 2*time.Second) {
				return fmt.Errorf("owned Caddy child %d did not stop", child.PID)
			}
		}
	}
	if state.EntryProcessAlive(entry) && !waitProcessDead(entry.PID, entry.Identity, time.Second) {
		if err := terminateWorker(workerProcess{PID: entry.PID, PGID: entry.PGID, Identity: entry.Identity}); err != nil {
			return err
		}
		if !waitProcessDead(entry.PID, entry.Identity, 2*time.Second) {
			return fmt.Errorf("proxy controller %d did not stop", entry.PID)
		}
	}
	return state.Delete(Slug)
}

func killOwnedChild(child state.CaddyRuntime) error {
	if !state.ProcessMatches(child.PID, child.Identity) {
		return nil
	}
	process, err := os.FindProcess(child.PID)
	if err != nil {
		return err
	}
	return process.Kill()
}

// ServeForeground owns the same selected engine and runtime identity as up.
// The success callback is never called before the selected engine is ready.
func ServeForeground(settings config.Settings, ready func(config.Settings)) error {
	ctx, cancel := signal.NotifyContext(context.Background(), interruptSignals()...)
	defer cancel()
	var controller *caddyController
	var nativeDone chan error
	var process workerProcess
	err := withLifecycleLock(func() error {
		st, err := state.Load()
		if err != nil {
			return err
		}
		if entry, ok := st.Get(Slug); ok && state.EntryAlive(entry) {
			return fmt.Errorf("proxy already running (pid %d); use proxy down before starting another instance", entry.PID)
		}
		if err := stopRecordedProxy(st); err != nil {
			return err
		}
		if err := settings.Validate(); err != nil {
			return err
		}
		process, err = currentWorkerProcess()
		if err != nil {
			return err
		}
		if settings.Proxy.Engine == config.CaddyEngine {
			path, err := prepareCaddyLaunch(settings)
			if err != nil {
				return err
			}
			launch, err := loadCaddyLaunch(path)
			if err != nil {
				return err
			}
			controller, err = startCaddyController(ctx, launch, nil)
			if err != nil {
				return err
			}
			if err := recordProxyRuntime(process, settings, state.CaddyProxyRuntime(settings, controller.child)); err != nil {
				controller.shutdown()
				return err
			}
			controller.mdns.recordPublishedMDNS(controller.mdns.publisherHostnames())
		} else {
			listener, err := net.Listen("tcp", net.JoinHostPort(settings.BindHost, fmt.Sprint(settings.Hostnames.HTTPPort)))
			if err != nil {
				return err
			}
			nativeDone = make(chan error, 1)
			nativeReady := make(chan struct{})
			go func() { nativeDone <- New(settings).serve(listener, func() { close(nativeReady) }) }()
			select {
			case err := <-nativeDone:
				_ = listener.Close()
				return err
			case <-nativeReady:
			}
			if err := recordProxyWorker(process, settings); err != nil {
				_ = listener.Close()
				return err
			}
		}
		if ready != nil {
			ready(settings)
		}
		return nil
	})
	if err != nil {
		return err
	}
	defer clearProxyWorker(process)
	if controller != nil {
		defer controller.shutdown()
		select {
		case <-ctx.Done():
			return nil
		case <-controller.done:
			if controller.exitErr == nil {
				return nil
			}
			return fmt.Errorf("owned Caddy exited: %w", controller.exitErr)
		}
	}
	return <-nativeDone
}
