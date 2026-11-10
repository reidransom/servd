package state

import (
	"fmt"
	"slices"

	"github.com/reidransom/servd/internal/config"
)

// NativeEngine identifies the dependency-free HTTP proxy.
const NativeEngine = "native"

// ProxyRuntime is the immutable public endpoint and hostname family of a
// launched proxy. The enclosing Entry still identifies the servd worker.
// A missing snapshot denotes a legacy native HTTP worker at Entry.Port.
type ProxyRuntime struct {
	Engine       string        `json:"engine"`
	Scheme       string        `json:"scheme"`
	BindHost     string        `json:"bind_host"`
	HTTPPort     int           `json:"http_port"`
	HTTPSPort    int           `json:"https_port"`
	TLD          string        `json:"tlds"`
	TLDsFallback []string      `json:"tlds_fallback"`
	EnableMDNS   bool          `json:"enable_mdns"`
	LANIP        string        `json:"lan_ip"`
	Caddy        *CaddyRuntime `json:"caddy,omitempty"`
}

// CaddyRuntime describes an owned child, not a separately managed service.
// It is reserved runtime metadata; starting Caddy is not supported yet.
type CaddyRuntime struct {
	PID          int    `json:"pid"`
	Identity     uint64 `json:"identity"`
	AdminAddress string `json:"admin_address"`
}

// NativeProxyRuntime freezes the settings actually used by the native worker.
func NativeProxyRuntime(settings config.Settings) *ProxyRuntime {
	return &ProxyRuntime{
		Engine: NativeEngine, Scheme: "http", BindHost: settings.BindHost,
		HTTPPort: settings.Hostnames.HTTPPort,
		TLD:      settings.Hostnames.TLD, TLDsFallback: append([]string{}, settings.Hostnames.TLDsFallback...),
		EnableMDNS: settings.Hostnames.EnableMDNS, LANIP: settings.Hostnames.LANIP,
	}
}

// Apply overlays launched settings without sharing the snapshot's fallback slice
// or changing next-start-only settings such as backend port allocation policy.
func (p ProxyRuntime) Apply(settings config.Settings) config.Settings {
	settings.BindHost = p.BindHost
	settings.Hostnames.HTTPPort = p.HTTPPort
	settings.Hostnames.HTTPS = false
	settings.Hostnames.TLD = p.TLD
	settings.Hostnames.TLDsFallback = slices.Clone(p.TLDsFallback)
	settings.Hostnames.EnableMDNS = p.EnableMDNS
	settings.Hostnames.LANIP = p.LANIP
	return settings
}

// Validate rejects inconsistent populated records rather than inferring an
// engine from a port. Caddy runtime support is not implemented yet.
func (p ProxyRuntime) Validate(port int) error {
	if p.Engine != NativeEngine {
		return fmt.Errorf("unsupported proxy runtime engine %q", p.Engine)
	}
	if p.Scheme != "http" || p.HTTPSPort != 0 || p.HTTPPort != port || p.Caddy != nil {
		return fmt.Errorf("inconsistent native proxy endpoint: scheme %q, port %d, HTTP %d, HTTPS %d", p.Scheme, port, p.HTTPPort, p.HTTPSPort)
	}
	settings := config.DefaultSettings()
	settings.BindHost = p.BindHost
	settings.Hostnames.HTTPPort = p.HTTPPort
	settings.Hostnames.TLD = p.TLD
	settings.Hostnames.TLDsFallback = p.TLDsFallback
	settings.Hostnames.EnableMDNS = p.EnableMDNS
	settings.Hostnames.LANIP = p.LANIP
	return settings.Validate()
}
