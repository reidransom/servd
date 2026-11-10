package proxy

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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
	defer httpListener.Close()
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
	defer reservation.Close()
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
