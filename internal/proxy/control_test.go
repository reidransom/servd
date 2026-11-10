package proxy

import (
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/state"
)

func TestStartWithPortPolicy(t *testing.T) {
	permissionDenied := &net.OpError{Err: os.ErrPermission}
	occupied := &net.OpError{Err: syscall.EADDRINUSE}
	canceled := errors.New("sudo authentication canceled")

	tests := []struct {
		name          string
		configPresent bool
		configured    int
		direct        map[int]error
		elevated      error
		wantPort      int
		wantElevate   bool
		wantFallback  bool
		wantErr       string
	}{
		{"first run binds 80 directly", false, 8080, map[int]error{}, nil, 80, false, false, ""},
		{"first run elevates 80", false, 8080, map[int]error{80: permissionDenied}, nil, 80, true, false, ""},
		{"first run falls back after canceled elevation", false, 8080, map[int]error{80: permissionDenied}, canceled, 8080, true, true, ""},
		{"first run falls back when 80 is occupied", false, 8080, map[int]error{80: occupied}, nil, 8080, false, true, ""},
		{"first run reports both failed ports", false, 8080, map[int]error{80: occupied, 8080: errors.New("fallback occupied")}, nil, 0, false, false, "80"},
		{"configured 80 does not fall back", true, 80, map[int]error{80: permissionDenied}, canceled, 0, true, false, "configured proxy port 80"},
		{"configured 8080 avoids elevation", true, 8080, map[int]error{}, nil, 8080, false, false, ""},
		{"configured high port conflict stays strict", true, 38080, map[int]error{38080: occupied}, nil, 0, false, false, "configured proxy port 38080"},
		{"configured high port permission does not elevate", true, 38080, map[int]error{38080: permissionDenied}, nil, 0, false, false, "configured proxy port 38080"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var elevationCalls int
			direct := func(port int) error { return tt.direct[port] }
			elevate := func(int) error {
				elevationCalls++
				return tt.elevated
			}
			var result StartResult
			var err error
			if tt.configPresent {
				result, err = startConfiguredPort(tt.configured, direct, elevate)
			} else {
				result, err = startFirstRunPort(direct, elevate)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want contains %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if result.Port != tt.wantPort || result.UsedFallback != tt.wantFallback {
				t.Fatalf("result = %+v, want port %d fallback %t", result, tt.wantPort, tt.wantFallback)
			}
			if got := elevationCalls > 0; got != tt.wantElevate {
				t.Fatalf("elevation called = %t, want %t", got, tt.wantElevate)
			}
		})
	}
}

func TestEffectiveSettingsUsesOnlyLiveNativeEndpoint(t *testing.T) {
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	launched := config.DefaultSettings()
	launched.Hostnames.HTTPPort = 48080
	launched.Hostnames.TLD = "example.test"
	launched.Hostnames.TLDsFallback = []string{"fallback.test"}
	launched.Hostnames.EnableMDNS = true
	launched.Hostnames.LANIP = "192.0.2.10"
	desired := config.DefaultSettings()
	desired.BindHost = "0.0.0.0"
	desired.Hostnames.HTTPPort = 49090
	desired.Hostnames.TLD = "desired.test"
	desired.Hostnames.TLDsFallback = []string{"next.test"}
	live := state.Entry{Slug: Slug, PID: os.Getpid(), Identity: identity, Port: 48080, Proxy: state.NativeProxyRuntime(launched)}
	legacy := live
	legacy.Proxy = nil
	dead := live
	dead.PID = 0
	recycled := live
	recycled.Identity++
	malformed := live
	malformed.Proxy = state.NativeProxyRuntime(launched)
	malformed.Proxy.Scheme = "https"
	for _, tt := range []struct {
		name         string
		entry        state.Entry
		wantURL      string
		wantFallback string
		running      bool
	}{
		{"snapshot", live, "http://auth.demo.local:48080/", "http://auth.demo.fallback.test:48080/", true},
		{"legacy", legacy, "http://auth.demo.desired.test:48080/", "http://auth.demo.next.test:48080/", true},
		{"dead", dead, "http://auth.demo.desired.test:49090/", "http://auth.demo.next.test:49090/", false},
		{"recycled PID", recycled, "http://auth.demo.desired.test:49090/", "http://auth.demo.next.test:49090/", false},
		{"malformed snapshot", malformed, "http://auth.demo.desired.test:49090/", "http://auth.demo.next.test:49090/", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := &state.State{Entries: map[string]state.Entry{Slug: tt.entry}}
			effective := EffectiveSettings(desired, st)
			site := config.Site{Slug: "demo", HostPrefix: "auth"}
			if got := effective.SiteURL(site); got != tt.wantURL {
				t.Fatalf("public URL = %q, want %q", got, tt.wantURL)
			}
			if got := effective.FallbackURLs(site); len(got) != 1 || got[0] != tt.wantFallback {
				t.Fatalf("fallbacks = %v, want %s", got, tt.wantFallback)
			}
			if running, _ := Running(st); running != tt.running {
				t.Fatalf("running = %t, want %t", running, tt.running)
			}
			if tt.name == "snapshot" && (effective.BindHost != launched.BindHost || effective.Hostnames.LANIP != launched.Hostnames.LANIP) {
				t.Fatalf("active bind/mDNS address changed: %+v", effective)
			}
			effective.Hostnames.TLDsFallback[0] = "mutated.test"
			if desired.FallbackURLs(site)[0] != "http://auth.demo.next.test:49090/" {
				t.Fatal("effective settings mutated desired routes")
			}
			if live.Proxy.TLDsFallback[0] != "fallback.test" {
				t.Fatal("effective settings mutated the runtime route snapshot")
			}
		})
	}
}

func TestNativeStartRejectsHTTPS(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings := config.DefaultSettings()
	settings.Hostnames.HTTPS = true
	if _, err := StartBackground(settings); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("native HTTPS start = %v, want unsupported HTTPS error", err)
	}
	if err := New(settings).ListenAndServe(); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("native HTTPS foreground = %v, want unsupported HTTPS error", err)
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := st.Get(Slug); exists {
		t.Fatal("failed HTTPS start left runtime state")
	}
}
