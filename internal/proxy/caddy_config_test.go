package proxy

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/reidransom/servd/internal/config"
)

func TestGenerateCaddyConfigRejectsInvalidInventory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		sites []config.Site
		want  string
	}{
		{"invalid route after valid site", []config.Site{{Slug: "valid", Port: 4001}, {Slug: "bad.name", Port: 4002}}, "site slug"},
		{"missing backend", []config.Site{{Slug: "demo"}}, "backend port"},
		{"invalid backend", []config.Site{{Slug: "demo", Port: 65536}}, "backend port"},
		{"HTTP proxy loop", []config.Site{{Slug: "demo", Port: 8080}}, "conflicts"},
		{"HTTPS proxy loop", []config.Site{{Slug: "demo", Port: 8443}}, "conflicts"},
		{"admin upstream", []config.Site{{Slug: "demo", Port: 49201}}, "conflicts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := GenerateCaddyConfig(config.DefaultSettings(), tc.sites, caddyTestOptions(t))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q error, got %v", tc.want, err)
			}
		})
	}
}

func TestGenerateCaddyConfigRejectsAmbiguousOwners(t *testing.T) {
	for _, tc := range []struct {
		name     string
		suffix   string
		fallback []string
		sites    []config.Site
	}{
		{"duplicate owner", "localhost", nil, []config.Site{{Slug: "demo", Port: 4001}, {Slug: "demo", Port: 4002}}},
		{"worktree owner", "localhost", nil, []config.Site{{Slug: "demo", HostPrefix: "auth", Port: 4001}, {Slug: "auth", Port: 4002}}},
		{"landing primary", "localhost", nil, []config.Site{{Slug: "servd", Port: 4001}}},
		// A fallback can equal the landing even when the primary app does not.
		{"landing fallback", "demo.localhost", []string{"localhost"}, []config.Site{{Slug: "demo", HostPrefix: "servd", Port: 4001}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := config.DefaultSettings()
			settings.Hostnames.TLD = tc.suffix
			settings.Hostnames.TLDsFallback = tc.fallback
			// Stored identities may overlap via nested suffixes, not only slugs.
			if tc.name == "worktree owner" {
				settings.Hostnames.TLDsFallback = []string{"demo.localhost"}
			}
			_, err := GenerateCaddyConfig(settings, tc.sites, caddyTestOptions(t))
			if err == nil || !strings.Contains(err.Error(), "hostname collision") {
				t.Fatalf("expected hostname collision, got %v", err)
			}
		})
	}
}

func TestGenerateCaddyConfigRejectsInvalidEndpoints(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*config.Settings, *CaddyConfigOptions)
	}{
		{"HTTP zero", func(s *config.Settings, _ *CaddyConfigOptions) { s.Hostnames.HTTPPort = 0 }},
		{"HTTP overflow", func(s *config.Settings, _ *CaddyConfigOptions) { s.Hostnames.HTTPPort = 65536 }},
		{"HTTPS zero", func(_ *config.Settings, o *CaddyConfigOptions) { o.HTTPSPort = 0 }},
		{"HTTPS overflow", func(_ *config.Settings, o *CaddyConfigOptions) { o.HTTPSPort = 65536 }},
		{"same public ports", func(s *config.Settings, o *CaddyConfigOptions) { o.HTTPSPort = s.Hostnames.HTTPPort }},
		{"public admin", func(_ *config.Settings, o *CaddyConfigOptions) { o.AdminAddress = "0.0.0.0:49201" }},
		{"DNS admin", func(_ *config.Settings, o *CaddyConfigOptions) { o.AdminAddress = "localhost:49201" }},
		{"privileged admin", func(_ *config.Settings, o *CaddyConfigOptions) { o.AdminAddress = "127.0.0.1:443" }},
		{"admin overflow", func(_ *config.Settings, o *CaddyConfigOptions) { o.AdminAddress = "127.0.0.1:65536" }},
		{"admin HTTP conflict", func(_ *config.Settings, o *CaddyConfigOptions) { o.AdminAddress = "127.0.0.1:8080" }},
		{"admin HTTPS conflict", func(_ *config.Settings, o *CaddyConfigOptions) { o.AdminAddress = "127.0.0.1:8443" }},
		{"malformed bind", func(s *config.Settings, _ *CaddyConfigOptions) { s.BindHost = "127.0.0.1:9000" }},
		{"missing storage", func(_ *config.Settings, o *CaddyConfigOptions) { o.StorageRoot = "" }},
		{"relative storage", func(_ *config.Settings, o *CaddyConfigOptions) { o.StorageRoot = "data" }},
		{"invalid empty inventory suffix", func(s *config.Settings, _ *CaddyConfigOptions) { s.Hostnames.TLD = "bad name" }},
		{"invalid empty inventory fallback", func(s *config.Settings, _ *CaddyConfigOptions) { s.Hostnames.TLDsFallback = []string{"bad name"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings, options := config.DefaultSettings(), caddyTestOptions(t)
			tc.change(&settings, &options)
			if _, err := GenerateCaddyConfig(settings, nil, options); err == nil {
				t.Fatal("invalid endpoint/inventory accepted")
			}
		})
	}
}

func caddyTestOptions(t *testing.T) CaddyConfigOptions {
	t.Helper()
	return CaddyConfigOptions{HTTPSPort: 8443, AdminAddress: "127.0.0.1:49201", StorageRoot: filepath.Join(t.TempDir(), "data")}
}
