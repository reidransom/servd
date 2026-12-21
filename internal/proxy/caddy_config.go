package proxy

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"sort"
	"strconv"

	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/hostnames"
)

// CaddyConfigOptions supplies normalized controller-owned endpoints, not public
// user settings. HTTPPort and BindHost come from the immutable settings snapshot.
// The controller must validate the returned document with its resolved Caddy
// executable before starting or loading it.
type CaddyConfigOptions struct {
	HTTPSPort    int
	AdminAddress string // numeric IPv4 loopback, independent high port
	StorageRoot  string // absolute path to this instance's persistent Caddy data
}

// GenerateCaddyConfig builds a complete native Caddy JSON document. It performs
// no IO and starts no listeners: Caddy serves both apps and the generated landing
// directly. Invalid candidates must never replace a working configuration.
func GenerateCaddyConfig(settings config.Settings, sites []config.Site, options CaddyConfigOptions) ([]byte, error) {
	if err := validateCaddyEndpoints(settings, options); err != nil {
		return nil, err
	}
	if err := hostnames.ValidateTLD(settings.Hostnames.TLD); err != nil {
		return nil, fmt.Errorf("hostnames.tlds: %w", err)
	}
	for i, suffix := range settings.Hostnames.TLDsFallback {
		if err := hostnames.ValidateTLD(suffix); err != nil {
			return nil, fmt.Errorf("hostnames.tlds_fallback[%d]: %w", i, err)
		}
	}
	landingHost, err := settings.PrimaryHostname(config.Site{Slug: "servd"})
	if err != nil {
		return nil, fmt.Errorf("landing hostname: %w", err)
	}

	// Match native landing ordering without mutating the caller's registry.
	sites = slices.Clone(sites)
	sort.Slice(sites, func(i, j int) bool { return sites[i].Slug < sites[j].Slug })
	owners := map[string]string{landingHost: "servd landing page"}
	_, adminPortText, _ := net.SplitHostPort(options.AdminAddress)
	adminPort, _ := strconv.Atoi(adminPortText)
	var names []string
	var routes []caddyObject
	for _, site := range sites {
		if site.Port < 1 || site.Port > 65535 {
			return nil, fmt.Errorf("site %q: backend port must be between 1 and 65535", site.Slug)
		}
		if site.Port == settings.Hostnames.HTTPPort || site.Port == options.HTTPSPort || site.Port == adminPort {
			return nil, fmt.Errorf("site %q: backend port %d conflicts with a Caddy listener", site.Slug, site.Port)
		}
		hosts, err := settings.RouteHostnames(site)
		if err != nil {
			return nil, fmt.Errorf("site %q: %w", site.Slug, err)
		}
		ownerName := fmt.Sprintf("site %q", site.Slug)
		for _, host := range hosts {
			if owner, exists := owners[host]; exists {
				return nil, fmt.Errorf("hostname collision for %q between %s and site %q", host, owner, site.Slug)
			}
			owners[host] = ownerName
			names = append(names, host)
		}
		backend := net.JoinHostPort(settings.BindHost, strconv.Itoa(site.Port))
		hostHeader := backend
		if site.PreserveHost {
			hostHeader = "{http.request.hostport}"
		}
		routes = append(routes, caddyHostRoute(hosts, caddyObject{
			"handler":   "reverse_proxy",
			"upstreams": []caddyObject{{"dial": backend}},
			"transport": caddyObject{"protocol": "http"},
			"headers": caddyObject{"request": caddyObject{"set": map[string][]string{
				"Host":              {hostHeader},
				"X-Forwarded-Host":  {"{http.request.hostport}"},
				"X-Forwarded-Proto": {"https"},
			}}},
		}, true))
	}
	names = append(names, landingHost)
	landing := renderLanding(sites, func(site config.Site) string {
		host, _ := settings.PrimaryHostname(site) // validated by RouteHostnames above
		return hostnames.FormatURL(host, options.HTTPSPort, true) + "/"
	})
	routes = append(routes, caddyHostRoute([]string{landingHost}, caddyObject{
		"handler": "static_response", "status_code": 200, "body": landing,
		"headers": map[string][]string{"Content-Type": {"text/html; charset=utf-8"}},
	}, true), caddyNotFoundRoute())
	location := "https://{http.request.host}"
	if options.HTTPSPort != 443 {
		location += ":" + strconv.Itoa(options.HTTPSPort)
	}
	location += "{http.request.uri}"
	redirect := caddyHostRoute(names, caddyObject{
		"handler": "static_response", "status_code": 308,
		"headers": map[string][]string{"Location": {location}},
	}, false)
	return json.Marshal(caddyObject{
		"admin": caddyObject{
			"listen": options.AdminAddress, "enforce_origin": true,
			"origins": []string{options.AdminAddress}, "config": caddyObject{"persist": false},
		},
		"storage": caddyObject{"module": "file_system", "root": options.StorageRoot},
		"apps": caddyObject{
			"pki": caddyObject{"certificate_authorities": caddyObject{"local": caddyObject{"install_trust": false}}},
			"tls": caddyObject{
				"certificates": caddyObject{"automate": names},
				"automation": caddyObject{"policies": []caddyObject{{
					"subjects": names, "issuers": []caddyObject{{"module": "internal", "ca": "local"}},
				}}},
			},
			"http": caddyObject{"servers": caddyObject{
				"https": caddyObject{
					"listen":                  []string{net.JoinHostPort(settings.BindHost, strconv.Itoa(options.HTTPSPort))},
					"automatic_https":         caddyObject{"disable": true},
					"tls_connection_policies": []caddyObject{{}},
					"routes":                  routes,
				},
				"http": caddyObject{
					"listen":          []string{net.JoinHostPort(settings.BindHost, strconv.Itoa(settings.Hostnames.HTTPPort))},
					"automatic_https": caddyObject{"disable": true},
					"routes":          []caddyObject{redirect, caddyNotFoundRoute()},
				},
			}},
		},
	})
}

// caddyObject represents native module JSON without a Caddy Go dependency.
type caddyObject map[string]any

func caddyHostRoute(hosts []string, handler caddyObject, requireTLSHost bool) caddyObject {
	// A DNS root dot is another spelling of the same exact identity, not a
	// subdomain alias. Caddy's host matcher does not strip it as native does.
	matches := make([]string, 0, 2*len(hosts))
	for _, host := range hosts {
		matches = append(matches, host, host+".")
	}
	match := caddyObject{"host": matches}
	if requireTLSHost {
		// Reject domain fronting without turning unknown HTTPS Hosts into a
		// different response than the explicit 404 catch-all.
		sni := "{http.request.tls.server_name}.lowerAscii()"
		host := "{http.request.host}.lowerAscii()"
		match["expression"] = fmt.Sprintf("(%s == %s || %s + '.' == %s || %s == %s + '.')", sni, host, sni, host, sni, host)
	}
	return caddyObject{
		"match":  []caddyObject{match},
		"handle": []caddyObject{handler}, "terminal": true,
	}
}

func caddyNotFoundRoute() caddyObject {
	return caddyObject{"handle": []caddyObject{{"handler": "static_response", "status_code": 404}}, "terminal": true}
}

func validateCaddyEndpoints(settings config.Settings, options CaddyConfigOptions) error {
	httpPort := settings.Hostnames.HTTPPort
	if httpPort < 1 || httpPort > 65535 || options.HTTPSPort < 1 || options.HTTPSPort > 65535 {
		return fmt.Errorf("the Caddy HTTP and HTTPS ports must be between 1 and 65535")
	}
	if httpPort == options.HTTPSPort {
		return fmt.Errorf("the Caddy HTTP and HTTPS ports must be distinct")
	}
	if settings.BindHost != "" {
		if _, err := netip.ParseAddr(settings.BindHost); err != nil {
			if err := hostnames.ValidateTLD(settings.BindHost); err != nil {
				return fmt.Errorf("invalid Caddy bind host %q: %w", settings.BindHost, err)
			}
		}
	}
	host, port, err := net.SplitHostPort(options.AdminAddress)
	adminPort, portErr := strconv.Atoi(port)
	if err != nil || host != "127.0.0.1" || portErr != nil || adminPort < 1024 || adminPort > 65535 || strconv.Itoa(adminPort) != port {
		return fmt.Errorf("the Caddy admin address must be numeric 127.0.0.1 with a high port")
	}
	if adminPort == httpPort || adminPort == options.HTTPSPort {
		return fmt.Errorf("the Caddy admin port must be distinct from public listener ports")
	}
	if !filepath.IsAbs(options.StorageRoot) {
		return fmt.Errorf("the Caddy storage root must be an absolute persistent data path")
	}
	return nil
}
