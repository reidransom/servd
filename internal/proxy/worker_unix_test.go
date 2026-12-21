//go:build !windows

package proxy

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/state"
)

// The test executable also runs the real inherited-listener worker, allowing
// StartBackground and StopBackground to execute in the same persistent parent.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__proxy-worker" {
		if len(os.Args) != 4 || os.Args[2] != "--settings" {
			fmt.Fprintln(os.Stderr, "missing immutable worker settings")
			os.Exit(1)
		}
		settings, err := DecodeWorkerSettings(os.Args[3])
		if err == nil {
			err = RunInheritedWorker(settings, os.NewFile(3, "listener"), os.NewFile(4, "ready"))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestBackgroundProxyStopsWhileParentRemainsAlive(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	settings := config.DefaultSettings()
	settings.Hostnames.HTTPPort = listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	if err := config.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if _, err := StartBackground(settings); err != nil {
		t.Fatal(err)
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := st.Get(Slug)
	if !ok {
		t.Fatal("started proxy has no runtime entry")
	}
	t.Cleanup(func() {
		// Reap the child even when the regression leaves it a zombie.
		process, err := os.FindProcess(entry.PID)
		if err == nil {
			defer func() { _ = process.Release() }()
		}
		if err == nil && state.EntryAlive(entry) {
			_ = process.Kill()
			_, _ = process.Wait()
		}
	})
	if err := StopBackground(); err != nil {
		t.Fatal(err)
	}
	st, err = state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := st.Get(Slug); exists || state.EntryAlive(entry) {
		t.Fatal("stopped proxy still has live process or runtime state")
	}
}

func TestNativeWorkerRetainsLaunchSettingsAndBackendOnStop(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // Native launch must not resolve Caddy or any helper.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "backend %s %s %s", r.Host, r.Header.Get("X-Forwarded-Host"), r.Header.Get("X-Forwarded-Proto"))
	}))
	defer backend.Close()
	_, backendPort, err := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(backendPort)
	if err != nil {
		t.Fatal(err)
	}
	reg := &config.Registry{Sites: []config.Site{{Slug: "demo", Port: port}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	launched := config.DefaultSettings()
	launched.Hostnames.HTTPPort = reservation.Addr().(*net.TCPAddr).Port
	launched.Hostnames.TLDsFallback = []string{"fallback.test"}
	_ = reservation.Close()
	// The worker must receive the invoking process's snapshot, not re-read
	// even a config that changes before it has executed.
	desired := launched
	desired.Hostnames.TLD = "next.test"
	desired.Hostnames.HTTPPort = port
	if err := config.SaveSettings(desired); err != nil {
		t.Fatal(err)
	}
	if _, err := StartBackground(launched); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = StopBackground() })
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := st.Get(Slug)
	if !ok || entry.Proxy == nil {
		t.Fatal("native launch did not record its runtime snapshot")
	}
	if got := entry.Proxy.Engine; got != state.NativeEngine {
		t.Fatalf("active engine = %q", got)
	}
	effective := EffectiveSettings(desired, st)
	wantURL := fmt.Sprintf("http://demo.localhost:%d/", launched.Hostnames.HTTPPort)
	if got := effective.SiteURL(reg.Sites[0]); got != wantURL {
		t.Fatalf("active URL = %q, want %q", got, wantURL)
	}
	checkRequest := func(host string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			request, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", entry.Port), nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Host = host
			request.Header.Set("X-Forwarded-Proto", "https")
			response, err := (&http.Client{Timeout: time.Second}).Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("backend 127.0.0.1:%d %s http", port, host)
			if string(body) == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("route %s = %q, want %q", host, body, want)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	checkRequest("demo.localhost")
	checkRequest("demo.fallback.test")
	// Caller mutations must not change either the persisted route snapshot
	// or the launched worker's next registry reload.
	launched.Hostnames.TLDsFallback[0] = "mutated.test"
	reg.Sites = append(reg.Sites, config.Site{Slug: "added", Port: port})
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	checkRequest("added.localhost")
	checkRequest("added.fallback.test")
	if result, err := StartBackground(desired); err != nil || result.Port != entry.Port {
		t.Fatalf("idempotent start changed active endpoint: %+v, %v", result, err)
	}
	if err := StopBackground(); err != nil {
		t.Fatal(err)
	}
	st, err = state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := st.Get(Slug); exists || state.EntryAlive(entry) {
		t.Fatal("native stop left a runtime entry or live worker")
	}
	response, err := http.Get(backend.URL)
	if err != nil {
		t.Fatalf("proxy stop stopped backend: %v", err)
	}
	_ = response.Body.Close()
}

func TestStopRejectsRecycledProxyPID(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Mutate(func(st *state.State) error {
		st.Entries[Slug] = state.Entry{Slug: Slug, PID: os.Getpid(), Identity: identity + 1, Port: 8080}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := StopBackground(); err != nil {
		t.Fatal(err)
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := st.Get(Slug); exists {
		t.Fatal("stale identity entry was not cleared")
	}
}
