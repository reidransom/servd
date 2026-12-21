package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/state"
	"github.com/reidransom/servd/internal/supervisor"
)

type caddyWorkerMessage struct {
	Child *state.CaddyRuntime `json:"child,omitempty"`
	Ready bool                `json:"ready,omitempty"`
	Error string              `json:"error,omitempty"`
}

func openControllerLog() (*os.File, error) {
	if err := os.MkdirAll(config.LogDir(), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(supervisor.LogPath(Slug), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// ServeCaddyWorker directs diagnostics to the ordinary proxy log, reserving stdout
// exclusively for the parent-owned child/readiness handoff on every platform.
func ServeCaddyWorker(path string, output io.Writer) error {
	file, err := openControllerLog()
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	log.SetOutput(file)
	return RunCaddyWorker(path, output)
}

func controllerDiagnostics() string {
	file, err := os.Open(supervisor.LogPath(Slug))
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	offset := info.Size() - 4096
	if offset < 0 {
		offset = 0
	}
	data := make([]byte, info.Size()-offset)
	_, _ = file.ReadAt(data, offset)
	return string(data)
}

func startCaddyBackground(settings config.Settings) (StartResult, error) {
	path, err := prepareCaddyLaunch(settings)
	if err != nil {
		return StartResult{}, err
	}
	executable, err := os.Executable()
	if err != nil {
		return StartResult{}, err
	}
	command := exec.Command(executable, "__caddy-worker", "--runtime", path)
	prepareDetachedController(command)
	pipe, err := command.StdoutPipe()
	if err != nil {
		return StartResult{}, err
	}
	defer func() { _ = pipe.Close() }()
	file, err := openControllerLog()
	if err != nil {
		return StartResult{}, err
	}
	defer func() { _ = file.Close() }()
	command.Stderr = file
	if err := command.Start(); err != nil {
		return StartResult{}, err
	}
	identity, err := state.ProcessIdentity(command.Process.Pid)
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		return StartResult{}, err
	}
	messages := make(chan caddyWorkerMessage)
	decodeDone := make(chan struct{})
	defer close(decodeDone)
	go func() {
		decoder := json.NewDecoder(pipe)
		for {
			var message caddyWorkerMessage
			if err := decoder.Decode(&message); err != nil {
				message.Error = fmt.Sprintf("Caddy worker readiness failed: %v (see %s)", err, file.Name())
				select {
				case messages <- message:
				case <-decodeDone:
				}
				return
			}
			select {
			case messages <- message:
			case <-decodeDone:
				return
			}
			if message.Ready || message.Error != "" {
				return
			}
		}
	}()
	var child *state.CaddyRuntime
	failed := true
	defer func() {
		if !failed {
			return
		}
		if child != nil {
			_ = killOwnedChild(*child)
		}
		if state.ProcessMatches(command.Process.Pid, identity) {
			_ = command.Process.Kill()
		}
		_ = command.Wait()
		clearProxyWorker(workerProcess{PID: command.Process.Pid, Identity: identity})
	}()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return StartResult{}, fmt.Errorf("the Caddy controller did not become ready (see %s)", file.Name())
		case message := <-messages:
			if message.Child != nil {
				child = message.Child
			}
			if message.Error != "" {
				return StartResult{}, fmt.Errorf("%s", message.Error)
			}
			if message.Ready {
				st, err := state.Load()
				if err != nil {
					return StartResult{}, err
				}
				entry, ok := st.Get(Slug)
				if !ok || entry.PID != command.Process.Pid || entry.Identity != identity || !state.EntryAlive(entry) {
					return StartResult{}, fmt.Errorf("the Caddy controller lost ownership before startup completed")
				}
				failed = false
				go func() { _ = command.Wait() }()
				return StartResult{Port: entry.Port}, nil
			}
		}
	}
}
