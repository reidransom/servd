package state

import (
	"fmt"
	"net"
	"slices"
	"strconv"

	"github.com/reidransom/servd/internal/config"
)

// NativeEngine identifies the dependency-free HTTP proxy.
const NativeEngine = config.NativeEngine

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

// CaddyProxyRuntime freezes the public settings and the owned child identity.
func CaddyProxyRuntime(settings config.Settings, child CaddyRuntime) *ProxyRuntime {
	p := NativeProxyRuntime(settings)
	p.Engine, p.Scheme = config.CaddyEngine, "https"
	p.HTTPSPort = settings.Hostnames.HTTPSPort
	p.Caddy = &child
	return p
}

// Apply overlays launched settings without sharing the snapshot's fallback slice
// or changing next-start-only settings such as backend port allocation policy.
func (p ProxyRuntime) Apply(settings config.Settings) config.Settings {
	settings.BindHost = p.BindHost
	settings.Proxy.Engine = p.Engine
	settings.Hostnames.HTTPPort = p.HTTPPort
	settings.Hostnames.HTTPS = p.Engine == config.CaddyEngine
	if p.HTTPSPort != 0 {
		settings.Hostnames.HTTPSPort = p.HTTPSPort
	}
	settings.Hostnames.TLD = p.TLD
	settings.Hostnames.TLDsFallback = slices.Clone(p.TLDsFallback)
	settings.Hostnames.EnableMDNS = p.EnableMDNS
	settings.Hostnames.LANIP = p.LANIP
	return settings
}

// Validate rejects inconsistent populated records rather than inferring an engine.
func (p ProxyRuntime) Validate(port int) error {
	switch p.Engine {
	case config.NativeEngine:
		if p.Scheme != "http" || p.HTTPSPort != 0 || p.HTTPPort != port || p.Caddy != nil {
			return fmt.Errorf("inconsistent native proxy endpoint")
		}
	case config.CaddyEngine:
		if p.Scheme != "https" || p.HTTPSPort != port || p.Caddy == nil || p.Caddy.PID <= 0 || p.Caddy.Identity == 0 {
			return fmt.Errorf("inconsistent Caddy proxy endpoint or child identity")
		}
		host, text, err := net.SplitHostPort(p.Caddy.AdminAddress)
		adminPort, portErr := strconv.Atoi(text)
		if err != nil || host != "127.0.0.1" || portErr != nil || adminPort < 1024 || adminPort > 65535 || strconv.Itoa(adminPort) != text || adminPort == p.HTTPPort || adminPort == p.HTTPSPort {
			return fmt.Errorf("invalid private Caddy admin endpoint")
		}
	default:
		return fmt.Errorf("unsupported proxy runtime engine %q", p.Engine)
	}
	settings := p.Apply(config.DefaultSettings())
	return settings.Validate()
}
