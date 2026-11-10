package app

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/proxy"
	"github.com/reidransom/servd/internal/state"
)

func TestFmtDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{45 * time.Second, "45s"},
		{90 * time.Second, "1m30s"},
		{3*time.Hour + 5*time.Minute, "3h5m"},
	}
	for _, c := range cases {
		if got := FmtDuration(c.d); got != c.want {
			t.Errorf("FmtDuration(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestDash(t *testing.T) {
	if Dash("") != "-" || Dash("x") != "x" {
		t.Error("Dash should substitute '-' only for empty strings")
	}
}

func TestLoadRejectsInvalidRegisteredHostnames(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings := config.DefaultSettings()
	label := strings.Repeat("a", 62)
	settings.Hostnames.TLDsFallback = []string{strings.Join([]string{label, label, label, label}, ".")}
	if err := config.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	registry := &config.Registry{Sites: []config.Site{{Slug: "acme", HostPrefix: "auth"}}}
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := Load(); err == nil || !strings.Contains(err.Error(), "253-character") {
		t.Fatalf("Load must reject a fallback that overflows with the stored site identity: %v", err)
	}
}

func TestLoadRetainsDesiredSettingsWhileValidatingLiveRoutes(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	launched := config.DefaultSettings()
	launched.Hostnames.HTTPPort = 48080
	desired := config.DefaultSettings()
	desired.Hostnames.HTTPPort = 49090
	label := strings.Repeat("a", 62)
	desired.Hostnames.TLDsFallback = []string{strings.Join([]string{label, label, label, label}, ".")}
	if err := config.SaveSettings(desired); err != nil {
		t.Fatal(err)
	}
	site := config.Site{Slug: "acme", HostPrefix: "auth"}
	if err := (&config.Registry{Sites: []config.Site{site}}).Save(); err != nil {
		t.Fatal(err)
	}
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Mutate(func(st *state.State) error {
		st.Entries[proxy.Slug] = state.Entry{Slug: proxy.Slug, PID: os.Getpid(), Identity: identity, Port: 48080, Proxy: state.NativeProxyRuntime(launched)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	settings, _, st, err := Load()
	if err != nil {
		t.Fatalf("unapplied hostname edit displaced valid live routes: %v", err)
	}
	if got := proxy.EffectiveSettings(settings, st).SiteURL(site); got != "http://auth.acme.localhost:48080/" {
		t.Fatalf("active URL = %q", got)
	}
	if settings.Hostnames.HTTPPort != 49090 || len(settings.Hostnames.TLDsFallback) != 1 {
		t.Fatal("application replaced desired next-start settings with its live overlay")
	}
	if err := state.Delete(proxy.Slug); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := Load(); err == nil || !strings.Contains(err.Error(), "253-character") {
		t.Fatalf("stopped application must validate desired route family: %v", err)
	}
}

func TestLoadWithoutConfigDescribesPreferredFirstRunEndpoint(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings, _, st, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := proxy.EffectiveSettings(settings, st).SiteURL(config.Site{Slug: "demo"}); got != "http://demo.localhost/" {
		t.Fatalf("first-run prospective URL = %q", got)
	}
	if running, _ := proxy.Running(st); running {
		t.Fatal("prospective endpoint reported a running proxy")
	}
}
