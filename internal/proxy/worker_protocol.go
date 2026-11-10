package proxy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/reidransom/servd/internal/config"
)

func workerArgs(snapshot string) []string {
	return []string{"__proxy-worker", "--settings", snapshot}
}

func encodeWorkerSettings(settings config.Settings) (string, error) {
	data, err := json.Marshal(settings)
	return string(data), err
}

// DecodeWorkerSettings reads the invoking process's immutable launch snapshot.
// Workers must not re-read next-start config.toml after a listener is acquired.
func DecodeWorkerSettings(snapshot string) (config.Settings, error) {
	var settings config.Settings
	if err := json.Unmarshal([]byte(snapshot), &settings); err != nil {
		return settings, fmt.Errorf("decode native worker settings: %w", err)
	}
	return settings, settings.Validate()
}

func waitForWorkerReady(ready *os.File) error {
	if err := ready.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	line, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil {
		return fmt.Errorf("proxy worker did not become ready: %w", err)
	}
	if line != "ready\n" {
		return fmt.Errorf("proxy worker failed to start: %s", strings.TrimSpace(line))
	}
	return nil
}
