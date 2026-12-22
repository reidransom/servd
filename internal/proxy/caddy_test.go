package proxy

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/state"
)

func caddySettings() config.Settings {
	settings := config.DefaultSettings()
	settings.Proxy.Engine = config.CaddyEngine
	settings.Hostnames.HTTPS = true
	settings.Hostnames.HTTPPort, settings.Hostnames.HTTPSPort = 18080, 18443
	return settings
}

func TestWaitCaddyRouteRequiresAppliedHostAndLivePort(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings := caddySettings()
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	child := state.CaddyRuntime{PID: os.Getpid(), Identity: identity, AdminAddress: "127.0.0.1:19019"}
	site := config.Site{Slug: "demo", HostPrefix: "branch", Port: 4001}
	st := &state.State{Entries: map[string]state.Entry{
		Slug:      {PID: os.Getpid(), Identity: identity, Port: settings.PublicPort(), Proxy: state.CaddyProxyRuntime(settings, child)},
		site.Slug: {PID: os.Getpid(), Identity: identity, Port: 4002},
	}}
	write := func(name string, admin string, sites ...config.Site) {
		t.Helper()
		options := CaddyConfigOptions{HTTPSPort: settings.PublicPort(), AdminAddress: admin, StorageRoot: caddyPath("data")}
		data, err := GenerateCaddyConfig(settings, sites, options)
		if err != nil {
			t.Fatal(err)
		}
		if err := config.WriteAtomic(caddyPath(name), data); err != nil {
			t.Fatal(err)
		}
	}
	live := site
	live.Port = 4002
	// Missing config.json during initial controller startup waits until deadline.
	if err := WaitCaddyRoute(settings, site, st, time.Now()); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("missing config.json should time out rather than fail immediately: %v", err)
	}
	write("candidate.json", child.AdminAddress, live)
	write("config.json", child.AdminAddress, site, config.Site{Slug: "other", Port: live.Port})
	if err := WaitCaddyRoute(settings, site, st, time.Now()); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("unverified candidate or stale port passed readiness: %v", err)
	}
	write("config.json", "127.0.0.1:19020", live)
	if err := WaitCaddyRoute(settings, site, st, time.Now()); err == nil {
		t.Fatal("another controller's route passed readiness")
	}
	write("config.json", child.AdminAddress, live)
	if err := WaitCaddyRoute(settings, site, st, time.Now()); err != nil {
		t.Fatalf("verified live port was not ready: %v", err)
	}
}

func TestMissingCaddyLeavesNoRuntimeOrFallback(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	settings := caddySettings()
	if _, err := StartBackground(settings); err == nil {
		t.Fatal("missing Caddy background start succeeded")
	}
	called := false
	if err := ServeForeground(settings, func(config.Settings) { called = true }); err == nil {
		t.Fatal("missing Caddy foreground start succeeded")
	}
	if called {
		t.Fatal("foreground reported success before startup")
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := st.Get(Slug); exists {
		t.Fatal("failed Caddy startup left runtime state")
	}
	if Accepting(settings) {
		t.Fatal("failed Caddy startup acquired public listeners")
	}
}

func TestLiveCaddySnapshotWinsAndDeadChildDoesNot(t *testing.T) {
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	launched := caddySettings()
	launched.Hostnames.TLD = "live.test"
	entry := state.Entry{Slug: Slug, PID: os.Getpid(), Identity: identity, Port: 18443, Proxy: state.CaddyProxyRuntime(launched, state.CaddyRuntime{PID: os.Getpid(), Identity: identity, AdminAddress: "127.0.0.1:19019"})}
	desired := config.DefaultSettings()
	st := &state.State{Entries: map[string]state.Entry{Slug: entry}}
	effective := EffectiveSettings(desired, st)
	if !state.EntryAlive(entry) || effective.Proxy.Engine != config.CaddyEngine || effective.PublicPort() != 18443 || effective.SiteURL(config.Site{Slug: "demo"}) != "https://demo.live.test:18443/" {
		t.Fatalf("live endpoint did not win: %+v", effective)
	}
	if result, err := func() (StartResult, error) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		t.Setenv("PATH", t.TempDir())
		if err := state.Mutate(func(st *state.State) error { st.Entries[Slug] = entry; return nil }); err != nil {
			t.Fatal(err)
		}
		return StartBackground(desired)
	}(); err != nil || result.Port != 18443 || !result.AlreadyRunning {
		t.Fatalf("running up attempted desired engine: %+v, %v", result, err)
	}
	entry.Proxy.Caddy.Identity++
	if running, _ := Running(st); running {
		t.Fatal("recycled/mismatched child advertised live")
	}
	if got := EffectiveSettings(desired, st); got.Proxy.Engine != config.NativeEngine {
		t.Fatal("dead child overrode next-start settings")
	}
}

func TestStopCaddyRefusesUnownedAdminAndProcess(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; w.WriteHeader(200) }))
	defer server.Close()
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	settings := caddySettings()
	child := state.CaddyRuntime{PID: os.Getpid(), Identity: identity + 1, AdminAddress: strings.TrimPrefix(server.URL, "http://")}
	entry := state.Entry{Slug: Slug, Port: settings.PublicPort(), Proxy: state.CaddyProxyRuntime(settings, child)}
	if err := state.Mutate(func(st *state.State) error { st.Entries[Slug] = entry; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := StopBackground(); err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Fatal("stop touched an admin endpoint without matching child identity")
	}
	if !state.ProcessMatches(os.Getpid(), identity) {
		t.Fatal("stop targeted a different process")
	}
}

func TestPrivateAdminSuppliesOriginAndBypassesHTTPProxy(t *testing.T) {
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "http://"+r.Host {
			http.Error(w, "origin required", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/load" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "wrong full JSON request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("accepted"))
	}))
	defer server.Close()
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	child := state.CaddyRuntime{PID: os.Getpid(), Identity: identity, AdminAddress: strings.TrimPrefix(server.URL, "http://")}
	data, err := caddyAdmin(context.Background(), child, http.MethodPost, "/load", []byte(`{"apps":{}}`))
	if err != nil || string(data) != "accepted" {
		t.Fatalf("private control request = %q, %v", data, err)
	}
}

func TestCaddyAcceptingRequiresBothPublicListeners(t *testing.T) {
	httpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = httpListener.Close() }()
	httpsListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	settings := caddySettings()
	settings.Hostnames.HTTPPort = httpListener.Addr().(*net.TCPAddr).Port
	settings.Hostnames.HTTPSPort = httpsListener.Addr().(*net.TCPAddr).Port
	if !Accepting(settings) {
		t.Fatal("both live listeners not accepting")
	}
	_ = httpsListener.Close()
	if Accepting(settings) {
		t.Fatal("HTTP-only listener advertised Caddy accepting")
	}
	reservation, err := reserveCaddyAdmin(settings, []config.Site{{Port: settings.Hostnames.HTTPPort}, {Port: settings.Hostnames.HTTPSPort}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reservation.Close() }()
	_, text, _ := net.SplitHostPort(reservation.Addr().String())
	port, _ := strconv.Atoi(text)
	if port < 1024 || port == settings.Hostnames.HTTPPort || port == settings.Hostnames.HTTPSPort {
		t.Fatalf("admin collided with public/backend inventory: %d", port)
	}
}

func TestOwnedCaddyCleanupHelper(t *testing.T) {
	if os.Getenv("SERVD_CADDY_CLEANUP_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

func TestFailedStartupNeverStopsUnprovenAdminService(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^TestOwnedCaddyCleanupHelper$")
	command.Env = append(os.Environ(), "SERVD_CADDY_CLEANUP_HELPER=1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	identity, err := state.ProcessIdentity(command.Process.Pid)
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		t.Fatal(err)
	}
	controller := &caddyController{
		command: command, done: make(chan struct{}),
		child: state.CaddyRuntime{PID: command.Process.Pid, Identity: identity, AdminAddress: strings.TrimPrefix(server.URL, "http://")},
	}
	go func() { controller.exitErr = command.Wait(); close(controller.done) }()
	controller.shutdown()
	if requests != 0 {
		t.Fatal("failed startup sent a control request to an unproven admin service")
	}
	if state.ProcessMatches(controller.child.PID, controller.child.Identity) {
		t.Fatal("failed startup left its owned child alive")
	}
}

func TestCaddyRejectedRegistryRetainsRoutesLandingAndPublishers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings := caddySettings()
	sites := []config.Site{{Slug: "demo", Port: 4001}}
	controller := &caddyController{
		launch:       caddyLaunch{Settings: settings},
		options:      CaddyConfigOptions{HTTPSPort: settings.Hostnames.HTTPSPort, AdminAddress: "127.0.0.1:19019", StorageRoot: t.TempDir()},
		appliedSites: sites,
		mdns:         &Server{settings: settings},
	}
	controller.reconcileMDNS(sites)
	previous, err := GenerateCaddyConfig(settings, sites, controller.options)
	if err != nil {
		t.Fatal(err)
	}
	controller.applied = previous
	if err := config.WriteAtomic(caddyPath("config.json"), previous); err != nil {
		t.Fatal(err)
	}
	// A desired hostname edit must not make this landing collision valid for
	// the running controller. No executable is provided: rejection is local.
	desired := config.DefaultSettings()
	desired.Hostnames.TLD = "next.test"
	if err := config.SaveSettings(desired); err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	output := log.Writer()
	log.SetOutput(&diagnostics)
	defer log.SetOutput(output)
	for _, candidate := range []string{"[[not valid", "[[site]]\nslug = 'servd'\nport = 4002\n"} {
		if err := config.WriteAtomic(config.RegistryPath(), []byte(candidate)); err != nil {
			t.Fatal(err)
		}
		controller.reloadRegistry(context.Background())
		if !bytes.Equal(controller.applied, previous) || !reflect.DeepEqual(controller.appliedSites, sites) {
			t.Fatal("rejected registry replaced last verified routes/landing")
		}
		persisted, err := os.ReadFile(caddyPath("config.json"))
		if err != nil || !bytes.Equal(persisted, previous) {
			t.Fatalf("rejected registry promoted persisted JSON: %v", err)
		}
		if !reflect.DeepEqual(controller.mdns.sites, []config.Site{sites[0], {Slug: "servd"}}) {
			t.Fatal("rejected registry changed publication ownership")
		}
		size := diagnostics.Len()
		controller.reloadRegistry(context.Background())
		if diagnostics.Len() != size {
			t.Fatal("unchanged rejection was logged repeatedly")
		}
	}
	if !strings.Contains(diagnostics.String(), "rejected") || !strings.Contains(diagnostics.String(), "landing page") || strings.Contains(diagnostics.String(), "update applied") {
		t.Fatalf("rejection diagnostics did not distinguish convergence: %s", diagnostics.String())
	}
	// Restoring the previous accepted inventory is a correction, not a need to
	// invoke Caddy or mutate its last-applied document.
	if err := (&config.Registry{Sites: sites}).Save(); err != nil {
		t.Fatal(err)
	}
	controller.reloadRegistry(context.Background())
	if !bytes.Equal(controller.applied, previous) {
		t.Fatal("correction to last-applied inventory disturbed its configuration")
	}
}

func TestCaddyPublisherOwnershipWithoutNativeServing(t *testing.T) {
	var binary string
	switch runtime.GOOS {
	case "darwin":
		binary = "dns-sd"
	case "linux":
		binary = "avahi-publish-address"
	default:
		t.Skip("mDNS publishing is unsupported on this platform")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, binary), []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings := caddySettings()
	settings.Hostnames.TLD = "declared.test"
	settings.Hostnames.EnableMDNS = true
	settings.Hostnames.LANIP = "192.0.2.10"
	settings.Hostnames.TLDsFallback = []string{"localhost", "fallback.test"}
	controller := &caddyController{launch: caddyLaunch{Settings: settings}, mdns: &Server{settings: settings}}
	controller.reconcileMDNS([]config.Site{{Slug: "demo", HostPrefix: "branch"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := controller.mdns.startMDNS(ctx); err != nil {
		t.Fatal(err)
	}
	defer controller.mdns.stopMDNS()
	publisher := controller.mdns.publisher
	if got := publisher.Published(); !reflect.DeepEqual(got, []string{"branch.demo.local", "servd.local"}) {
		t.Fatalf("Caddy primary/landing publication = %v", got)
	}
	controller.reconcileMDNS([]config.Site{{Slug: "renamed"}})
	if got := publisher.Published(); !reflect.DeepEqual(got, []string{"renamed.local", "servd.local"}) {
		t.Fatalf("accepted route publication = %v", got)
	}
	controller.mdns.replaceLANIP("192.0.2.11", "192.0.2.10")
	if got := publisher.Published(); !reflect.DeepEqual(got, []string{"renamed.local", "servd.local"}) {
		t.Fatalf("LAN-address change republished stale route set: %v", got)
	}
	controller.mdns.stopMDNS()
	if got := publisher.Published(); len(got) != 0 {
		t.Fatalf("controller shutdown left publishers: %v", got)
	}
}

func TestCaddyPublicListenerConflictReleasesProbes(t *testing.T) {
	for _, occupiedHTTPS := range []bool{false, true} {
		t.Run(fmt.Sprint("https=", occupiedHTTPS), func(t *testing.T) {
			occupied, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = occupied.Close() }()
			free, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := free.Addr().String()
			freePort := free.Addr().(*net.TCPAddr).Port
			if err := free.Close(); err != nil {
				t.Fatal(err)
			}
			settings := caddySettings()
			settings.Hostnames.HTTPPort = occupied.Addr().(*net.TCPAddr).Port
			settings.Hostnames.HTTPSPort = freePort
			if occupiedHTTPS {
				settings.Hostnames.HTTPPort, settings.Hostnames.HTTPSPort = settings.Hostnames.HTTPSPort, settings.Hostnames.HTTPPort
			}
			if err := checkCaddyPublicListeners(settings); err == nil {
				t.Fatal("occupied public listener accepted")
			}
			probe, err := net.Listen("tcp", address)
			if err != nil {
				t.Fatalf("failed preflight leaked another listener: %v", err)
			}
			if err := probe.Close(); err != nil {
				t.Fatal(err)
			}
			if err := occupied.Close(); err != nil {
				t.Fatal(err)
			}
			if err := checkCaddyPublicListeners(settings); err != nil {
				t.Fatalf("retry after releasing conflict: %v", err)
			}
		})
	}
}
