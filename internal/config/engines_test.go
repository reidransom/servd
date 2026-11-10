package config

import (
	"reflect"
	"testing"
)

func TestEngineSettingsDefaultsAndPersistence(t *testing.T) {
	for _, tc := range []struct {
		name, content, engine string
		https                 bool
		httpPort, httpsPort   int
	}{
		{"legacy native", "", NativeEngine, false, 8080, 443},
		{"explicit native", "[proxy]\nengine = \"native\"\n", NativeEngine, false, 8080, 443},
		{"caddy defaults", "[proxy]\nengine = \"caddy\"\n", CaddyEngine, true, 80, 443},
		{"explicit caddy", "[proxy]\nengine = \"caddy\"\n[hostnames]\nhttps = true\nhttp_port = 18080\nhttps_port = 18443\n", CaddyEngine, true, 18080, 18443},
		{"caddy legacy port", "proxy_port = 18081\n[proxy]\nengine = \"caddy\"\n", CaddyEngine, true, 18081, 443},
		{"new port wins", "proxy_port = 18081\n[proxy]\nengine = \"caddy\"\n[hostnames]\nhttp_port = 18082\n", CaddyEngine, true, 18082, 443},
		{"unused native HTTPS equals HTTP", "[hostnames]\nhttp_port = 443\nhttps_port = 443\n", NativeEngine, false, 443, 443},
		{"lower boundaries", "[proxy]\nengine = \"caddy\"\n[hostnames]\nhttp_port = 1\nhttps_port = 2\n", CaddyEngine, true, 1, 2},
		{"upper boundary", "[proxy]\nengine = \"caddy\"\n[hostnames]\nhttp_port = 65534\nhttps_port = 65535\n", CaddyEngine, true, 65534, 65535},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeConfig(t, tc.content)
			settings, err := LoadSettings()
			if err != nil {
				t.Fatal(err)
			}
			if settings.Proxy.Engine != tc.engine || settings.Hostnames.HTTPS != tc.https || settings.Hostnames.HTTPPort != tc.httpPort || settings.Hostnames.HTTPSPort != tc.httpsPort {
				t.Fatalf("engine defaults/overrides = %+v", settings)
			}
			if err := SaveSettings(settings); err != nil {
				t.Fatal(err)
			}
			reloaded, err := LoadSettings()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(settings, reloaded) {
				t.Fatalf("normalized engine settings changed on save: %+v -> %+v", settings, reloaded)
			}
		})
	}
}

func TestEngineSettingsRejectContradictions(t *testing.T) {
	for _, content := range []string{
		"[proxy]\nengine = \"\"\n", "[proxy]\nengine = \"other\"\n",
		"[proxy]\nengine = \"native\"\n[hostnames]\nhttps = true\n",
		"[proxy]\nengine = \"caddy\"\n[hostnames]\nhttps = false\n",
		"[proxy]\nengine = \"caddy\"\n[hostnames]\nhttp_port = 443\n",
		"[hostnames]\nhttps_port = 0\n", "[hostnames]\nhttps_port = 65536\n", "[hostnames]\nhttp_port = 0\n",
	} {
		t.Run(content, func(t *testing.T) {
			writeConfig(t, content)
			if _, err := LoadSettings(); err == nil {
				t.Fatal("invalid engine/listener combination accepted")
			}
		})
	}
}

func TestPublicURLsUseEngineServingEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, engine, base  string
		httpPort, httpsPort int
	}{
		{"native standard", NativeEngine, "http://", 80, 443},
		{"native custom", NativeEngine, "http://", 18080, 443},
		{"caddy standard", CaddyEngine, "https://", 18080, 443},
		{"caddy custom", CaddyEngine, "https://", 18080, 18443},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := DefaultSettings()
			s.Proxy.Engine = tc.engine
			s.Hostnames.HTTPS = tc.engine == CaddyEngine
			s.Hostnames.HTTPPort, s.Hostnames.HTTPSPort = tc.httpPort, tc.httpsPort
			s.Hostnames.EnableMDNS = true
			s.Hostnames.TLDsFallback = []string{"local", "localhost", "example.test", "localhost"}
			suffix := "/"
			if tc.name == "native custom" {
				suffix = ":18080/"
			} else if tc.name == "caddy custom" {
				suffix = ":18443/"
			}
			site := Site{Slug: "app", HostPrefix: "auth", Port: 4001}
			if got, want := s.SiteURL(site), tc.base+"auth.app.local"+suffix; got != want {
				t.Fatalf("site URL = %q, want %q", got, want)
			}
			if got, want := s.LandingURL(), tc.base+"servd.local"+suffix; got != want {
				t.Fatalf("landing URL = %q, want %q", got, want)
			}
			if got, want := s.PrimaryURLPattern(), tc.base+"<slug>.local"+suffix; got != want {
				t.Fatalf("primary pattern = %q, want %q", got, want)
			}
			if got, want := s.FallbackURLs(site), []string{tc.base + "auth.app.localhost" + suffix, tc.base + "auth.app.example.test" + suffix}; !reflect.DeepEqual(got, want) {
				t.Fatalf("fallback URLs = %v, want %v", got, want)
			}
			if got, want := s.FallbackURLPatterns(), []string{tc.base + "<slug>.localhost" + suffix, tc.base + "<slug>.example.test" + suffix}; !reflect.DeepEqual(got, want) {
				t.Fatalf("fallback patterns = %v, want %v", got, want)
			}
		})
	}
}
