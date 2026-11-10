package commands

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/launcher"
	"github.com/reidransom/servd/internal/proxy"
	"github.com/reidransom/servd/internal/state"
)

func TestStatusSites(t *testing.T) {
	registry := &config.Registry{Sites: []config.Site{
		{Slug: "alpha", Port: 4001},
		{Slug: "bravo", Port: 4002},
	}}

	all, err := statusSites(registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("statusSites without slug returned %d sites, want 2", len(all))
	}

	sites, err := statusSites(registry, []string{"bravo"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 1 || sites[0].Slug != "bravo" {
		t.Fatalf("statusSites for bravo = %#v, want only bravo", sites)
	}

	_, err = statusSites(registry, []string{"missing"})
	if err == nil || !strings.Contains(err.Error(), `unknown site "missing"`) {
		t.Fatalf("statusSites missing error = %v, want unknown-site error", err)
	}
}

func TestStatusCommandAcceptsAtMostOneSlug(t *testing.T) {
	command := newStatusCmd()
	if err := command.Args(command, []string{"alpha", "bravo"}); err == nil {
		t.Fatal("status accepted multiple slugs")
	}
}

func TestStatusCommandIsolatesInvalidSite(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	project := t.TempDir()
	registry := &config.Registry{Sites: []config.Site{
		{Slug: "valid", Path: project, Port: 4001, Cmd: "sleep 30"},
		{Slug: "invalid", Path: project, Port: 4002},
	}}
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}

	var aggregate bytes.Buffer
	all := newStatusCmd()
	all.SetOut(&aggregate)
	all.SetErr(&bytes.Buffer{})
	all.SilenceErrors, all.SilenceUsage = true, true
	if err := all.Execute(); err != nil {
		t.Fatalf("aggregate status = %v", err)
	}
	if got := aggregate.String(); !strings.Contains(got, "valid") || !strings.Contains(got, "invalid") || !strings.Contains(got, "error") {
		t.Errorf("aggregate status = %q, want both rows and the invalid error", got)
	}

	var named bytes.Buffer
	one := newStatusCmd()
	one.SetOut(&named)
	one.SetErr(&bytes.Buffer{})
	one.SilenceErrors, one.SilenceUsage = true, true
	one.SetArgs([]string{"invalid"})
	if err := one.Execute(); err == nil || !strings.Contains(err.Error(), "no command configured") {
		t.Fatalf("named invalid status error = %v, want command-resolution error", err)
	}
	if got := named.String(); !strings.Contains(got, "invalid") || !strings.Contains(got, "error") {
		t.Errorf("named status = %q, want rendered invalid row", got)
	}

	var structured bytes.Buffer
	jsonStatus := newStatusCmd()
	jsonStatus.SetOut(&structured)
	jsonStatus.SetErr(&bytes.Buffer{})
	jsonStatus.SilenceErrors, jsonStatus.SilenceUsage = true, true
	jsonStatus.SetArgs([]string{"--json", "invalid"})
	if err := jsonStatus.Execute(); err == nil {
		t.Fatal("named JSON status should return a resolution error")
	}
	if got := structured.String(); !strings.Contains(got, `"status": "error"`) || !strings.Contains(got, `"error":`) {
		t.Errorf("structured status = %q, want status and error", got)
	} else if strings.Contains(got, `"launcher"`) || strings.Contains(got, `"source"`) {
		t.Errorf("structured status exposes removed command metadata: %s", got)
	}
}

func TestStatusDefaultsToCurrentDirectory(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	t.Chdir(project)
	if err := os.WriteFile(filepath.Join(project, ".servd.toml"), []byte("not toml [[["), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := &config.Registry{Sites: []config.Site{
		{Slug: "custom-slug", Path: project, Port: 4001},
		{Slug: "other", Path: t.TempDir(), Port: 4002, Cmd: "sleep 30"},
	}}
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		args    []string
		slug    string
		wantErr bool
	}{
		{name: "implicit text", slug: "custom-slug", wantErr: true},
		{name: "implicit JSON", args: []string{"--json"}, slug: "custom-slug", wantErr: true},
		{name: "explicit override", args: []string{"other", "--json"}, slug: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			cmd := newStatusCmd()
			cmd.SetOut(&out)
			cmd.SetErr(&bytes.Buffer{})
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			if (err != nil) != tc.wantErr {
				t.Fatalf("status error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "custom-slug") {
				t.Fatalf("status error = %v, want current site's error", err)
			}
			if len(tc.args) == 0 {
				if !strings.Contains(out.String(), tc.slug) || strings.Contains(out.String(), "other") {
					t.Fatalf("status = %s, want only %s", &out, tc.slug)
				}
				return
			}
			var payload struct {
				Sites []struct {
					Slug string `json:"slug"`
				} `json:"sites"`
			}
			if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload.Sites) != 1 || payload.Sites[0].Slug != tc.slug {
				t.Fatalf("status = %s, want only %s", &out, tc.slug)
			}
		})
	}
}

func TestAddCommandVectorReportsSourceAndWhich(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	vector := []string{"echo", "hello world", "&&"}
	wantCommand := launcher.ShellJoin(vector)

	var addOutput bytes.Buffer
	add := newAddCmd()
	add.SetOut(&addOutput)
	add.SetArgs(append([]string{"--slug", "example", project, "--"}, vector...))
	if err := add.Execute(); err != nil {
		t.Fatalf("add explicit command: %v", err)
	}
	if got := addOutput.String(); !strings.Contains(got, "source: explicit") || !strings.Contains(got, "command: "+wantCommand) {
		t.Fatalf("add output = %q, want explicit source and %q", got, wantCommand)
	}

	registry, err := config.LoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if site := registry.Find("example"); site == nil || site.Cmd != wantCommand {
		t.Fatalf("registered site = %#v, want command %q", site, wantCommand)
	}

	var whichOutput bytes.Buffer
	which := newWhichCmd()
	which.SetOut(&whichOutput)
	which.SetArgs([]string{"example"})
	if err := which.Execute(); err != nil {
		t.Fatalf("which explicit site: %v", err)
	}
	if got, want := whichOutput.String(), "source: explicit\ncommand: "+wantCommand+"\n"; got != want {
		t.Fatalf("which output = %q, want %q", got, want)
	}
}

func TestAddUsesActiveProxyPortInURL(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Mutate(func(s *state.State) error {
		s.Entries[proxy.Slug] = state.Entry{
			Slug: proxy.Slug, PID: os.Getpid(), Identity: identity, Port: 80,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	project := t.TempDir()
	var output bytes.Buffer
	command := newAddCmd()
	command.SetOut(&output)
	command.SetArgs([]string{"--slug", "example", project, "--", "echo"})
	if err := command.Execute(); err != nil {
		t.Fatalf("add site: %v", err)
	}
	if got, want := output.String(), "\n  http://example.localhost/\n"; !strings.Contains(got, want) {
		t.Fatalf("add output = %q, want active proxy URL containing %q", got, want)
	}
}

func TestAddRejectsRemovedCmdFlagAndInvalidCommandVector(t *testing.T) {
	t.Run("removed cmd flag", func(t *testing.T) {
		command := newAddCmd()
		command.SetArgs([]string{"--cmd", "echo", "."})
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "unknown flag: --cmd") {
			t.Fatalf("add --cmd error = %v, want unknown flag", err)
		}
	})

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "missing command", args: []string{".", "--"}, want: "no command given after --"},
		{name: "multiple paths", args: []string{".", "other", "--", "echo"}, want: "expected exactly one <path> before --"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := newAddCmd()
			command.SetArgs(tc.args)
			if err := command.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("add %v error = %v, want %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestURLCommandsFollowLiveEndpointThenDesiredAfterStop(t *testing.T) {
	for _, engine := range []string{config.NativeEngine, config.CaddyEngine} {
		t.Run(engine, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			listen := func() net.Listener {
				t.Helper()
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ln.Close() })
				return ln
			}
			httpListener, httpsListener := listen(), listen()
			httpPort := httpListener.Addr().(*net.TCPAddr).Port
			httpsPort := httpsListener.Addr().(*net.TCPAddr).Port
			identity, err := state.ProcessIdentity(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			active := config.DefaultSettings()
			active.Proxy.Engine = engine
			active.Hostnames.HTTPS = engine == config.CaddyEngine
			active.Hostnames.HTTPPort, active.Hostnames.HTTPSPort = httpPort, httpsPort
			active.Hostnames.TLDsFallback = []string{"example.test", "localhost", "example.test"}
			runtime := state.NativeProxyRuntime(active)
			scheme, publicPort, publicHTTPS := "http", httpPort, 0
			if engine == config.CaddyEngine {
				scheme, publicPort, publicHTTPS = "https", httpsPort, httpsPort
				admin := listen()
				runtime = state.CaddyProxyRuntime(active, state.CaddyRuntime{
					PID: os.Getpid(), Identity: identity, AdminAddress: admin.Addr().String(),
				})
			}
			if err := state.Mutate(func(st *state.State) error {
				st.Entries[proxy.Slug] = state.Entry{
					Slug: proxy.Slug, PID: os.Getpid(), Identity: identity, Port: publicPort, Proxy: runtime,
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			desired := config.DefaultSettings()
			desired.BindHost = "127.0.0.2"
			desired.Hostnames.TLD = "next.test"
			desired.Hostnames.TLDsFallback = []string{"fallback.test"}
			desired.Hostnames.HTTPPort = 18080
			if engine == config.NativeEngine {
				desired.Proxy.Engine, desired.Hostnames.HTTPS = config.CaddyEngine, true
			}
			if err := config.SaveSettings(desired); err != nil {
				t.Fatal(err)
			}
			site := config.Site{Slug: "app", HostPrefix: "auth", Path: t.TempDir(), Port: 1, Cmd: "echo app"}
			if err := (&config.Registry{Sites: []config.Site{site}}).Save(); err != nil {
				t.Fatal(err)
			}
			execute := func(args ...string) string {
				t.Helper()
				cmd := newRootCmd()
				var out bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetErr(&bytes.Buffer{})
				cmd.SetArgs(args)
				if err := cmd.Execute(); err != nil {
					t.Fatalf("%v: %v", args, err)
				}
				return out.String()
			}
			check := func(wantURL, wantLanding, wantPattern, wantFallback, wantEngine, wantScheme string, wantPort, wantHTTP, wantHTTPS int, running, accepting bool) {
				t.Helper()
				link := execute("link", "app")
				if link != wantURL+"\n" {
					t.Fatalf("link = %q, want %q", link, wantURL+"\n")
				}
				copied := execute("copy", "app")
				const prefix = "\x1b]52;c;"
				if !strings.HasPrefix(copied, prefix) {
					t.Fatalf("copy = %q, want OSC 52 only", copied)
				}
				encoded := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(copied, prefix), "\a"), "\x1b\\")
				text, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil || string(text) != wantURL {
					t.Fatalf("decoded copy = %q, %v; want link URL %q", text, err, wantURL)
				}
				if got := execute("status", "app"); !strings.Contains(got, wantURL) {
					t.Fatalf("human status lacks link URL: %s", got)
				}
				raw := execute("status", "app", "--json")
				var status struct {
					Proxy proxyInfo  `json:"proxy"`
					Sites []siteInfo `json:"sites"`
				}
				if err := json.Unmarshal([]byte(raw), &status); err != nil {
					t.Fatal(err)
				}
				p := status.Proxy
				if p.Engine != wantEngine || p.Scheme != wantScheme || p.Port != wantPort || p.HTTPPort != wantHTTP || p.HTTPSPort != wantHTTPS || p.Running != running || p.Accepting != accepting || p.LandingURL != wantLanding || p.PrimaryURLPattern != wantPattern {
					t.Fatalf("public endpoint disagrees with link/availability: %s", raw)
				}
				if len(status.Sites) != 1 || status.Sites[0].URL != wantURL || status.Sites[0].DirectURL != "http://127.0.0.1:1/" || status.Sites[0].Port != 1 || !reflect.DeepEqual(status.Sites[0].FallbackURLs, []string{wantFallback}) {
					t.Fatalf("public/backend site URLs disagree: %s", raw)
				}
				for _, private := range []string{`"caddy":`, `"admin_address":`, `"identity":`, `"bind_host":`} {
					if strings.Contains(raw, private) {
						t.Fatalf("public JSON leaked private or redundant field %q: %s", private, raw)
					}
				}
				var public struct {
					Proxy map[string]json.RawMessage `json:"proxy"`
				}
				if err := json.Unmarshal([]byte(raw), &public); err != nil {
					t.Fatal(err)
				}
				if _, exists := public.Proxy["url"]; exists {
					t.Fatalf("redundant proxy.url alias: %s", raw)
				}
				for _, key := range []string{"engine", "scheme", "http_port", "https_port", "landing_url"} {
					if _, ok := public.Proxy[key]; !ok {
						t.Fatalf("missing always-present %s: %s", key, raw)
					}
				}
			}
			base := fmt.Sprintf("%s://", scheme)
			suffix := fmt.Sprintf(":%d/", publicPort)
			check(base+"auth.app.localhost"+suffix, base+"servd.localhost"+suffix, base+"<slug>.localhost"+suffix, base+"auth.app.example.test"+suffix, engine, scheme, publicPort, httpPort, publicHTTPS, true, true)
			if engine == config.CaddyEngine {
				_ = httpsListener.Close()
				check(base+"auth.app.localhost"+suffix, base+"servd.localhost"+suffix, base+"<slug>.localhost"+suffix, base+"auth.app.example.test"+suffix, engine, scheme, publicPort, httpPort, publicHTTPS, true, false)
			}
			if err := state.Mutate(func(st *state.State) error {
				delete(st.Entries, proxy.Slug)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if engine == config.NativeEngine {
				check("https://auth.app.next.test/", "https://servd.next.test/", "https://<slug>.next.test/", "https://auth.app.fallback.test/", "caddy", "https", 443, 18080, 443, false, false)
			} else {
				check("http://auth.app.next.test:18080/", "http://servd.next.test:18080/", "http://<slug>.next.test:18080/", "http://auth.app.fallback.test:18080/", "native", "http", 18080, 18080, 0, false, false)
			}
		})
	}
}
