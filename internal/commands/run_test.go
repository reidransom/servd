package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/launcher"
	"github.com/reidransom/servd/internal/netcheck"
	"github.com/reidransom/servd/internal/state"
	"github.com/reidransom/servd/internal/supervisor"
)

func isolateUp(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
}

// Run the built-in static server in a supervised copy of the test binary.
func TestUpStaticServer(t *testing.T) {
	if os.Getenv("SERVD_TEST_UP_STATIC") != "1" {
		return
	}
	cmd := newRootCmd()
	cmd.SetArgs([]string{"static"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

func upProject(t *testing.T, filename string) string {
	t.Helper()
	return upProjects(t, filename)[0]
}

func upProjects(t *testing.T, filenames ...string) []string {
	t.Helper()
	isolateUp(t)
	t.Setenv("SERVD_TEST_UP_STATIC", "1")
	command := launcher.ShellJoin([]string{os.Args[0], "-test.run=^TestUpStaticServer$"})
	dirs := make([]string, len(filenames))
	for i, filename := range filenames {
		dirs[i] = t.TempDir()
		content := fmt.Sprintf("cmd = %q\n", command)
		if filename == "project.toml" {
			content = "[servd]\n" + content
		}
		if err := os.WriteFile(filepath.Join(dirs[i], filename), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		reg, err := config.LoadRegistry()
		if err != nil {
			t.Error(err)
			return
		}
		for _, site := range reg.Sites {
			if err := supervisor.Stop(site.Slug); err != nil {
				t.Error(err)
			}
		}
	})
	return dirs
}

func runningUpSite(t *testing.T, dir string) (config.Site, int) {
	t.Helper()
	reg, err := config.LoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.Sites) != 1 || reg.Sites[0].Path != dir {
		t.Fatalf("registry = %+v, want one site at %s", reg.Sites, dir)
	}
	site := reg.Sites[0]
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := st.Get(site.Slug)
	if !ok || !state.EntryAlive(entry) || entry.Port != site.Port || !netcheck.PortAccepting("127.0.0.1", site.Port) {
		t.Fatalf("site %+v does not match a running server: %+v", site, entry)
	}
	return site, entry.PID
}

func TestUpEnsureRegistersAndReuses(t *testing.T) {
	for _, filename := range []string{"project.toml", ".servd.toml"} {
		t.Run(filename, func(t *testing.T) {
			dir := upProject(t, filename)
			t.Chdir(dir)
			up := func() (config.Site, int) {
				t.Helper()
				cmd := newRootCmd()
				cmd.SetArgs([]string{"up", "--ensure", "--wait", "--timeout=5s"})
				if err := cmd.Execute(); err != nil {
					t.Fatal(err)
				}
				return runningUpSite(t, dir)
			}
			site, pid := up()
			if again, nextPID := up(); again != site || nextPID != pid {
				t.Fatalf("second up changed %+v pid %d to %+v pid %d", site, pid, again, nextPID)
			}
		})
	}
}

func TestUpEnsureConcurrentDirectoryStarts(t *testing.T) {
	dir := upProject(t, "project.toml")
	t.Chdir(filepath.Dir(dir))
	results := make(chan error, 2)
	for range 2 {
		cmd := newRootCmd()
		cmd.SetArgs([]string{"up", "--ensure", "--wait", "--timeout=5s", filepath.Base(dir)})
		go func() { results <- cmd.Execute() }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	site, _ := runningUpSite(t, dir)
	log, err := os.ReadFile(supervisor.LogPath(site.Slug))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(log), "=== servd starting") != 1 {
		t.Fatalf("expected a single server start, got log %s", log)
	}
}

func TestEnsureSiteReusesExistingRegistrationWithoutSaving(t *testing.T) {
	isolateUp(t)
	dir := t.TempDir()
	t.Chdir(dir)
	site := config.Site{Slug: "custom", Path: dir, Port: 4567, Cmd: "echo custom"}
	reg := &config.Registry{Sites: []config.Site{site}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.ConfigDir(), "sites.toml")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	settings := config.DefaultSettings()
	if _, err := ensureSite(reg, settings, nil); err == nil || !strings.Contains(err.Error(), "[servd]") {
		t.Fatalf("implicit cwd without project configuration: %v", err)
	}
	if got, err := ensureSite(reg, settings, []string{"."}); err != nil || got != site {
		t.Fatalf("explicit path = %+v, %v, want %+v", got, err, site)
	}
	// Simulate loading the registry just before another process added the site.
	if err := os.WriteFile(".servd.toml", []byte("cmd = 'serve'"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := ensureSite(&config.Registry{}, settings, nil); err != nil || got != site {
		t.Fatalf("stale registry = %+v, %v, want %+v", got, err, site)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("existing registry was replaced: %v", err)
	}
}

func TestUpEnsureRejectsInvalidRequests(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		project string
		want    string
	}{
		{name: "all", args: []string{"--all"}, want: "--all"},
		{name: "multiple", args: []string{"a", "b"}, want: "at most one directory"},
		{name: "missing config", want: ".servd.toml"},
		{name: "unrelated table", project: "[cdnware]\ncmd = 'other'", want: "[servd]"},
		{name: "invalid command", project: "[servd]\ncmd = ''", want: "blank cmd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateUp(t)
			t.Chdir(t.TempDir())
			if tc.project != "" {
				if err := os.WriteFile("project.toml", []byte(tc.project), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := newRootCmd()
			cmd.SetArgs(append([]string{"up", "--ensure"}, tc.args...))
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("up --ensure %v error = %v, want %q", tc.args, err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(config.ConfigDir(), "sites.toml")); !os.IsNotExist(err) {
				t.Fatalf("expected no registry on disk, stat error = %v", err)
			}
		})
	}
}
