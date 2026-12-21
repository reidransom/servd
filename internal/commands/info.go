package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/proxy"
	"github.com/reidransom/servd/internal/state"
	"github.com/reidransom/servd/internal/supervisor"
)

// siteInfo is the machine-readable record for one site, emitted by the
// --json flags so agents and scripts can discover running servers without
// parsing tables or reading state.json (whose format is not a public API).
type siteInfo struct {
	Slug          string     `json:"slug"`
	Path          string     `json:"path"`
	Port          int        `json:"port"`
	URL           string     `json:"url"` // via the reverse proxy (needs proxy.accepting)
	FallbackURLs  []string   `json:"fallback_urls,omitempty"`
	DirectURL     string     `json:"direct_url"` // straight to the dev server's port
	Status        string     `json:"status"`     // stopped | starting | running | error
	Error         string     `json:"error,omitempty"`
	PID           int        `json:"pid,omitempty"`
	Cmd           string     `json:"cmd,omitempty"` // command the live process was started with
	Log           string     `json:"log"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	UptimeSeconds int        `json:"uptime_seconds,omitempty"`
}

// singleSiteInfo exposes a usable URL only while the backend is ready.
type singleSiteInfo struct {
	Running       bool       `json:"running"`
	URL           string     `json:"url,omitempty"`
	Slug          string     `json:"slug,omitempty"`
	Path          string     `json:"path"`
	Port          int        `json:"port,omitempty"`
	ProxyURL      string     `json:"proxy_url,omitempty"`
	DirectURL     string     `json:"direct_url,omitempty"`
	Status        string     `json:"status"`
	Error         string     `json:"error,omitempty"`
	PID           int        `json:"pid,omitempty"`
	Cmd           string     `json:"cmd,omitempty"`
	Log           string     `json:"log,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	UptimeSeconds int        `json:"uptime_seconds,omitempty"`
}

// proxyInfo describes the public endpoint in --json output. Running requires the
// owned processes; accepting checks their listeners, not TLS trust or app health.
type proxyInfo struct {
	Running             bool     `json:"running"`
	Accepting           bool     `json:"accepting"`
	PID                 int      `json:"pid,omitempty"`
	Port                int      `json:"port"`
	Engine              string   `json:"engine"`
	Scheme              string   `json:"scheme"`
	HTTPPort            int      `json:"http_port"`
	HTTPSPort           int      `json:"https_port"`
	LandingURL          string   `json:"landing_url"`
	PrimaryURLPattern   string   `json:"primary_url_pattern"`
	FallbackURLPatterns []string `json:"fallback_url_patterns,omitempty"`
	TLD                 string   `json:"tlds"`
	TLDsFallback        []string `json:"tlds_fallback"`
}

// The info constructors take settings already resolved through EffectiveSettings
// so a status inventory shares one live endpoint snapshot.
func newSiteInfo(settings config.Settings, s config.Site, st *state.State) siteInfo {
	health := supervisor.Evaluate(s, settings, st)
	info := siteInfo{
		Slug:      s.Slug,
		Path:      s.Path,
		Port:      s.Port,
		URL:       settings.SiteURL(s),
		DirectURL: fmt.Sprintf("http://127.0.0.1:%d/", s.Port),
		Status:    health.Kind.String(),
		Log:       supervisor.LogPath(s.Slug),
	}
	if health.Kind == supervisor.Error {
		info.Error = health.Reason
	}
	info.FallbackURLs = settings.FallbackURLs(s)
	if e, ok := st.Get(s.Slug); ok && state.EntryAlive(e) {
		info.PID = e.PID
		info.Cmd = e.Cmd
		started := e.StartedAt
		info.StartedAt = &started
		info.UptimeSeconds = int(time.Since(e.StartedAt).Seconds())
	}
	return info
}

func newSingleSiteInfo(settings config.Settings, s config.Site, st *state.State) singleSiteInfo {
	// The running process may still use a different port than the registry.
	if entry, ok := st.Get(s.Slug); ok && state.EntryAlive(entry) {
		s.Port = entry.Port
	}
	site := newSiteInfo(settings, s, st)
	info := singleSiteInfo{
		Running:       site.Status == supervisor.Running.String(),
		Slug:          site.Slug,
		Path:          site.Path,
		Port:          site.Port,
		ProxyURL:      site.URL,
		DirectURL:     site.DirectURL,
		Status:        site.Status,
		Error:         site.Error,
		PID:           site.PID,
		Cmd:           site.Cmd,
		Log:           site.Log,
		StartedAt:     site.StartedAt,
		UptimeSeconds: site.UptimeSeconds,
	}
	if info.Running {
		info.URL = info.DirectURL
		if p := newProxyInfo(settings, st); p.Running && p.Accepting {
			info.URL = info.ProxyURL
		}
	}
	return info
}

func newProxyInfo(settings config.Settings, st *state.State) proxyInfo {
	running, pid := proxy.Running(st)
	info := proxyInfo{
		Running:             running,
		Accepting:           running && proxy.Accepting(settings),
		PID:                 pid,
		Port:                settings.PublicPort(),
		Engine:              settings.Proxy.Engine,
		Scheme:              settings.PublicScheme(),
		HTTPPort:            settings.Hostnames.HTTPPort,
		LandingURL:          settings.LandingURL(),
		PrimaryURLPattern:   settings.PrimaryURLPattern(),
		FallbackURLPatterns: settings.FallbackURLPatterns(),
		TLD:                 settings.Hostnames.TLD,
		TLDsFallback:        append([]string{}, settings.Hostnames.TLDsFallback...),
	}
	if settings.Proxy.Engine == config.CaddyEngine {
		info.HTTPSPort = settings.Hostnames.HTTPSPort
	}
	return info
}

func printJSONTo(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
