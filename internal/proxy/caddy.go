package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/state"
)

// caddyLaunch is private immutable input for the controller, never a user API.
type caddyLaunch struct {
	Settings   config.Settings `json:"settings"`
	Executable string          `json:"executable"`
}

type caddyController struct {
	launch       caddyLaunch
	options      CaddyConfigOptions
	child        state.CaddyRuntime
	command      *exec.Cmd
	done         chan struct{}
	exitErr      error
	adminOwned   bool
	applied      []byte
	appliedSites []config.Site
	mdns         *Server
	registrySeen bool
	registryData []byte // last observed bytes, not a claim of successful application
	registryErr  string
}

func caddyPath(name string) string { return filepath.Join(config.StateDir(), "caddy", name) }

// WaitCaddyRoute shares the backend readiness deadline. Only config.json has
// passed the controller's active configuration and TLS checks.
func WaitCaddyRoute(settings config.Settings, site config.Site, st *state.State, deadline time.Time) error {
	host, err := settings.PrimaryHostname(site)
	if err != nil {
		return err
	}
	controller, _ := st.Get(Slug)
	backend, _ := st.Get(site.Slug)
	dial := net.JoinHostPort(settings.BindHost, strconv.Itoa(backend.Port))
	for {
		if controller.Proxy == nil || controller.Proxy.Caddy == nil || !state.EntryAlive(controller) {
			return fmt.Errorf("the Caddy proxy stopped before routing %s", host)
		}
		if !state.EntryAlive(backend) {
			return fmt.Errorf("%s exited before Caddy was ready", site.Slug)
		}
		ready, err := caddyRouteApplied(controller.Proxy.Caddy.AdminAddress, host, dial)
		if err != nil {
			return fmt.Errorf("read applied Caddy routes: %w", err)
		}
		if ready {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("timed out waiting for Caddy to route %s to %s (see %s)", host, dial, controller.Log)
		}
		time.Sleep(min(remaining, 50*time.Millisecond))
	}
}

func caddyRouteApplied(admin, host, dial string) (bool, error) {
	data, err := os.ReadFile(caddyPath("config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Decode only the fields generated for the owned HTTPS reverse proxy.
	type route struct {
		Match  []struct{ Host []string }
		Handle []struct {
			Handler   string
			Upstreams []struct{ Dial string }
		}
	}
	var applied struct {
		Admin struct{ Listen string }
		Apps  struct {
			HTTP struct {
				Servers struct{ HTTPS struct{ Routes []route } }
			}
		}
	}
	if err := json.Unmarshal(data, &applied); err != nil {
		return false, err
	}
	if applied.Admin.Listen != admin {
		return false, nil
	}
	for _, r := range applied.Apps.HTTP.Servers.HTTPS.Routes {
		if len(r.Match) == 1 && slices.Contains(r.Match[0].Host, host) && len(r.Handle) == 1 {
			h := r.Handle[0]
			return h.Handler == "reverse_proxy" && len(h.Upstreams) == 1 && h.Upstreams[0].Dial == dial, nil
		}
	}
	return false, nil
}

func prepareCaddyLaunch(settings config.Settings) (string, error) {
	if err := settings.Validate(); err != nil {
		return "", err
	}
	executable, err := exec.LookPath("caddy")
	if err != nil {
		return "", fmt.Errorf("the Caddy engine requires a separately installed caddy executable on PATH: %w", err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return "", err
	}
	for _, dir := range []string{config.StateDir(), caddyPath(""), caddyPath("data"), caddyPath("config-home"), caddyPath("data-home")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", err
		}
	}
	data, err := json.Marshal(caddyLaunch{Settings: settings, Executable: executable})
	if err != nil {
		return "", err
	}
	path := caddyPath("runtime.json")
	return path, config.WriteAtomic(path, data)
}

func loadCaddyLaunch(path string) (caddyLaunch, error) {
	var launch caddyLaunch
	data, err := os.ReadFile(path)
	if err != nil {
		return launch, err
	}
	if err := json.Unmarshal(data, &launch); err != nil {
		return launch, err
	}
	if err := launch.Settings.Validate(); err != nil {
		return launch, err
	}
	if launch.Settings.Proxy.Engine != config.CaddyEngine || !filepath.IsAbs(launch.Executable) {
		return launch, errors.New("invalid Caddy worker launch snapshot")
	}
	return launch, nil
}

func caddyEnvironment() []string {
	env := os.Environ()
	for _, value := range []string{"XDG_CONFIG_HOME=" + caddyPath("config-home"), "XDG_DATA_HOME=" + caddyPath("data-home")} {
		key := value[:strings.IndexByte(value, '=')+1]
		found := false
		for i, existing := range env {
			if len(existing) >= len(key) && existing[:len(key)] == key {
				env[i], found = value, true
				break
			}
		}
		if !found {
			env = append(env, value)
		}
	}
	return env
}

// reserveCaddyAdmin excludes saved backend ports even when their apps are stopped.
func reserveCaddyAdmin(settings config.Settings, sites []config.Site) (net.Listener, error) {
	excluded := map[int]bool{settings.Hostnames.HTTPPort: true, settings.Hostnames.HTTPSPort: true}
	for _, site := range sites {
		excluded[site.Port] = true
	}
	var rejected []net.Listener
	defer func() {
		for _, listener := range rejected {
			_ = listener.Close()
		}
	}()
	for {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		port := listener.Addr().(*net.TCPAddr).Port
		if port >= 1024 && !excluded[port] {
			return listener, nil
		}
		rejected = append(rejected, listener)
	}
}

func (c *caddyController) validate(ctx context.Context, candidate []byte) error {
	if err := config.WriteAtomic(caddyPath("candidate.json"), candidate); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, c.launch.Executable, "validate", "--config", caddyPath("candidate.json"))
	command.Env = caddyEnvironment()
	output, err := command.CombinedOutput()
	if len(output) > 0 {
		log.Printf("caddy validate: %s", bytes.TrimSpace(output))
	}
	if err != nil {
		return fmt.Errorf("failed to validate the Caddy configuration: %w: %s", err, bytes.TrimSpace(output))
	}
	return nil
}

// Check ordinary conflicts before Caddy begins asynchronous certificate issuance.
// A failed first bind can otherwise interrupt issuance with storage locks held.
// Permission failures are left to Caddy: its executable may have low-port
// capabilities that servd does not. This is only a preflight; Caddy must still
// bind both actual listeners and prove readiness after the release/bind race.
func checkCaddyPublicListeners(settings config.Settings) error {
	for _, port := range [...]int{settings.Hostnames.HTTPPort, settings.Hostnames.HTTPSPort} {
		listener, err := net.Listen("tcp", net.JoinHostPort(settings.BindHost, strconv.Itoa(port)))
		if err != nil {
			if isPermissionError(err) {
				continue
			}
			return fmt.Errorf("the Caddy public listener on port %d is unavailable: %w", port, err)
		}
		_ = listener.Close()
	}
	return nil
}

func startCaddyController(ctx context.Context, launch caddyLaunch, childStarted func(state.CaddyRuntime)) (*caddyController, error) {
	registry, err := config.LoadRegistry()
	if err != nil {
		return nil, err
	}
	if err := checkCaddyPublicListeners(launch.Settings); err != nil {
		return nil, err
	}
	reservation, err := reserveCaddyAdmin(launch.Settings, registry.Sites)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reservation.Close() }()
	storage, err := filepath.Abs(caddyPath("data"))
	if err != nil {
		return nil, err
	}
	c := &caddyController{launch: launch, options: CaddyConfigOptions{HTTPSPort: launch.Settings.Hostnames.HTTPSPort, AdminAddress: reservation.Addr().String(), StorageRoot: storage}, done: make(chan struct{})}
	candidate, err := GenerateCaddyConfig(launch.Settings, registry.Sites, c.options)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(caddyPath("candidate.json")) }()
	if err := c.validate(ctx, candidate); err != nil {
		return nil, err
	}
	logFile, err := openControllerLog()
	if err != nil {
		return nil, err
	}
	defer func() { _ = logFile.Close() }()
	c.command = exec.Command(launch.Executable, "run", "--config", caddyPath("candidate.json"))
	c.command.Env = caddyEnvironment()
	c.command.Stdout, c.command.Stderr = logFile, logFile
	// The child inherits the worker's process group; never detach it separately.
	_ = reservation.Close()
	if err := c.command.Start(); err != nil {
		return nil, fmt.Errorf("start owned Caddy: %w", err)
	}
	go func() { c.exitErr = c.command.Wait(); close(c.done) }()
	identity, err := state.ProcessIdentity(c.command.Process.Pid)
	if err != nil {
		_ = c.command.Process.Kill()
		<-c.done
		return nil, err
	}
	c.child = state.CaddyRuntime{PID: c.command.Process.Pid, Identity: identity, AdminAddress: c.options.AdminAddress}
	if childStarted != nil {
		childStarted(c.child)
	}
	failed := true
	defer func() {
		if failed {
			c.shutdown()
		}
	}()
	if err := c.waitReady(ctx, registry.Sites, candidate); err != nil {
		return nil, fmt.Errorf("failed to start Caddy HTTPS (HTTP :%d, HTTPS :%d; see %s): %w\n%s", launch.Settings.Hostnames.HTTPPort, launch.Settings.Hostnames.HTTPSPort, logFile.Name(), err, controllerDiagnostics())
	}
	// Reuse only mDNS publication, never the native data-plane server.
	c.mdns = &Server{settings: launch.Settings}
	c.reconcileMDNS(registry.Sites)
	if err := c.mdns.startMDNS(ctx); err != nil {
		return nil, err
	}
	if err := config.WriteAtomic(caddyPath("config.json"), candidate); err != nil {
		return nil, err
	}
	c.applied = candidate
	c.appliedSites = append([]config.Site{}, registry.Sites...)
	failed = false
	return c, nil
}

var caddyAdminClient = &http.Client{
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	Timeout:       300 * time.Millisecond,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func caddyAdmin(ctx context.Context, child state.CaddyRuntime, method, path string, body []byte) ([]byte, error) {
	if !state.ProcessMatches(child.PID, child.Identity) {
		return nil, errors.New("owned Caddy child is not alive with its recorded identity")
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://"+child.AdminAddress+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Origin", "http://"+child.AdminAddress)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := caddyAdminClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("request to Caddy admin %s failed: %s: %s", path, response.Status, bytes.TrimSpace(data))
	}
	return data, nil
}

func localDialHost(host string) string {
	switch host {
	case "", "0.0.0.0":
		return "127.0.0.1"
	case "::":
		return "::1"
	}
	return host
}

func caddyNames(settings config.Settings, sites []config.Site) ([]string, error) {
	landing, err := settings.PrimaryHostname(config.Site{Slug: "servd"})
	if err != nil {
		return nil, err
	}
	names := []string{landing}
	for _, site := range sites {
		hosts, err := settings.RouteHostnames(site)
		if err != nil {
			return nil, err
		}
		names = append(names, hosts...)
	}
	return names, nil
}

func (c *caddyController) waitReady(ctx context.Context, sites []config.Site, candidate []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	names, err := caddyNames(c.launch.Settings, sites)
	if err != nil {
		return err
	}
	var expected any
	if err := json.Unmarshal(candidate, &expected); err != nil {
		return err
	}
	var lastErr error
	for {
		select {
		case <-c.done:
			return fmt.Errorf("owned Caddy exited before readiness: %v", c.exitErr)
		default:
		}
		if !state.ProcessMatches(c.child.PID, c.child.Identity) {
			return errors.New("owned Caddy identity lost before readiness")
		}
		lastErr = func() error {
			data, err := caddyAdmin(ctx, c.child, http.MethodGet, "/config/", nil)
			if err != nil {
				return err
			}
			var active any
			if err := json.Unmarshal(data, &active); err != nil {
				return err
			}
			if !reflect.DeepEqual(active, expected) {
				return errors.New("private admin did not return the owned complete configuration")
			}
			// A child PID alone does not prove it won the admin bind race.
			c.adminOwned = true
			settings := c.launch.Settings
			host := localDialHost(settings.BindHost)
			for _, port := range []int{settings.Hostnames.HTTPPort, settings.Hostnames.HTTPSPort} {
				connection, err := (&net.Dialer{Timeout: 200 * time.Millisecond}).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
				if err != nil {
					return err
				}
				_ = connection.Close()
			}
			pem, err := os.ReadFile(filepath.Join(c.options.StorageRoot, "pki", "authorities", "local", "root.crt"))
			if err != nil {
				return err
			}
			roots := x509.NewCertPool()
			if !roots.AppendCertsFromPEM(pem) {
				return errors.New("owned Caddy root certificate is invalid")
			}
			for _, name := range names {
				dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: 300 * time.Millisecond}, Config: &tls.Config{RootCAs: roots, ServerName: name, MinVersion: tls.VersionTLS12}}
				connection, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(settings.Hostnames.HTTPSPort)))
				if err != nil {
					return fmt.Errorf("verified TLS for %s: %w", name, err)
				}
				_ = connection.Close()
			}
			return nil
		}()
		if lastErr == nil {
			return nil
		}
		select {
		case <-c.done:
			return fmt.Errorf("owned Caddy exited before readiness: %v", c.exitErr)
		case <-ctx.Done():
			return fmt.Errorf("readiness deadline: %w (last probe: %v)", ctx.Err(), lastErr)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// apply validates and loads a complete candidate, retaining the last applied
// document until verified TLS convergence. The registry observer uses this boundary.
func (c *caddyController) apply(ctx context.Context, sites []config.Site) error {
	candidate, err := GenerateCaddyConfig(c.launch.Settings, sites, c.options)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(caddyPath("candidate.json")) }()
	if err := c.validate(ctx, candidate); err != nil {
		return err
	}
	rollback := func(cause error) error {
		if _, err := caddyAdmin(ctx, c.child, http.MethodPost, "/load", c.applied); err != nil {
			return fmt.Errorf("the Caddy update failed: %v; degraded serving: rollback failed: %w", cause, err)
		}
		if err := c.waitReady(ctx, c.appliedSites, c.applied); err != nil {
			return fmt.Errorf("the Caddy update failed: %v; degraded serving: rollback readiness failed: %w", cause, err)
		}
		return fmt.Errorf("the Caddy update failed; restored previous configuration: %w", cause)
	}
	if _, err := caddyAdmin(ctx, c.child, http.MethodPost, "/load", candidate); err != nil {
		return rollback(err)
	}
	if err := c.waitReady(ctx, sites, candidate); err != nil {
		return rollback(err)
	}
	if err := config.WriteAtomic(caddyPath("config.json"), candidate); err != nil {
		return rollback(err)
	}
	c.applied, c.appliedSites = candidate, append([]config.Site{}, sites...)
	c.reconcileMDNS(sites)
	return nil
}

// reconcileMDNS tracks only accepted routes, including the Caddy-only landing.
// Keep Server.sites current for LAN-address republishing as well as this reload.
func (c *caddyController) reconcileMDNS(sites []config.Site) {
	if c.mdns == nil {
		return
	}
	publishedSites := make([]config.Site, len(sites)+1)
	copy(publishedSites, sites)
	publishedSites[len(sites)] = config.Site{Slug: "servd"}
	c.mdns.mu.Lock()
	c.mdns.sites = publishedSites
	c.mdns.mu.Unlock()
	if err := c.mdns.reconcileMDNS(publishedSites); err != nil {
		log.Printf("proxy: Caddy routes applied, but mDNS reconciliation failed: %v", err)
	}
}

// reloadRegistry observes bytes rather than mtime, including atomic replacement,
// deletion, and corrections that happen within a filesystem timestamp tick.
// Rejected bytes are remembered only to suppress repeated validation/log noise;
// applied/appliedSites remain the last verified inventory.
func (c *caddyController) reloadRegistry(ctx context.Context) {
	data, err := os.ReadFile(config.RegistryPath())
	if errors.Is(err, os.ErrNotExist) {
		data, err = nil, nil
	}
	if err != nil {
		if c.registryErr != err.Error() {
			log.Printf("proxy: Caddy registry read failed: %v", err)
			c.registryErr = err.Error()
		}
		return
	}
	c.registryErr = ""
	if c.registrySeen && bytes.Equal(data, c.registryData) {
		return
	}
	c.registrySeen, c.registryData = true, data
	var registry config.Registry
	if err := toml.Unmarshal(data, &registry); err != nil {
		log.Printf("proxy: Caddy registry update rejected, retaining last-applied routes and landing: %v", err)
		return
	}
	if reflect.DeepEqual(registry.Sites, c.appliedSites) || len(registry.Sites) == 0 && len(c.appliedSites) == 0 {
		return
	}
	if err := c.apply(ctx, registry.Sites); err != nil {
		log.Printf("proxy: Caddy registry update failed (last-applied inventory: %d site(s)): %v", len(c.appliedSites), err)
		return
	}
	log.Printf("proxy: Caddy registry update applied: %d site(s)", len(registry.Sites))
}

func (c *caddyController) shutdown() {
	if c.mdns != nil {
		c.mdns.stopMDNS()
	}
	if !state.ProcessMatches(c.child.PID, c.child.Identity) {
		select {
		case <-c.done:
		case <-time.After(time.Second):
			log.Printf("proxy: Caddy identity lost; refusing to signal a different process")
		}
		return
	}
	if !c.adminOwned {
		// Startup never proved this endpoint belongs to our child. Kill only
		// the child; do not send /stop to a service that won the bind race.
		_ = c.command.Process.Kill()
		<-c.done
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	_, err := caddyAdmin(ctx, c.child, http.MethodPost, "/stop", nil)
	cancel()
	if err != nil {
		log.Printf("proxy: owned Caddy graceful stop: %v", err)
	}
	select {
	case <-c.done:
		return
	case <-time.After(time.Second):
	}
	if state.ProcessMatches(c.child.PID, c.child.Identity) {
		_ = c.command.Process.Kill()
	}
	<-c.done
}

// RunCaddyWorker runs the production controller from its private launch snapshot.
// Background readiness is communicated only after verified TLS and state publish.
func RunCaddyWorker(path string, output io.Writer) error {
	launch, err := loadCaddyLaunch(path)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), interruptSignals()...)
	defer cancel()
	encoder := json.NewEncoder(output)
	controller, err := startCaddyController(ctx, launch, func(child state.CaddyRuntime) { _ = encoder.Encode(caddyWorkerMessage{Child: &child}) })
	if err != nil {
		_ = encoder.Encode(caddyWorkerMessage{Error: err.Error()})
		return err
	}
	process, err := currentWorkerProcess()
	if err != nil {
		controller.shutdown()
		return err
	}
	if err := recordProxyRuntime(process, launch.Settings, state.CaddyProxyRuntime(launch.Settings, controller.child)); err != nil {
		controller.shutdown()
		return err
	}
	defer func() { controller.shutdown(); clearProxyWorker(process) }()
	controller.mdns.recordPublishedMDNS(controller.mdns.publisherHostnames())
	if err := encoder.Encode(caddyWorkerMessage{Ready: true}); err != nil {
		return err
	}
	return controller.run(ctx)
}

// run keeps foreground and detached controllers on the same registry/watch and
// child-exit path. Neither mode starts a native data-plane server.
func (c *caddyController) run(ctx context.Context) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	// Catch mutations made while startup validation/certificates were pending.
	c.reloadRegistry(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-c.done:
			if c.exitErr == nil {
				return nil
			}
			return fmt.Errorf("owned Caddy exited: %w", c.exitErr)
		case <-ticker.C:
			c.reloadRegistry(ctx)
		}
	}
}

func (s *Server) publisherHostnames() []string {
	if s.publisher == nil {
		return nil
	}
	return s.publisher.Published()
}
