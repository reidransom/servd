package registration

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/state"
)

func testSettings() config.Settings {
	settings := config.DefaultSettings()
	settings.PortRangeStart = 42101
	settings.Hostnames.HTTPPort = 42100
	return settings
}

func mkSite(t *testing.T, root string, parts ...string) {
	t.Helper()
	dir := filepath.Join(append([]string{root}, parts...)...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".servd.toml"), []byte(`cmd = "serve"`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNextFreePortExhaustedRange(t *testing.T) {
	settings := testSettings()
	settings.PortRangeStart = 65535
	reg := &config.Registry{Sites: []config.Site{{Slug: "last-port", Port: 65535}}}
	if _, err := NextFreePort(reg, settings, nil); err == nil || !strings.Contains(err.Error(), "no free backend port") {
		t.Fatalf("exhausted range error = %v", err)
	}
	for _, start := range []int{0, -1, 65536} {
		settings.PortRangeStart = start
		if _, err := NextFreePort(&config.Registry{}, settings, nil); err == nil {
			t.Errorf("invalid range start %d succeeded", start)
		}
	}
}

func TestAddSite(t *testing.T) {
	root := t.TempDir()
	mkSite(t, root, "gamma")
	dir := filepath.Join(root, "gamma")

	reg := &config.Registry{}
	site, err := AddSite(reg, testSettings(), AddParams{Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	if site.Slug != "gamma" || site.Port != 42101 || site.Cmd != "" {
		t.Errorf("got %+v, want slug=gamma port=42101 without explicit command", site)
	}
	if len(reg.Sites) != 1 {
		t.Fatalf("registry: got %d sites", len(reg.Sites))
	}

	if _, err := AddSite(reg, testSettings(), AddParams{Path: dir}); err == nil {
		t.Error("duplicate path: want error, got nil")
	}
	mkSite(t, root, "other")
	if _, err := AddSite(reg, testSettings(), AddParams{Path: filepath.Join(root, "other"), Slug: "gamma"}); err == nil {
		t.Error("duplicate slug: want error, got nil")
	}
}

func TestAddSiteInfersPackageName(t *testing.T) {
	root := t.TempDir()
	mkSite(t, root, "directory-name")
	dir := filepath.Join(root, "directory-name")
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"@scope/Acme App"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	site, err := AddSite(&config.Registry{}, testSettings(), AddParams{Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	if site.Slug != "acme-app" {
		t.Fatalf("slug = %q, want package-derived acme-app", site.Slug)
	}
}

func TestAddSiteValidatesSlugAndHostPrefix(t *testing.T) {
	root := t.TempDir()
	mkSite(t, root, "site")
	dir := filepath.Join(root, "site")
	settings := testSettings()

	site, err := AddSite(&config.Registry{}, settings, AddParams{Path: dir, Slug: "acme", HostPrefix: "auth"})
	if err != nil {
		t.Fatal(err)
	}
	if site.Slug != "acme" || site.HostPrefix != "auth" {
		t.Fatalf("site identity = %+v", site)
	}
	if _, err := AddSite(&config.Registry{}, settings, AddParams{Path: dir, Slug: "Acme App"}); err == nil || !strings.Contains(err.Error(), "try \"acme-app\"") {
		t.Fatalf("invalid explicit slug error = %v", err)
	}
	if _, err := AddSite(&config.Registry{}, settings, AddParams{Path: dir, HostPrefix: "auth", NoWorktreePrefix: true}); err == nil {
		t.Fatal("conflicting prefix options succeeded")
	}
	withoutPrefix, err := AddSite(&config.Registry{}, settings, AddParams{Path: dir, NoWorktreePrefix: true})
	if err != nil {
		t.Fatal(err)
	}
	if withoutPrefix.HostPrefix != "" {
		t.Fatalf("suppressed prefix = %q", withoutPrefix.HostPrefix)
	}
}

func TestAddSiteRejectsHostnameOverflowWithoutRegistering(t *testing.T) {
	settings := testSettings()
	label := strings.Repeat("a", 62)
	settings.Hostnames.TLDsFallback = []string{strings.Join([]string{label, label, label, label}, ".")}
	reg := &config.Registry{}
	_, err := AddSite(reg, settings, AddParams{
		Path: t.TempDir(), Slug: "acme", HostPrefix: "auth", Port: 42101, Cmd: "serve",
	})
	if err == nil || !strings.Contains(err.Error(), "253-character") {
		t.Fatalf("AddSite must reject an overflowing fallback: %v", err)
	}
	if reg.Find("acme") != nil {
		t.Fatal("invalid hostname was registered")
	}
}

func TestAddSiteUndetectable(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "empty")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	reg := &config.Registry{}
	if _, err := AddSite(reg, testSettings(), AddParams{Path: dir}); err == nil {
		t.Error("undetectable dir without cmd: want error, got nil")
	}
	site, err := AddSite(reg, testSettings(), AddParams{Path: dir, Cmd: "python -m http.server {port}"})
	if err != nil {
		t.Fatal(err)
	}
	if site.Cmd != "python -m http.server {port}" || reg.Sites[0].Cmd != site.Cmd {
		t.Errorf("got %+v, want explicit Cmd persisted", site)
	}
}

func TestAddSiteExplicitCommandDoesNotReadMalformedRepositoryConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".servd.toml"), []byte("not toml [[["), 0o644); err != nil {
		t.Fatal(err)
	}
	site, err := AddSite(&config.Registry{}, testSettings(), AddParams{Path: dir, Cmd: "serve"})
	if err != nil {
		t.Fatal(err)
	}
	if site.Cmd != "serve" {
		t.Fatalf("site command = %q, want explicit command", site.Cmd)
	}
}

func TestRenameSite(t *testing.T) {
	reg := &config.Registry{Sites: []config.Site{
		{Slug: "alpha", Path: "/alpha", Port: 42101, Cmd: "serve"},
		{Slug: "beta", Path: "/beta", Port: 42102},
	}}

	renamed, err := RenameSite(reg, testSettings(), "alpha", "gamma")
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Slug != "gamma" || renamed.Path != "/alpha" || renamed.Port != 42101 || renamed.Cmd != "serve" {
		t.Fatalf("renamed site = %+v", renamed)
	}
	if reg.Find("alpha") != nil || reg.Find("gamma") == nil {
		t.Fatalf("registry after rename = %+v", reg.Sites)
	}
}

func TestRenameSiteRejectsInvalidOrDuplicateSlug(t *testing.T) {
	for _, newSlug := range []string{"Bad Slug", "beta"} {
		reg := &config.Registry{Sites: []config.Site{{Slug: "alpha"}, {Slug: "beta"}}}
		if _, err := RenameSite(reg, testSettings(), "alpha", newSlug); err == nil {
			t.Errorf("rename to %q succeeded", newSlug)
		}
		if reg.Find("alpha") == nil {
			t.Errorf("rename to %q mutated registry after error: %+v", newSlug, reg.Sites)
		}
	}
}

func TestRenameSiteRejectsHostnameOverflowWithoutChangingIdentity(t *testing.T) {
	settings := testSettings()
	label := strings.Repeat("a", 60)
	settings.Hostnames.TLDsFallback = []string{strings.Join([]string{label, label, label, label}, ".")}
	reg := &config.Registry{Sites: []config.Site{{Slug: "a", HostPrefix: "auth"}}}
	if _, err := settings.RouteHostnames(reg.Sites[0]); err != nil {
		t.Fatal(err)
	}
	_, err := RenameSite(reg, settings, "a", strings.Repeat("b", 63))
	if err == nil || !strings.Contains(err.Error(), "253-character") {
		t.Fatalf("RenameSite must reject an overflowing fallback: %v", err)
	}
	if reg.Sites[0].Slug != "a" || reg.Sites[0].HostPrefix != "auth" {
		t.Fatalf("failed rename changed stored identity: %+v", reg.Sites[0])
	}
}

func TestRegistrationReservesDesiredAndLaunchedPublicPorts(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	desired := testSettings()
	desired.Proxy.Engine, desired.Hostnames.HTTPS = config.CaddyEngine, true
	desired.Hostnames.HTTPPort, desired.Hostnames.HTTPSPort = 42120, 42121
	if err := config.SaveSettings(desired); err != nil {
		t.Fatal(err)
	}
	launched := desired
	launched.Hostnames.HTTPPort, launched.Hostnames.HTTPSPort = 42122, 42123
	if err := state.Mutate(func(st *state.State) error {
		st.Entries["__proxy"] = state.Entry{
			Slug: "__proxy", PID: os.Getpid(), Identity: identity, Port: launched.PublicPort(),
			Proxy: state.CaddyProxyRuntime(launched, state.CaddyRuntime{PID: os.Getpid(), Identity: identity, AdminAddress: "127.0.0.1:19019"}),
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, port := range []int{42120, 42121, 42122, 42123} {
		// Even a caller holding only the effective/display settings must reserve
		// the next-start listeners as well as the launched ones.
		settings := launched
		settings.PortRangeStart = port
		reg := &config.Registry{}
		if _, err := AddSite(reg, settings, AddParams{Path: t.TempDir(), Slug: "explicit", Port: port, Cmd: "serve"}); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("explicit public port %d was not rejected: %v", port, err)
		}
		site, err := AddSite(reg, settings, AddParams{Path: t.TempDir(), Slug: "automatic", Cmd: "serve"})
		if err != nil {
			t.Fatal(err)
		}
		if site.Port <= 42123 {
			t.Fatalf("allocation from %d selected public port %d", port, site.Port)
		}
	}
}

func TestNativeUnusedHTTPSAndDeadLivePortsRemainAvailable(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	settings := testSettings()
	settings.Hostnames.HTTPSPort, settings.PortRangeStart = port, port
	if err := state.Mutate(func(st *state.State) error {
		st.Entries["__proxy"] = state.Entry{Slug: "__proxy", Port: port}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	site, err := AddSite(&config.Registry{}, settings, AddParams{Path: t.TempDir(), Slug: "native", Cmd: "serve"})
	if err != nil || site.Port != port {
		t.Fatalf("unused native HTTPS/dead listener reserved port %d: %+v, %v", port, site, err)
	}
}

func TestRegistrationReservesLegacyNativeLivePort(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Mutate(func(st *state.State) error {
		st.Entries["__proxy"] = state.Entry{Slug: "__proxy", PID: os.Getpid(), Identity: identity, Port: 42125}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	settings := testSettings()
	settings.PortRangeStart = 42125
	site, err := AddSite(&config.Registry{}, settings, AddParams{Path: t.TempDir(), Slug: "legacy", Cmd: "serve"})
	if err != nil || site.Port <= 42125 {
		t.Fatalf("legacy listener was allocated: %+v, %v", site, err)
	}
}
