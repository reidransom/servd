package state

import (
	"testing"

	"github.com/reidransom/servd/internal/config"
)

func TestCaddyRuntimeRequiresConsistentOwnedEndpoints(t *testing.T) {
	settings := config.DefaultSettings()
	settings.Proxy.Engine = config.CaddyEngine
	settings.Hostnames.HTTPS = true
	settings.Hostnames.HTTPPort, settings.Hostnames.HTTPSPort = 18080, 18443
	for _, tc := range []struct {
		name   string
		change func(*ProxyRuntime)
	}{
		{"valid", func(*ProxyRuntime) {}},
		{"missing child", func(p *ProxyRuntime) { p.Caddy = nil }},
		{"missing identity", func(p *ProxyRuntime) { p.Caddy.Identity = 0 }},
		{"missing PID", func(p *ProxyRuntime) { p.Caddy.PID = 0 }},
		{"nonprivate admin", func(p *ProxyRuntime) { p.Caddy.AdminAddress = "0.0.0.0:19019" }},
		{"privileged admin", func(p *ProxyRuntime) { p.Caddy.AdminAddress = "127.0.0.1:80" }},
		{"public admin collision", func(p *ProxyRuntime) { p.Caddy.AdminAddress = "127.0.0.1:18443" }},
		{"duplicate public ports", func(p *ProxyRuntime) { p.HTTPPort = p.HTTPSPort }},
		{"HTTP Caddy", func(p *ProxyRuntime) { p.Scheme = "http" }},
		{"wrong primary port", func(p *ProxyRuntime) { p.HTTPSPort++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := CaddyProxyRuntime(settings, CaddyRuntime{PID: 123, Identity: 456, AdminAddress: "127.0.0.1:19019"})
			tc.change(p)
			err := p.Validate(18443)
			if (err == nil) != (tc.name == "valid") {
				t.Fatalf("runtime validity = %v", err)
			}
		})
	}
}
