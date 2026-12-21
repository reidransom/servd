// Command verify-caddy exercises built servd against a separately installed real
// Caddy. It is deliberately not a Go test: ordinary tests require no Caddy.
package main

import (
	"bufio"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/state"
	"github.com/reidransom/servd/internal/supervisor"
)

type observation struct {
	Marker        string
	Host          string
	ForwardedHost string
	Proto         string
	ForwardedFor  string
	PID           int
}

type siteStatus struct {
	Slug         string   `json:"slug"`
	URL          string   `json:"url"`
	DirectURL    string   `json:"direct_url"`
	FallbackURLs []string `json:"fallback_urls"`
	Port         int      `json:"port"`
	PID          int      `json:"pid"`
	Status       string   `json:"status"`
}

type status struct {
	Proxy struct {
		Engine           string   `json:"engine"`
		Scheme           string   `json:"scheme"`
		Port             int      `json:"port"`
		HTTPPort         int      `json:"http_port"`
		HTTPSPort        int      `json:"https_port"`
		LandingURL       string   `json:"landing_url"`
		PrimaryPattern   string   `json:"primary_url_pattern"`
		FallbackPatterns []string `json:"fallback_url_patterns"`
		Running          bool     `json:"running"`
		Accepting        bool     `json:"accepting"`
		PID              int      `json:"pid"`
	} `json:"proxy"`
	Sites []siteStatus `json:"sites"`
}

type foreground struct {
	command *exec.Cmd
	done    chan error
}
type verifier struct {
	root, binary, self, caddy, bin string
	settings                       config.Settings
	ports                          []int
	foregrounds                    []*foreground
	closers                        []io.Closer
	owned                          []state.Entry
	roots                          *x509.CertPool
	isolated                       bool
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--backend" {
		backend()
		return
	}
	var caddy string
	flag.StringVar(&caddy, "caddy", "caddy", "Real Caddy executable (looked up on PATH if omitted)")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "verify-caddy: unexpected arguments")
		os.Exit(1)
	}
	if err := run(caddy); err != nil {
		fmt.Fprintln(os.Stderr, "verify-caddy:", err)
		os.Exit(1)
	}
}

func run(caddy string) (result error) {
	// Resolve the prerequisite before building, creating state, or reporting PASS.
	resolved, err := exec.LookPath(caddy)
	if err != nil {
		return fmt.Errorf("real Caddy prerequisite unavailable: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return errors.New("this local runner needs a POSIX shell/opener capture; Windows product cross-build is separate, not runtime proof")
	}
	v := &verifier{caddy: resolved}
	defer func() {
		if failure := recover(); failure != nil {
			result = fmt.Errorf("%v", failure)
		}
		if result != nil && v.root != "" {
			data, _ := os.ReadFile(filepath.Join(v.root, "state", "servd", "logs", "__proxy.log"))
			if len(data) > 6000 {
				data = data[len(data)-6000:]
			}
			fmt.Fprintf(os.Stderr, "proxy diagnostics:\n%s\n", data)
		}
		if err := v.cleanup(); err != nil {
			result = errors.Join(result, err)
		}
		if result == nil {
			fmt.Println("PASS cleanup: owned processes/listeners and temporary HOME/XDG/config/CA removed")
			fmt.Println("PASS all 11 dual-engine criteria (CLI/network); actual PTY and platform checks are separate")
		}
	}()
	version, err := exec.Command(resolved, "version").CombinedOutput()
	check(err, "real Caddy version: %s", version)
	fmt.Printf("Caddy: %s (%s)\n", resolved, strings.TrimSpace(string(version)))
	v.root, err = os.MkdirTemp("", "servd-verify-caddy-")
	check(err, "temporary root")
	v.binary = filepath.Join(v.root, "bin", "servd")
	v.bin = filepath.Dir(v.binary)
	check(os.MkdirAll(v.bin, 0700), "binary directory")
	build := exec.Command("go", "build", "-o", v.binary, "./cmd/servd")
	output, err := build.CombinedOutput()
	check(err, "build real servd (run from repository root): %s", output)
	v.self, err = os.Executable()
	check(err, "runner executable")
	for key, value := range map[string]string{"HOME": filepath.Join(v.root, "home"), "XDG_CONFIG_HOME": filepath.Join(v.root, "config"), "XDG_STATE_HOME": filepath.Join(v.root, "state"), "XDG_DATA_HOME": filepath.Join(v.root, "data"), "XDG_CACHE_HOME": filepath.Join(v.root, "cache")} {
		check(os.MkdirAll(value, 0700), "isolated directory")
		check(os.Setenv(key, value), "isolated environment")
	}
	check(os.Symlink("/bin/sh", filepath.Join(v.bin, "sh")), "fixture shell")
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	check(os.WriteFile(filepath.Join(v.bin, opener), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" > \"$HOME/opened-url\"\n"), 0700), "captured opener")
	check(os.Setenv("PATH", v.bin), "controlled PATH")
	v.isolated = true
	v.settings = config.DefaultSettings()
	v.settings.Hostnames.HTTPPort = v.port()
	v.settings.Hostnames.HTTPSPort = v.port()
	v.settings.PortRangeStart = v.port()
	v.settings.Hostnames.TLDsFallback = []string{"dev.example.invalid", "127.0.0.1.nip.io", "localhost", "dev.example.invalid"}
	v.save()
	demo := v.add("demo", "", false)
	work := v.add("work", "auth", true)
	started := v.command("up", "--all", "--wait", "--timeout", "10s")
	ensure(strings.Contains(started, v.settings.SiteURL(demo)) && strings.Contains(started, v.settings.SiteURL(work)), "start output omitted public URLs: %s", started)
	demoPID := v.site("demo").PID
	workPID := v.site("work").PID
	ensure(demoPID > 0 && workPID > 0, "managed backend PIDs missing")
	v.command("proxy", "up")
	v.remember()
	for _, site := range []config.Site{demo, work} {
		names, err := v.settings.RouteHostnames(site)
		check(err, "native names")
		for _, name := range names {
			v.observed(name, name, false, site, false)
		}
	}
	v.observed("DEMO.LOCALHOST", "DEMO.LOCALHOST", false, demo, false)
	v.observed("demo.localhost.", "demo.localhost.", false, demo, false)
	_, body, _ := v.request("servd.localhost", "servd.localhost", false, "/")
	ensure(strings.Contains(body, "demo.localhost"), "native landing missing app")
	v.urls(demo, false)
	// Explicit native listener is strict, not an automatic alternate port.
	before := v.current().Proxy.PID
	v.command("proxy", "up")
	ensure(v.current().Proxy.PID == before, "idempotent native up changed controller")
	v.stop()
	occupied := v.listen()
	v.settings.Hostnames.HTTPPort = occupied.Addr().(*net.TCPAddr).Port
	v.save()
	v.failure("proxy", "up")
	v.stopped()
	check(occupied.Close(), "native conflict release")
	v.settings.Hostnames.HTTPPort = v.port()
	v.save()
	// Invalid native TLS is rejected by the actual CLI config loader.
	data, err := os.ReadFile(filepath.Join(config.ConfigDir(), "config.toml"))
	check(err, "read native config")
	invalid := strings.Replace(string(data), "https = false", "https = true", 1)
	ensure(invalid != string(data), "native HTTPS fixture missing field")
	check(config.WriteAtomic(filepath.Join(config.ConfigDir(), "config.toml"), []byte(invalid)), "invalid native TLS")
	v.failure("proxy", "up")
	v.save()
	v.stopped()
	fmt.Println("PASS native: no Caddy on PATH, primary/fallback/worktree, Host/scheme, case/root-dot, landing, strict port and HTTPS rejection")

	// Missing dependency is a real product failure with no HTTP downgrade.
	v.settings.Proxy.Engine = config.CaddyEngine
	v.settings.Hostnames.HTTPS = true
	v.save()
	failure := v.failure("proxy", "up")
	ensure(strings.Contains(failure, "separately installed"), "missing-Caddy failure not actionable: %s", failure)
	v.stopped()
	v.closed(v.settings.Hostnames.HTTPPort)
	check(os.Symlink(v.caddy, filepath.Join(v.bin, "caddy")), "real Caddy PATH")
	occupied = v.listen()
	v.settings.Hostnames.HTTPSPort = occupied.Addr().(*net.TCPAddr).Port
	v.save()
	v.failure("proxy", "up")
	v.stopped()
	v.closed(v.settings.Hostnames.HTTPPort)
	check(occupied.Close(), "HTTPS conflict release")
	// Free the same previously conflicting endpoint and retry immediately with
	// unchanged persistent storage; no stale certificate lock wait/deletion.
	// Concurrent actual starts must converge on one live controller/owned child.
	var wg sync.WaitGroup
	outputs := make([]string, 2)
	errs := make([]error, 2)
	for i := range outputs {
		wg.Add(1)
		go func(i int) { defer wg.Done(); outputs[i], errs[i] = v.execute("proxy", "up") }(i)
	}
	wg.Wait()
	for i := range outputs {
		check(errs[i], "concurrent start: %s", outputs[i])
	}
	v.remember()
	v.loadRoots()
	live := v.current()
	ensure(live.Proxy.Running && live.Proxy.Accepting && live.Proxy.Engine == "caddy", "Caddy not ready: %+v", live.Proxy)
	v.identity()
	for _, site := range []config.Site{demo, work} {
		names, err := v.settings.RouteHostnames(site)
		check(err, "Caddy names")
		for _, name := range names {
			v.observed(name, name, true, site, true)
			v.certificate(name)
		}
	}
	v.observed("DEMO.LOCALHOST", "DEMO.LOCALHOST", true, demo, true)
	v.observed("demo.localhost.", "demo.localhost.", true, demo, true)
	v.observed("auth.work.localhost", "AUTH.WORK.LOCALHOST.", true, work, true)
	v.observed("demo.localhost.", "demo.localhost", true, demo, true)
	v.certificate("servd.localhost")
	for _, pair := range [][2]string{{"demo.localhost", "auth.work.localhost"}, {"auth.work.localhost", "demo.localhost"}, {"demo.localhost", "unrelated.localhost"}, {"demo.localhost", "extra.demo.localhost"}, {"demo.localhost", "servd.localhost"}} {
		code, _, _ := v.request(pair[0], pair[1], true, "/")
		ensure(code == 404, "SNI/Host isolation %v returned %d", pair, code)
	}
	conn, err := v.tlsDial("unregistered.localhost")
	if conn != nil {
		_ = conn.Close()
	}
	ensure(err != nil, "unknown SNI got a trusted certificate")
	v.websocket("demo.localhost")
	v.redirects(demo, work)
	code, landing, headers := v.request("servd.localhost", "servd.localhost", true, "/")
	ensure(code == 200 && strings.Contains(headers.Get("Content-Type"), "text/html") && strings.Contains(landing, v.settings.SiteURL(demo)) && strings.Contains(landing, "data:image/png;base64,") && strings.Contains(landing, "trust"), "Caddy landing content/QR/URLs/trust notice missing")
	v.urls(demo, true)
	fmt.Println("PASS Caddy: direct HTTP backends, exact internal-issuer TLS, Host/XFH/XFP/XFF, case/root-dot, SNI isolation, WebSocket, redirects, landing and public UX")

	added := v.preview(config.Site{Slug: "added", Path: v.project("added")})
	// Registry identity rename without changing the running process key.
	check(config.MutateRegistry(func(r *config.Registry) error { r.Find("added").HostPrefix = "renamed"; return nil }), "rename route")
	added.HostPrefix = "renamed"
	v.awaitRoute(added)
	v.await404("added.localhost")
	v.command("down", "added")
	oldPort := added.Port
	blocker, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(oldPort)))
	check(err, "occupy stopped saved backend port")
	v.closers = append(v.closers, blocker)
	added = v.preview(added)
	ensure(added.Port != oldPort, "occupied backend port was reused")
	check(blocker.Close(), "release old backend")
	registry, err := os.ReadFile(config.RegistryPath())
	check(err, "save accepted registry")
	check(config.MutateRegistry(func(r *config.Registry) error {
		r.Sites = append(r.Sites, config.Site{Slug: "servd", Path: v.root, Port: v.port()})
		return nil
	}), "invalid collision")
	v.await("reported invalid registry", func() bool {
		b, _ := os.ReadFile(filepath.Join(config.LogDir(), "__proxy.log"))
		return strings.Contains(string(b), "hostname collision")
	})
	v.observed("demo.localhost", "demo.localhost", true, demo, true)
	_, retained, _ := v.request("servd.localhost", "servd.localhost", true, "/")
	ensure(retained == landing || strings.Contains(retained, v.settings.SiteURL(added)), "invalid registry lost landing")
	check(config.WriteAtomic(config.RegistryPath(), registry), "correct registry")
	v.awaitRoute(added)
	v.command("rm", "added")
	v.await404("renamed.added.localhost")
	// Corrected bytes must subsequently converge to a NEW route, not just keep serving old routes.
	recovered := v.add("recovered", "", false)
	v.command("up", "recovered", "--wait", "--timeout", "10s")
	v.awaitRoute(recovered)
	v.command("rm", "recovered")
	v.await404("recovered.localhost")
	ensure(v.site("demo").PID == demoPID && v.site("work").PID == workPID, "registry edits restarted unrelated backends")
	fmt.Println("PASS reconciliation: immediate HTTPS previews after add and occupied port replacement, rename/remove, rejected landing collision retains routes, corrected convergence, unrelated backend PIDs stable")

	// Desired edits cannot change live public URLs, route family, or stop target.
	liveSettings := v.settings
	rootCA, err := os.ReadFile(v.caPath())
	check(err, "read persistent CA")
	v.settings.Proxy.Engine = config.NativeEngine
	v.settings.Hostnames.HTTPS = false
	v.settings.Hostnames.HTTPPort = v.port()
	v.settings.Hostnames.TLD = "next.localhost"
	v.save()
	v.urlsWith(demo, liveSettings, true)
	up := v.command("proxy", "up")
	ensure(strings.Contains(up, "down"), "desired edit omitted explicit switch guidance")
	ensure(v.current().Proxy.PID == live.Proxy.PID, "desired edits changed live controller")
	v.observed("demo.localhost", "demo.localhost", true, demo, true)
	v.stop()
	v.command("proxy", "up")
	v.remember()
	v.observed("demo.next.localhost", "demo.next.localhost", false, demo, false)
	v.urls(demo, false)
	v.stop()
	v.settings = liveSettings
	v.save()
	// Foreground must have the same registry observer as background mode.
	fg := v.startForeground()
	v.loadRoots()
	v.observed("demo.localhost", "demo.localhost", true, demo, true)
	next := v.add("foreground", "", false)
	v.command("up", "foreground", "--wait", "--timeout", "10s")
	v.awaitRoute(next)
	check(config.MutateRegistry(func(r *config.Registry) error { r.Find("foreground").HostPrefix = "changed"; return nil }), "foreground rename")
	next.HostPrefix = "changed"
	v.awaitRoute(next)
	v.await404("foreground.localhost")
	v.command("rm", "foreground")
	v.await404("changed.foreground.localhost")
	v.failure("proxy")
	v.stop()
	select {
	case err := <-fg.done:
		check(err, "foreground exit")
	case <-time.After(5 * time.Second):
		panic("foreground controller did not exit")
	}
	// Unexpected owned-child death must clear readiness, not advertise HTTP.
	v.command("proxy", "up")
	v.remember()
	st, err := state.Load()
	check(err, "child-exit state")
	entry, ok := st.Get("__proxy")
	ensure(ok && state.EntryAlive(entry) && entry.Proxy != nil && entry.Proxy.Caddy != nil, "child-exit ownership")
	child := entry.Proxy.Caddy
	ensure(state.ProcessMatches(child.PID, child.Identity), "child-exit identity")
	process, err := os.FindProcess(child.PID)
	check(err, "owned child handle")
	check(process.Kill(), "kill only verified owned child")
	v.await("controller observes child exit", func() bool { return !v.current().Proxy.Running })
	v.closed(v.settings.Hostnames.HTTPPort)
	v.closed(v.settings.Hostnames.HTTPSPort)
	v.stop()
	afterCA, err := os.ReadFile(v.caPath())
	check(err, "CA after switches")
	ensure(string(afterCA) == string(rootCA), "ordinary down/up rotated CA")
	ensure(v.site("demo").PID == demoPID && v.site("work").PID == workPID, "engine switching restarted backend")
	v.direct(demo)
	v.direct(work)
	fmt.Println("PASS lifecycle: concurrent/idempotent ownership, desired/live precedence, native↔Caddy switch, foreground add/rename/remove, persistent CA, app PID independence, no-downgrade failures")
	return nil
}

func check(err error, format string, args ...any) {
	if err != nil {
		panic(fmt.Sprintf(format, args...) + ": " + err.Error())
	}
}
func ensure(ok bool, format string, args ...any) {
	if !ok {
		panic(fmt.Sprintf(format, args...))
	}
}
func (v *verifier) port() int {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	check(err, "allocate high port")
	p := l.Addr().(*net.TCPAddr).Port
	check(l.Close(), "release port reservation")
	if p < 1024 || slices.Contains(v.ports, p) {
		return v.port()
	}
	v.ports = append(v.ports, p)
	return p
}
func (v *verifier) listen() net.Listener {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	check(err, "occupied listener")
	v.closers = append(v.closers, l)
	v.ports = append(v.ports, l.Addr().(*net.TCPAddr).Port)
	return l
}
func (v *verifier) save() { check(config.SaveSettings(v.settings), "save settings") }
func (v *verifier) execute(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, v.binary, args...)
	c.Dir = v.root
	b, err := c.CombinedOutput()
	return string(b), err
}
func (v *verifier) command(args ...string) string {
	out, err := v.execute(args...)
	check(err, "servd %s: %s", strings.Join(args, " "), out)
	return out
}
func (v *verifier) failure(args ...string) string {
	out, err := v.execute(args...)
	ensure(err != nil, "servd %s unexpectedly succeeded: %s", strings.Join(args, " "), out)
	return out
}
func (v *verifier) project(slug string) string {
	project := filepath.Join(v.root, "projects", slug)
	check(os.MkdirAll(project, 0700), "fixture project")
	cmd := strconv.Quote(v.self) + " --backend " + slug
	check(os.WriteFile(filepath.Join(project, ".servd.toml"), []byte("cmd = "+strconv.Quote(cmd)+"\n"), 0600), "fixture command")
	return project
}
func (v *verifier) add(slug, prefix string, preserve bool) config.Site {
	project := v.project(slug)
	p := v.port()
	args := []string{"add", project, "--slug", slug, "--port", strconv.Itoa(p)}
	if prefix != "" {
		args = append(args, "--host-prefix", prefix)
	}
	out := v.command(args...)
	site := config.Site{Slug: slug, Path: project, Port: p, HostPrefix: prefix, PreserveHost: preserve}
	ensure(strings.Contains(out, v.settings.SiteURL(site)) && strings.Contains(out, fmt.Sprintf("http://127.0.0.1:%d/", p)), "add omitted public/direct URL: %s", out)
	if preserve {
		check(config.MutateRegistry(func(r *config.Registry) error { r.Find(slug).PreserveHost = true; return nil }), "preserve-host fixture")
	}
	return site
}
func (v *verifier) preview(site config.Site) config.Site {
	out := v.command("up", site.Path, "--ensure", "--wait", "--json", "--single", "--timeout", "10s")
	var got struct {
		siteStatus
		Running bool
	}
	check(json.Unmarshal([]byte(out), &got), "single preview: %s", out)
	ensure(got.Running && got.Slug == site.Slug && got.URL == v.settings.SiteURL(site), "unexpected preview: %s", out)
	site.Port = got.Port
	v.ports = append(v.ports, site.Port)
	// A preview must reach the new backend on the first request, without retries.
	names, err := v.settings.RouteHostnames(site)
	check(err, "preview hostnames")
	for _, host := range names {
		v.observed(host, host, true, site, true)
		v.certificate(host)
	}
	return site
}
func (v *verifier) current() status {
	var s status
	out := v.command("status", "--json")
	check(json.Unmarshal([]byte(out), &s), "decode status: %s", out)
	ensure(!strings.Contains(out, "admin_address") && !strings.Contains(out, "identity"), "public JSON leaked private runtime")
	return s
}
func (v *verifier) site(slug string) siteStatus {
	for _, s := range v.current().Sites {
		if s.Slug == slug {
			return s
		}
	}
	panic("missing status site: " + slug)
}
func (v *verifier) remember() {
	st, err := state.Load()
	check(err, "load owned identity")
	if e, ok := st.Get("__proxy"); ok {
		v.owned = append(v.owned, e)
		if e.Proxy != nil && e.Proxy.Caddy != nil {
			_, p, err := net.SplitHostPort(e.Proxy.Caddy.AdminAddress)
			check(err, "admin endpoint")
			port, err := strconv.Atoi(p)
			check(err, "admin port")
			ensure(port > 1023 && port != 2019, "non-private admin port")
			v.ports = append(v.ports, port)
		}
	}
}
func (v *verifier) identity() {
	st, err := state.Load()
	check(err, "live state")
	e, ok := st.Get("__proxy")
	ensure(ok && state.EntryAlive(e) && e.Proxy != nil && e.Proxy.Caddy != nil, "unproven live identities")
	ensure(state.ProcessMatches(e.PID, e.Identity) && state.ProcessMatches(e.Proxy.Caddy.PID, e.Proxy.Caddy.Identity), "recorded identities not alive")
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: time.Second}
	r, err := client.Get("http://" + e.Proxy.Caddy.AdminAddress + "/config/")
	check(err, "private admin origin test")
	defer func() { _ = r.Body.Close() }()
	ensure(r.StatusCode == 403, "admin accepted missing Origin: %d", r.StatusCode)
}
func (v *verifier) stopped() {
	s := v.current()
	ensure(!s.Proxy.Running && !s.Proxy.Accepting, "failed/stopped proxy advertised ready: %+v", s.Proxy)
}
func (v *verifier) stop() {
	v.remember()
	v.command("proxy", "down")
	v.stopped()
	for _, e := range v.owned {
		ensure(!state.EntryProcessAlive(e), "owned controller still alive: %d", e.PID)
		if e.Proxy != nil && e.Proxy.Caddy != nil {
			ensure(!state.ProcessMatches(e.Proxy.Caddy.PID, e.Proxy.Caddy.Identity), "owned Caddy child still alive")
		}
	}
}
func (v *verifier) caPath() string {
	return filepath.Join(config.StateDir(), "caddy", "data", "pki", "authorities", "local", "root.crt")
}
func (v *verifier) loadRoots() {
	pem, err := os.ReadFile(v.caPath())
	check(err, "instance CA")
	v.roots = x509.NewCertPool()
	ensure(v.roots.AppendCertsFromPEM(pem), "unreadable instance CA")
}
func (v *verifier) tlsDial(name string) (*tls.Conn, error) {
	d := &net.Dialer{Timeout: time.Second}
	return tls.DialWithDialer(d, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(v.currentPort(true))), &tls.Config{RootCAs: v.roots, ServerName: name, MinVersion: tls.VersionTLS12})
}
func (v *verifier) currentPort(secure bool) int {
	if secure {
		return v.settings.Hostnames.HTTPSPort
	}
	return v.settings.Hostnames.HTTPPort
}
func (v *verifier) request(sni, host string, secure bool, path string) (int, string, http.Header) {
	var conn net.Conn
	var err error
	if secure {
		conn, err = v.tlsDial(sni)
	} else {
		conn, err = net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(v.currentPort(false))), time.Second)
	}
	check(err, "dial %s", sni)
	defer func() { _ = conn.Close() }()
	check(conn.SetDeadline(time.Now().Add(3*time.Second)), "request deadline")
	port := v.currentPort(secure)
	req, err := http.NewRequest("GET", "http://"+net.JoinHostPort(host, strconv.Itoa(port))+path, nil)
	check(err, "request")
	req.Header.Set("X-Forwarded-Proto", "http-spoof")
	req.Header.Set("X-Forwarded-For", "198.51.100.20")
	check(req.Write(conn), "write request")
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	check(err, "read response %s/%s", sni, host)
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	check(err, "response body")
	return res.StatusCode, string(body), res.Header
}
func (v *verifier) observed(sni, host string, secure bool, site config.Site, spoof bool) {
	code, body, _ := v.request(sni, host, secure, "/headers")
	ensure(code == 200, "route %s/%s status %d: %s", sni, host, code, body)
	var got observation
	check(json.Unmarshal([]byte(body), &got), "backend observation")
	authority := net.JoinHostPort(host, strconv.Itoa(v.currentPort(secure)))
	wantHost := net.JoinHostPort("127.0.0.1", strconv.Itoa(site.Port))
	if site.PreserveHost {
		wantHost = authority
	}
	scheme := "http"
	if secure {
		scheme = "https"
	}
	ensure(got.Marker == site.Slug && got.Host == wantHost && got.ForwardedHost == authority && got.Proto == scheme, "backend headers %s: %+v want Host=%s XFH=%s XFP=%s", sni, got, wantHost, authority, scheme)
	if spoof {
		ensure(!strings.Contains(got.ForwardedFor, "198.51.100.20"), "spoofed XFF reached backend: %s", got.ForwardedFor)
	}
}
func (v *verifier) certificate(name string) {
	conn, err := v.tlsDial(name)
	check(err, "verified certificate %s", name)
	defer func() { _ = conn.Close() }()
	cs := conn.ConnectionState()
	ensure(len(cs.VerifiedChains) > 0 && len(cs.PeerCertificates) > 0, "TLS not verified")
	leaf := cs.PeerCertificates[0]
	ensure(len(leaf.DNSNames) == 1 && leaf.DNSNames[0] == name && strings.Contains(leaf.Issuer.CommonName, "Caddy Local Authority"), "non-exact/internal certificate %s: %v issuer=%s", name, leaf.DNSNames, leaf.Issuer.CommonName)
}
func (v *verifier) direct(site config.Site) {
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: time.Second}
	r, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", site.Port))
	check(err, "direct backend")
	defer func() { _ = r.Body.Close() }()
	var o observation
	check(json.NewDecoder(r.Body).Decode(&o), "direct backend body")
	ensure(o.Marker == site.Slug, "direct backend changed")
}
func (v *verifier) urls(site config.Site, secure bool) { v.urlsWith(site, v.settings, secure) }
func (v *verifier) urlsWith(site config.Site, settings config.Settings, secure bool) {
	want := settings.SiteURL(site)
	s := v.current()
	p := s.Proxy
	engine, scheme, https := "native", "http", 0
	if secure {
		engine, scheme, https = "caddy", "https", settings.Hostnames.HTTPSPort
	}
	ensure(p.Engine == engine && p.Scheme == scheme && p.Port == settings.PublicPort() && p.HTTPPort == settings.Hostnames.HTTPPort && p.HTTPSPort == https && p.LandingURL == settings.LandingURL() && p.PrimaryPattern == settings.PrimaryURLPattern() && slices.Equal(p.FallbackPatterns, settings.FallbackURLPatterns()), "public proxy JSON differs from active endpoint: %+v", p)
	got := v.site(site.Slug)
	ensure(got.URL == want && got.DirectURL == fmt.Sprintf("http://127.0.0.1:%d/", got.Port) && slices.Equal(got.FallbackURLs, settings.FallbackURLs(site)), "site public/direct JSON mismatch: %+v", got)
	ensure(strings.TrimSpace(v.command("link", site.Slug)) == want, "link mismatch")
	copy := v.command("copy", site.Slug)
	encoded := strings.TrimSuffix(strings.TrimPrefix(copy, "\x1b]52;c;"), "\a")
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	check(err, "decode OSC52")
	ensure(string(decoded) == want, "clipboard mismatch")
	_ = os.Remove(filepath.Join(os.Getenv("HOME"), "opened-url"))
	v.command("open", site.Slug)
	v.await("captured opener", func() bool {
		opened, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "opened-url"))
		return err == nil && strings.TrimSpace(string(opened)) == want
	})
}
func (v *verifier) redirects(sites ...config.Site) {
	names := []string{"servd.localhost"}
	for _, site := range sites {
		n, err := v.settings.RouteHostnames(site)
		check(err, "redirect names")
		names = append(names, n...)
	}
	names = append(names, "DEMO.LOCALHOST", "demo.localhost.", "servd.localhost.")
	for _, name := range names {
		code, _, h := v.request(name, name, false, "/escaped%2Fpath?q=a%20b")
		want := fmt.Sprintf("https://%s:%d/escaped%%2Fpath?q=a%%20b", name, v.settings.Hostnames.HTTPSPort)
		ensure(code == 308 && h.Get("Location") == want, "redirect %s: %d %q", name, code, h.Get("Location"))
	}
	code, _, _ := v.request("unknown.localhost", "unknown.localhost", false, "/")
	ensure(code == 404, "unknown HTTP was redirected")
}
func (v *verifier) await(label string, fn func() bool) {
	deadline := time.Now().Add(12 * time.Second)
	for {
		if fn() {
			return
		}
		ensure(time.Now().Before(deadline), "timeout waiting for %s", label)
		time.Sleep(100 * time.Millisecond)
	}
}
func (v *verifier) awaitRoute(site config.Site) {
	names, err := v.settings.RouteHostnames(site)
	check(err, "await hostnames")
	for _, host := range names {
		v.await("verified route "+host, func() (ok bool) {
			defer func() {
				if recover() != nil {
					ok = false
				}
			}()
			v.observed(host, host, true, site, true)
			return true
		})
		v.certificate(host)
	}
}
func (v *verifier) await404(host string) {
	v.await("removed route "+host, func() bool {
		conn, err := v.tlsDial(host)
		if err == nil {
			_ = conn.Close()
			code, _, _ := v.request(host, host, true, "/")
			if code != 404 {
				return false
			}
		}
		// Removed names need not retain a certificate. Independently prove the live
		// landing is still verified/reachable and no longer advertises this route.
		_, landing, _ := v.request("servd.localhost", "servd.localhost", true, "/")
		return !strings.Contains(landing, "https://"+host+":")
	})
}
func (v *verifier) startForeground() *foreground {
	f := &foreground{command: exec.Command(v.binary, "proxy"), done: make(chan error, 1)}
	log, err := os.Create(filepath.Join(v.root, "foreground.log"))
	check(err, "foreground log")
	v.closers = append(v.closers, log)
	f.command.Stdout, f.command.Stderr = log, log
	f.command.Dir = v.root
	check(f.command.Start(), "foreground start")
	v.foregrounds = append(v.foregrounds, f)
	go func() { f.done <- f.command.Wait() }()
	v.await("foreground readiness", func() bool { return v.current().Proxy.Running })
	v.remember()
	return f
}
func (v *verifier) closed(port int) {
	v.await(fmt.Sprintf("closed listener %d", port), func() bool {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 100*time.Millisecond)
		if conn != nil {
			_ = conn.Close()
		}
		return err != nil
	})
}
func (v *verifier) cleanup() (err error) {
	if v.root == "" {
		return nil
	}
	// Always remove private artifacts, even if a process/listener check fails.
	defer func() { err = errors.Join(err, os.RemoveAll(v.root)) }()
	if v.binary != "" && v.isolated {
		// Keep identity-checked app cleanup available even if a failed scenario left
		// an unreadable registry which prevents the normal CLI bulk selection.
		st, _ := state.Load()
		_, _ = v.execute("proxy", "down")
		_, _ = v.execute("down", "--all")
		if st != nil {
			for slug, e := range st.Entries {
				if slug == "__proxy" {
					continue
				}
				if state.EntryProcessAlive(e) {
					_ = supervisor.Stop(slug)
				}
				if state.EntryProcessAlive(e) {
					err = errors.Join(err, fmt.Errorf("cleanup left backend %s pid %d", slug, e.PID))
				}
			}
		}
	}
	for _, f := range v.foregrounds {
		if f.command.Process != nil {
			_ = f.command.Process.Kill()
		}
	}
	for _, c := range v.closers {
		_ = c.Close()
	}
	for _, e := range v.owned {
		if state.EntryProcessAlive(e) {
			err = errors.Join(err, fmt.Errorf("cleanup left controller %d", e.PID))
		}
		if e.Proxy != nil && e.Proxy.Caddy != nil && state.ProcessMatches(e.Proxy.Caddy.PID, e.Proxy.Caddy.Identity) {
			err = errors.Join(err, fmt.Errorf("cleanup left Caddy %d", e.Proxy.Caddy.PID))
		}
	}
	for _, p := range v.ports {
		deadline := time.Now().Add(3 * time.Second)
		for {
			conn, dialErr := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)), 100*time.Millisecond)
			if conn != nil {
				_ = conn.Close()
			}
			if dialErr != nil {
				break
			}
			if time.Now().After(deadline) {
				err = errors.Join(err, fmt.Errorf("cleanup listener %d remains open", p))
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return err
}

// The managed fixture speaks ordinary HTTP and a minimal RFC6455 text echo. It
// runs as an app launched by servd, so PID and port allocation are real evidence.
func backend() {
	marker := "fixture"
	if len(os.Args) > 2 {
		marker = os.Args[2]
	}
	addr := net.JoinHostPort("127.0.0.1", os.Getenv("PORT"))
	fmt.Println("verification backend", marker, addr)
	err := http.ListenAndServe(addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			serveWebSocket(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(observation{marker, r.Host, r.Header.Get("X-Forwarded-Host"), r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-For"), os.Getpid()})
	}))
	check(err, "fixture backend")
}
func serveWebSocket(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "upgrade required", 400)
		return
	}
	conn, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
	if rw.Flush() != nil {
		return
	}
	for range 2 {
		payload, err := readFrame(rw.Reader, true)
		if err != nil {
			return
		}
		if len(payload) > 125 {
			return
		}
		_, _ = rw.Write(append([]byte{0x81, byte(len(payload))}, payload...))
		if rw.Flush() != nil {
			return
		}
	}
}
func readFrame(r *bufio.Reader, masked bool) ([]byte, error) {
	head := make([]byte, 2)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, err
	}
	if head[0] != 0x81 || (head[1]&0x80 != 0) != masked {
		return nil, errors.New("unexpected WebSocket text frame")
	}
	size := int(head[1] & 0x7f)
	if size == 126 {
		b := make([]byte, 2)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		size = int(binary.BigEndian.Uint16(b))
	}
	if size > 4096 {
		return nil, errors.New("fixture frame too large")
	}
	key := make([]byte, 4)
	if masked {
		if _, err := io.ReadFull(r, key); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= key[i%4]
		}
	}
	return payload, nil
}
func (v *verifier) websocket(host string) {
	conn, err := v.tlsDial(host)
	check(err, "WebSocket verified TLS")
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	authority := net.JoinHostPort(host, strconv.Itoa(v.settings.Hostnames.HTTPSPort))
	key := base64.StdEncoding.EncodeToString([]byte("servd-websocket!!"))
	_, err = fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n", authority, key)
	check(err, "WebSocket handshake")
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, nil)
	check(err, "WebSocket response")
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	ensure(res.StatusCode == 101 && res.Header.Get("Sec-WebSocket-Accept") == base64.StdEncoding.EncodeToString(sum[:]), "WebSocket upgrade failed")
	for _, message := range []string{"hello through Caddy", "second real exchange"} {
		payload := []byte(message)
		frame := []byte{0x81, 0x80 | byte(len(payload)), 1, 2, 3, 4}
		for i, b := range payload {
			frame = append(frame, b^byte(i%4+1))
		}
		_, err = conn.Write(frame)
		check(err, "WebSocket send")
		echo, err := readFrame(reader, false)
		check(err, "WebSocket echo")
		ensure(string(echo) == message, "WebSocket message differs")
	}
}
