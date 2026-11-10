// Package proxy is an exact-host routing reverse proxy.
//
// Requests are routed only when their normalized full Host header matches a
// hostname generated from the site's stored hostname identity. The registry is
// reloaded whenever sites.toml changes, so newly added sites route without a
// restart. Unknown or bare hosts get a landing page listing every site.
//
// The Host header sent to the backend is rewritten to the backend's own
// address by default, so dev servers with host allowlists (Vite 5+, Next,
// Rails host authorization) accept proxied requests. Sites that need the
// original Host can set preserve_host = true. X-Forwarded-Host/Proto/For are
// always set from the inbound request.
//
// httputil.ReverseProxy transparently handles HTTP/1.1 Upgrade (websockets),
// which jigyll live-reload and Vite/Next HMR depend on.
package proxy

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/mdns"
	"github.com/skip2/go-qrcode"
)

// Server is a running proxy instance.
type Server struct {
	settings config.Settings

	mu           sync.RWMutex
	routes       map[string]*httputil.ReverseProxy // normalized FQDN -> backend proxy
	sites        []config.Site                     // for the landing page (sorted by slug)
	regMtime     time.Time
	lastErrMtime time.Time // mtime of the last sites.toml version we logged a reload error for
	publisher    *mdns.Publisher
	mdnsContext  context.Context
	lanIP        string
}

// New builds a proxy server and loads the initial routing table.
func New(settings config.Settings) *Server {
	settings.Hostnames.TLDsFallback = slices.Clone(settings.Hostnames.TLDsFallback)
	s := &Server{settings: settings, routes: map[string]*httputil.ReverseProxy{}}
	s.reload()
	return s
}

// ListenAndServe starts the proxy on the active HTTP listener port.
func (s *Server) ListenAndServe() error {
	if err := s.settings.Validate(); err != nil {
		return err
	}
	addr := net.JoinHostPort(s.settings.BindHost, strconv.Itoa(s.settings.Hostnames.HTTPPort))
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return s.Serve(listener)
}

// Serve starts the proxy on a listener acquired by the caller.
func (s *Server) Serve(listener net.Listener) error {
	return s.serve(listener, nil)
}

func (s *Server) serve(listener net.Listener, ready func()) error {
	if err := s.settings.Validate(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), interruptSignals()...)
	defer stop()

	go s.watchRegistry(ctx)
	if err := s.startMDNS(ctx); err != nil {
		return err
	}
	defer s.stopMDNS()

	srv := &http.Server{Handler: s}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if ready != nil {
		ready()
	}
	err := srv.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// buildProxy creates the reverse proxy for one site.
func buildProxy(settings config.Settings, site config.Site) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort(settings.BindHost, strconv.Itoa(site.Port))}
	slug, port, preserve := site.Slug, site.Port, site.PreserveHost
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetXForwarded()
			pr.SetURL(target) // also rewrites Out.Host to the backend address
			if preserve {
				pr.Out.Host = pr.In.Host
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprintf(w, "servd: %q is registered but not responding on port %d.\n", slug, port)
			_, _ = fmt.Fprintf(w, "Start it with: servd up %s\n\n(%v)\n", slug, err)
		},
	}
}

// buildRouteTable creates one backend proxy per site and assigns it to every
// exact primary and optional fallback hostname generated for that site.
func buildRouteTable(settings config.Settings, sites []config.Site) (map[string]*httputil.ReverseProxy, error) {
	routes := make(map[string]*httputil.ReverseProxy)
	owners := make(map[string]string)
	for _, site := range sites {
		backend := buildProxy(settings, site)
		hosts, err := settings.RouteHostnames(site)
		if err != nil {
			return nil, fmt.Errorf("site %q: %w", site.Slug, err)
		}
		seen := make(map[string]struct{}, len(hosts))
		for _, host := range hosts {
			key := normalizeRequestHostname(host)
			if key == "" {
				return nil, fmt.Errorf("site %q generated invalid hostname %q", site.Slug, host)
			}
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			if owner, exists := owners[key]; exists {
				return nil, fmt.Errorf("hostname collision for %q between sites %q and %q", key, owner, site.Slug)
			}
			owners[key] = site.Slug
			routes[key] = backend
		}
	}
	return routes, nil
}

// reload re-reads the registry if sites.toml changed since last load.
func (s *Server) reload() {
	fi, err := os.Stat(config.RegistryPath())
	if err == nil {
		s.mu.RLock()
		unchanged := fi.ModTime().Equal(s.regMtime)
		s.mu.RUnlock()
		if unchanged {
			return
		}
	}
	reg, err := config.LoadRegistry()
	if err != nil {
		// Keep serving stale routes, but say so — once per broken file version.
		s.mu.Lock()
		if fi == nil || !fi.ModTime().Equal(s.lastErrMtime) {
			log.Printf("proxy: reload of %s failed, keeping %d stale route(s): %v",
				config.RegistryPath(), len(s.routes), err)
			if fi != nil {
				s.lastErrMtime = fi.ModTime()
			}
		}
		s.mu.Unlock()
		return
	}
	routes, err := buildRouteTable(s.settings, reg.Sites)
	if err != nil {
		s.mu.Lock()
		if fi == nil || !fi.ModTime().Equal(s.lastErrMtime) {
			log.Printf("proxy: reload of %s failed, keeping %d stale route(s): %v",
				config.RegistryPath(), len(s.routes), err)
			if fi != nil {
				s.lastErrMtime = fi.ModTime()
			}
		}
		s.mu.Unlock()
		return
	}
	sites := append([]config.Site(nil), reg.Sites...)
	sort.Slice(sites, func(i, j int) bool { return sites[i].Slug < sites[j].Slug })

	s.mu.Lock()
	s.routes = routes
	s.sites = sites
	if fi != nil {
		s.regMtime = fi.ModTime()
	}
	s.mu.Unlock()
	if err := s.reconcileMDNS(sites); err != nil {
		log.Printf("proxy: reconcile mDNS publishers: %v", err)
	}
}

// normalizeRequestHostname turns an inbound Host header into a route-table
// key. It accepts a host with an optional valid port, folds case, and removes
// one terminal root-label dot. It intentionally has no suffix fallback.
func normalizeRequestHostname(host string) string {
	if h, port, err := net.SplitHostPort(host); err == nil {
		if _, err := strconv.Atoi(port); err != nil {
			return ""
		}
		host = h
	} else if strings.Contains(host, ":") {
		return ""
	}
	host = strings.ToLower(host)
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return ""
	}
	return host
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := normalizeRequestHostname(r.Host)
	if host == "" {
		s.landing(w, r)
		return
	}
	s.mu.RLock()
	rp, ok := s.routes[host]
	s.mu.RUnlock()
	if !ok {
		s.landing(w, r)
		return
	}
	rp.ServeHTTP(w, r)
}

// landing renders an index of all sites with clickable primary-hostname links.
func (s *Server) landing(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	sites := s.sites
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>servd</title>`)
	b.WriteString(`<style>body{font:16px/1.5 system-ui,sans-serif;max-width:640px;margin:3rem auto;padding:0 1rem;color:#222}`)
	b.WriteString(`h1{font-size:1.4rem}a{color:#0a58ca;text-decoration:none}a:hover{text-decoration:underline}`)
	b.WriteString(`ul{padding-left:1.25rem}li{margin:.8rem 0;overflow-wrap:anywhere}.port{color:#888;font-size:.85em}`)
	b.WriteString(`details{display:inline-block;vertical-align:top}details[open]{display:block}summary{cursor:pointer;color:#0a58ca}`)
	b.WriteString(`.qr-image{display:block;max-width:100%;height:auto;image-rendering:pixelated;margin:.75rem 0;background:#fff}`)
	b.WriteString(`.qr-url{display:block}.qr-notice{font-size:.85em;color:#555;max-width:32rem}</style></head><body>`)
	b.WriteString(`<h1>servd &mdash; local sites</h1>`)
	if len(sites) == 0 {
		b.WriteString(`<p>No sites registered yet. Run <code>servd add /path/to/project</code>.</p>`)
	} else {
		b.WriteString("<ul>")
		for _, site := range sites {
			u := s.settings.SiteURL(site)
			b.WriteString("<li><a href=\"" + html.EscapeString(u) + "\">" + html.EscapeString(site.Slug) + "</a> ")
			fmt.Fprintf(&b, `<span class="port">:%d</span> `, site.Port)
			b.WriteString(`<details><summary>QR code</summary>`)
			qr, err := qrcode.New(u, qrcode.Medium)
			var png []byte
			if err == nil {
				// An integer module scale retains the default four-module quiet zone.
				// Even the largest QR version is bounded to 740 pixels per side.
				png, err = qr.PNG(-4)
			}
			if err != nil {
				b.WriteString(`<p>QR code unavailable for this URL.</p>`)
			} else {
				b.WriteString(`<img class="qr-image" src="data:image/png;base64,`)
				b.WriteString(base64.StdEncoding.EncodeToString(png))
				b.WriteString(`" alt="QR code for ` + html.EscapeString(u) + `">`)
			}
			b.WriteString(`<a class="qr-url" href="` + html.EscapeString(u) + `">` + html.EscapeString(u) + `</a>`)
			b.WriteString(`<p class="qr-notice">The scanning device needs network and DNS access to this address. Localhost and loopback addresses refer to the scanning device itself.</p></details>`)
			b.WriteString("</li>")
		}
		b.WriteString("</ul>")
	}
	b.WriteString("</body></html>")
	_, _ = w.Write([]byte(b.String()))
}
