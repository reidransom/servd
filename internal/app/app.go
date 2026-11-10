// Package app holds small helpers shared by the CLI commands and the TUI
// (which can't import each other).
package app

import (
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/proxy"
	"github.com/reidransom/servd/internal/state"
)

// Load reads settings, registry and reconciled runtime state.
func Load() (config.Settings, *config.Registry, *state.State, error) {
	settings, source, err := config.LoadSettingsWithSource()
	if err != nil {
		return settings, nil, nil, fmt.Errorf("loading settings: %w", err)
	}
	if !source.ConfigPresent {
		settings.Hostnames.HTTPPort = 80
	}
	if err := settings.Validate(); err != nil {
		return settings, nil, nil, fmt.Errorf("validating settings: %w", err)
	}
	reg, err := config.LoadRegistry()
	if err != nil {
		return settings, nil, nil, fmt.Errorf("loading registry: %w", err)
	}
	st, err := state.Load()
	if err != nil {
		return settings, reg, nil, fmt.Errorf("loading state: %w", err)
	}
	effective := proxy.EffectiveSettings(settings, st)
	for _, site := range reg.Sites {
		if _, err := effective.RouteHostnames(site); err != nil {
			return settings, reg, st, fmt.Errorf("validating hostnames for site %q: %w", site.Slug, err)
		}
	}
	return settings, reg, st, nil
}

// FmtDuration renders an uptime compactly: 45s, 1m30s, 3h5m.
func FmtDuration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// Dash substitutes "-" for an empty table cell.
func Dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// WriteClipboard emits an OSC 52 system-clipboard sequence.
func WriteClipboard(w io.Writer, text string) error {
	_, err := io.WriteString(w, ansi.SetSystemClipboard(text))
	return err
}

// OpenBrowser opens a URL in the default browser (best effort).
func OpenBrowser(url string) error {
	var bin string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		bin, args = "open", []string{url}
	case "windows":
		bin, args = "cmd", []string{"/c", "start", url}
	default:
		bin, args = "xdg-open", []string{url}
	}
	return exec.Command(bin, args...).Start()
}
