package state

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/reidransom/servd/internal/config"
)

func TestEntryAlive(t *testing.T) {
	pid := os.Getpid()
	identity, err := ProcessIdentity(pid)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		e    Entry
		want bool
	}{
		{"self with matching identity", Entry{PID: pid, Identity: identity}, true},
		{"self without recorded identity", Entry{PID: pid}, true},
		{"identity mismatch (recycled pid)", Entry{PID: pid, Identity: identity + 1}, false},
		{"zero pid", Entry{PID: 0}, false},
		{"negative pid", Entry{PID: -5}, false},
	}
	for _, c := range cases {
		if got := EntryAlive(c.e); got != c.want {
			t.Errorf("%s: EntryAlive = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestMutateConcurrent exercises the flock around state read-modify-write:
// without it, concurrent mutators drop each other's entries.
func TestMutateConcurrent(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	pid := os.Getpid()
	identity, err := ProcessIdentity(pid)
	if err != nil {
		t.Fatal(err)
	}

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slug := fmt.Sprintf("site-%d", i)
			err := Mutate(func(s *State) error {
				s.Entries[slug] = Entry{Slug: slug, PID: pid, Identity: identity, StartedAt: time.Now()}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()

	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Entries) != n {
		t.Fatalf("got %d entries, want %d (lost updates)", len(s.Entries), n)
	}
}

func TestLoadRetainsDeadEntries(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	pid := os.Getpid()
	identity, err := ProcessIdentity(pid)
	if err != nil {
		t.Fatal(err)
	}
	err = Mutate(func(s *State) error {
		s.Entries["alive"] = Entry{Slug: "alive", PID: pid, Identity: identity}
		s.Entries["dead"] = Entry{Slug: "dead", PID: 1<<30 - 7}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("alive"); !ok {
		t.Error("alive entry dropped")
	}
	if _, ok := s.Get("dead"); !ok {
		t.Error("dead runtime attempt was removed")
	}
}

func TestLoadLegacyEntryHasEmptyFailureFields(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(statePath()), 0o755); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"entries":{"legacy":{"slug":"legacy","pid":123,"pgid":123,"port":4001,"cmd":"serve","log":"/tmp/site.log","started_at":"2026-01-01T00:00:00Z"}}}`)
	if err := os.WriteFile(statePath(), data, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := s.Get("legacy")
	if !ok {
		t.Fatal("legacy entry was not loaded")
	}
	if entry.Failure != "" || !entry.FailedAt.IsZero() {
		t.Errorf("legacy failure fields = %q, %s; want empty", entry.Failure, entry.FailedAt)
	}
}

func TestDeleteRemovesFailedEntry(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := Mutate(func(s *State) error {
		s.Entries["failed"] = Entry{Slug: "failed", Failure: "shell start failed", FailedAt: time.Now()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := Delete("failed"); err != nil {
		t.Fatal(err)
	}
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("failed"); ok {
		t.Fatal("failed entry was not deleted")
	}
}

func TestNativeProxySnapshotPersistsWithoutMutatingLegacyEntries(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settings := config.DefaultSettings()
	settings.Hostnames.HTTPPort = 48080
	settings.Hostnames.TLDsFallback = []string{"fallback.test"}
	snapshot := NativeProxyRuntime(settings)
	if err := Mutate(func(st *State) error {
		st.Entries["__proxy"] = Entry{Slug: "__proxy", PID: 123, Identity: 456, Port: 48080, Proxy: snapshot}
		st.Entries["app"] = Entry{Slug: "app", PID: 789, Port: 4001}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	settings.Hostnames.TLDsFallback[0] = "next.test"
	st, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := st.Get("__proxy")
	if !ok || entry.Proxy == nil || entry.PID != 123 || entry.Identity != 456 {
		t.Fatalf("proxy runtime identity was not retained: %+v", entry)
	}
	effective := entry.Proxy.Apply(config.DefaultSettings())
	if got := effective.FallbackURLs(config.Site{Slug: "demo"}); len(got) != 1 || got[0] != "http://demo.fallback.test:48080/" {
		t.Fatalf("persisted launched routes = %v", got)
	}
	if app, _ := st.Get("app"); app.Proxy != nil || app.PID != 789 || app.Port != 4001 {
		t.Fatalf("app record changed while adding proxy metadata: %+v", app)
	}
}

func TestLoadRejectsMalformedProxySnapshot(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*ProxyRuntime)
	}{
		{"empty engine", func(p *ProxyRuntime) { p.Engine = "" }},
		{"unknown engine", func(p *ProxyRuntime) { p.Engine = "other" }},
		{"unsupported Caddy engine", func(p *ProxyRuntime) { p.Engine = "caddy" }},
		{"HTTPS native", func(p *ProxyRuntime) { p.Scheme = "https" }},
		{"wrong primary port", func(p *ProxyRuntime) { p.HTTPPort++ }},
		{"invalid port", func(p *ProxyRuntime) { p.HTTPPort = 0 }},
		{"native HTTPS listener", func(p *ProxyRuntime) { p.HTTPSPort = 443 }},
		{"native child", func(p *ProxyRuntime) { p.Caddy = &CaddyRuntime{PID: 123} }},
		{"invalid hostname", func(p *ProxyRuntime) { p.TLD = "" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			snapshot := NativeProxyRuntime(config.DefaultSettings())
			tt.change(snapshot)
			if err := Mutate(func(st *State) error {
				st.Entries["__proxy"] = Entry{Slug: "__proxy", Port: 8080, Proxy: snapshot}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(); err == nil {
				t.Fatal("malformed populated snapshot was interpreted as native HTTP")
			}
		})
	}
}

func TestLoadLegacyProxyHasNoSnapshot(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := Mutate(func(st *State) error {
		st.Entries["__proxy"] = Entry{Slug: "__proxy", PID: 123, PGID: 123, Port: 8080}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := st.Get("__proxy")
	if !ok || entry.Proxy != nil || entry.PID != 123 || entry.PGID != 123 || entry.Port != 8080 {
		t.Fatalf("legacy runtime was migrated or discarded: %+v", entry)
	}
}
