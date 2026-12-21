package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/proxy"
	"github.com/reidransom/servd/internal/state"
)

func commandOutput(args ...string) ([]byte, error) {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var out bytes.Buffer
	cmd.SetOut(&out)
	err := cmd.Execute()
	return out.Bytes(), err
}

// Check the raw object before decoding fields. A plain Unmarshal accepts duplicate keys.
func singleObject(t *testing.T, data []byte) map[string]any {
	t.Helper()
	if !json.Valid(data) || data[0] != '{' {
		t.Fatalf("expected exactly one JSON object, got %q", data)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	_, _ = dec.Token()
	got := make(map[string]any)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		key := token.(string)
		if _, exists := got[key]; exists {
			t.Fatalf("duplicate key %q in %s", key, data)
		}
		var value any
		if err := dec.Decode(&value); err != nil {
			t.Fatal(err)
		}
		got[key] = value
	}
	return got
}

func singleOutput(t *testing.T, args ...string) map[string]any {
	t.Helper()
	data, err := commandOutput(append(args, "--json", "--single")...)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return singleObject(t, data)
}

func TestSingleUnregistered(t *testing.T) {
	for _, filename := range []string{"project.toml", ".servd.toml"} {
		t.Run(filename, func(t *testing.T) {
			dir := upProject(t, filename)
			t.Chdir(dir)
			got := singleOutput(t, "status")
			if len(got) != 3 || got["path"] != dir || got["running"] != false || got["status"] != "unregistered" {
				t.Fatalf("unexpected unregistered status: %v", got)
			}
			if data, err := commandOutput("up", "--json", "--single"); err == nil || !strings.Contains(err.Error(), "--ensure") || len(data) != 0 {
				t.Fatalf("up without --ensure = %s, %v", data, err)
			}
		})
	}
}

func TestSingleConcurrentPreviews(t *testing.T) {
	dirs := upProjects(t, "project.toml", ".servd.toml")
	for _, dir := range dirs {
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(dir), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		if got := singleOutput(t, "status"); got["running"] != false || got["status"] != "unregistered" || got["path"] != dir {
			t.Fatalf("before starting %s: %v", dir, got)
		}
	}

	// Pass both paths explicitly so concurrent commands never change cwd.
	var starts sync.WaitGroup
	outputs := make([][]byte, len(dirs))
	for i, dir := range dirs {
		starts.Go(func() {
			data, err := commandOutput("up", "--ensure", "--wait", "--timeout=5s", "--json", "--single", dir)
			if err != nil {
				t.Errorf("starting %s: %v", dir, err)
			}
			outputs[i] = data
		})
	}
	starts.Wait()

	a, b := singleObject(t, outputs[0]), singleObject(t, outputs[1])
	if a["port"] == b["port"] {
		t.Fatalf("both previews use port %v", a["port"])
	}
	client := &http.Client{Timeout: 5 * time.Second}
	check := func(dir string, up map[string]any) {
		t.Helper()
		url := fmt.Sprintf("http://127.0.0.1:%v/", up["port"])
		for _, got := range []map[string]any{up, singleOutput(t, "status", dir)} {
			if got["running"] != true || got["status"] != "running" || got["path"] != dir ||
				got["port"] != up["port"] || got["url"] != url || got["direct_url"] != url {
				t.Fatalf("expected %s running at %s, got %v", dir, url, got)
			}
		}
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || string(body) != dir {
			t.Fatalf("GET %s = %d %q, %v, want 200 %q", url, resp.StatusCode, body, err, dir)
		}
	}
	check(dirs[0], a)
	check(dirs[1], b)

	if _, err := commandOutput("down", dirs[1]); err != nil {
		t.Fatal(err)
	}
	if got := singleOutput(t, "status", dirs[1]); got["running"] != false || got["status"] != "stopped" || got["url"] != nil {
		t.Fatalf("after stopping %s: %v", dirs[1], got)
	}
	check(dirs[0], a)
}

func TestSingleRunningURLs(t *testing.T) {
	dir := upProject(t, "project.toml")
	t.Chdir(dir)
	up := singleOutput(t, "up", "--ensure", "--wait", "--timeout=5s")
	site, pid := runningUpSite(t, dir)
	direct := fmt.Sprintf("http://127.0.0.1:%d/", site.Port)
	primary := "http://" + site.Slug + ".localhost/"
	check := func(got map[string]any, url string) {
		t.Helper()
		if got["status"] != "running" || got["running"] != true || got["url"] != url ||
			got["direct_url"] != direct || got["proxy_url"] != primary || got["port"] != float64(site.Port) ||
			got["pid"] != float64(pid) || got["slug"] != site.Slug || got["path"] != dir {
			t.Fatalf("expected running site at %s, got %v", url, got)
		}
	}
	check(up, direct)
	check(singleOutput(t, "status"), direct)

	// A next-start port change must not redirect live preview URLs.
	if err := config.MutateRegistry(func(reg *config.Registry) error {
		reg.Find(site.Slug).Port = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(singleOutput(t, "status", dir), direct)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	port := listener.Addr().(*net.TCPAddr).Port
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Mutate(func(st *state.State) error {
		st.Entries[proxy.Slug] = state.Entry{Slug: proxy.Slug, PID: os.Getpid(), Identity: identity, Port: port}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	primary = fmt.Sprintf("http://%s.localhost:%d/", site.Slug, port)
	check(singleOutput(t, "up", site.Slug), primary)
	check(singleOutput(t, "status"), primary)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	check(singleOutput(t, "status"), direct)
}

func TestSingleInactiveStatus(t *testing.T) {
	isolateUp(t)
	reg := &config.Registry{Sites: []config.Site{
		{Slug: "stopped", Path: t.TempDir(), Port: 4001, Cmd: "serve"},
		{Slug: "starting", Path: t.TempDir(), Port: 1, Cmd: "serve"},
		{Slug: "invalid", Path: t.TempDir(), Port: 4003},
	}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	identity, err := state.ProcessIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Mutate(func(st *state.State) error {
		st.Entries["starting"] = state.Entry{Slug: "starting", PID: os.Getpid(), Identity: identity, Port: 1, StartedAt: time.Now()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for slug, want := range map[string]string{"stopped": "stopped", "starting": "starting", "invalid": "error"} {
		got := singleOutput(t, "status", slug)
		if _, hasURL := got["url"]; hasURL || got["running"] != false || got["status"] != want || got["slug"] != slug {
			t.Fatalf("status %s = %v", slug, got)
		}
		if want == "error" && !strings.Contains(fmt.Sprint(got["error"]), "no command configured") {
			t.Fatalf("missing error reason: %v", got)
		}
	}
}

func TestSingleUpFailure(t *testing.T) {
	isolateUp(t)
	dir := t.TempDir()
	t.Chdir(dir)
	for _, project := range []string{"[servd", "[servd]\ncmd = ''", "[servd]\ncmd = 'exit 7'"} {
		if err := os.WriteFile("project.toml", []byte(project), 0o644); err != nil {
			t.Fatal(err)
		}
		data, err := commandOutput("up", "--ensure", "--json", "--single")
		if err == nil {
			t.Fatalf("up with project %q succeeded", project)
		}
		got := singleObject(t, data)
		if _, hasURL := got["url"]; hasURL || got["path"] != dir || got["status"] != "error" || got["running"] != false || got["error"] != err.Error() {
			t.Fatalf("failed up = %v, %v", got, err)
		}
	}
}

func TestSingleRejectsInvalidRequests(t *testing.T) {
	isolateUp(t)
	t.Chdir(t.TempDir())
	for _, command := range []string{"up", "status"} {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{nil, "requires --json"},
			{[]string{"--json", "--all"}, "--all"},
			{[]string{"--json", "first", "second"}, ""},
			{[]string{"--json"}, "target or a configured directory"},
			{[]string{"--json", "missing"}, "unknown site"},
		} {
			args := append([]string{command, "--single"}, tc.args...)
			if data, err := commandOutput(args...); err == nil || !strings.Contains(err.Error(), tc.want) || len(data) != 0 {
				t.Errorf("%v = %s, %v, want no output and error containing %q", args, data, err, tc.want)
			}
		}
	}
}

func TestJSONWithoutSingleKeepsAggregateShapes(t *testing.T) {
	dir := upProject(t, "project.toml")
	t.Chdir(dir)
	data, err := commandOutput("up", "--ensure", "--wait", "--timeout=5s", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var up []map[string]any
	if err := json.Unmarshal(data, &up); err != nil || len(up) != 1 {
		t.Fatalf("up = %s, %v", data, err)
	}
	data, err = commandOutput("status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		Proxy map[string]any   `json:"proxy"`
		Sites []map[string]any `json:"sites"`
	}
	if err := json.Unmarshal(data, &status); err != nil || len(status.Sites) != 1 || status.Proxy["running"] != false {
		t.Fatalf("status = %s, %v", data, err)
	}
	for _, site := range []map[string]any{up[0], status.Sites[0]} {
		if site["url"] != fmt.Sprintf("http://%s.localhost/", site["slug"]) || site["running"] != nil || site["proxy_url"] != nil {
			t.Fatalf("changed aggregate site: %v", site)
		}
	}
}
