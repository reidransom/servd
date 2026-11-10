// Package registration registers individual projects with stable slugs and available ports.
package registration

import (
	"fmt"
	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/hostnames"
	"github.com/reidransom/servd/internal/launcher"
	"github.com/reidransom/servd/internal/netcheck"
	"github.com/reidransom/servd/internal/state"
	"path/filepath"
	"slices"
)

// AddParams are the inputs to AddSite. Zero-value Slug, HostPrefix, Port or
// Cmd means "derive it". NoWorktreePrefix suppresses automatic prefix
// detection and cannot be combined with HostPrefix.
type AddParams struct {
	Path             string
	Slug             string
	HostPrefix       string
	NoWorktreePrefix bool
	Cmd              string
	Port             int
}

// AddSite registers one project in reg, defaulting the slug and port and
// resolving its command, applying the same dup/validation checks as the
// `servd add` CLI. The caller supplies the lock via config.MutateRegistry and
// is responsible for saving the registry. Returns the created site.
func AddSite(reg *config.Registry, settings config.Settings, in AddParams) (config.Site, error) {
	abs, err := filepath.Abs(in.Path)
	if err != nil {
		return config.Site{}, err
	}
	if reg.FindByPath(abs) != nil {
		return config.Site{}, fmt.Errorf("%s is already registered", abs)
	}
	if in.HostPrefix != "" && in.NoWorktreePrefix {
		return config.Site{}, fmt.Errorf("cannot use both host prefix and no-worktree-prefix")
	}
	slug := in.Slug
	if slug != "" {
		if err := hostnames.ValidateLabel(slug); err != nil {
			return config.Site{}, fmt.Errorf("invalid slug %q: %w (try %q)", slug, err, hostnames.SanitizeLabel(slug))
		}
	} else {
		if inferred, err := hostnames.InferProjectName(abs); err == nil {
			slug = hostnames.SanitizeLabel(inferred.Name)
		}
		if slug == "" {
			slug = hostnames.SanitizeLabel(filepath.Base(abs))
		}
		if err := hostnames.ValidateLabel(slug); err != nil {
			return config.Site{}, fmt.Errorf("cannot derive a valid slug for %s: %w", abs, err)
		}
	}
	if reg.Find(slug) != nil {
		return config.Site{}, fmt.Errorf("slug %q already in use", slug)
	}
	prefix := in.HostPrefix
	if prefix != "" {
		if err := hostnames.ValidateLabel(prefix); err != nil {
			return config.Site{}, fmt.Errorf("invalid host prefix %q: %w", prefix, err)
		}
	} else if !in.NoWorktreePrefix {
		if detected, err := hostnames.DetectWorktreePrefix(abs); err == nil {
			prefix = detected.Prefix
		}
	}
	if prefix != "" {
		if err := hostnames.ValidateLabel(prefix); err != nil {
			return config.Site{}, fmt.Errorf("invalid detected host prefix %q: %w", prefix, err)
		}
	}
	runtime, err := state.Load()
	if err != nil {
		return config.Site{}, err
	}
	reserved, err := ReservedPorts(settings, runtime)
	if err != nil {
		return config.Site{}, err
	}
	port := in.Port
	if port == 0 {
		port, err = NextFreePort(reg, settings, reserved)
		if err != nil {
			return config.Site{}, err
		}
	} else if reg.HasPort(port) {
		return config.Site{}, fmt.Errorf("port %d already assigned", port)
	}
	if reserved[port] {
		return config.Site{}, fmt.Errorf("port %d is reserved for a public proxy listener", port)
	}
	site := config.Site{Slug: slug, HostPrefix: prefix, Path: abs, Port: port, Cmd: in.Cmd}
	if _, err := settings.RouteHostnames(site); err != nil {
		return config.Site{}, fmt.Errorf("site %q: %w", site.Slug, err)
	}
	if _, err := launcher.Resolve(site, settings); err != nil {
		return config.Site{}, err
	}
	reg.Sites = append(reg.Sites, site)
	return site, nil
}

// RenameSite changes a site's slug after applying the same validation and
// uniqueness checks used when adding a site. All other site settings are
// preserved. The caller supplies the registry lock and saves the registry.
func RenameSite(reg *config.Registry, settings config.Settings, oldSlug, newSlug string) (config.Site, error) {
	site := reg.Find(oldSlug)
	if site == nil {
		return config.Site{}, fmt.Errorf("unknown site %q", oldSlug)
	}
	if oldSlug == newSlug {
		return *site, nil
	}
	if err := hostnames.ValidateLabel(newSlug); err != nil {
		return config.Site{}, fmt.Errorf("invalid slug %q: %w (try %q)", newSlug, err, hostnames.SanitizeLabel(newSlug))
	}
	if reg.Find(newSlug) != nil {
		return config.Site{}, fmt.Errorf("slug %q already in use", newSlug)
	}
	renamed := *site
	renamed.Slug = newSlug
	if _, err := settings.RouteHostnames(renamed); err != nil {
		return config.Site{}, fmt.Errorf("site %q: %w", newSlug, err)
	}
	*site = renamed
	return renamed, nil
}

// RemoveSite removes the named site from reg. The caller supplies the lock via
// config.MutateRegistry and is responsible for saving the registry.
func RemoveSite(reg *config.Registry, slug string) error {
	if reg.Find(slug) == nil {
		return fmt.Errorf("unknown site %q", slug)
	}
	reg.Sites = slices.DeleteFunc(reg.Sites, func(s config.Site) bool { return s.Slug == slug })
	return nil
}

// ReservedPorts takes one inventory of configured and live public listeners for
// a registration/start operation. Include the supplied snapshot as well: a TUI
// caller may be displaying launched settings rather than next-start settings.
func ReservedPorts(settings config.Settings, runtime *state.State) (map[int]bool, error) {
	reserved := make(map[int]bool, 6)
	add := func(settings config.Settings) {
		reserved[settings.Hostnames.HTTPPort] = true
		if settings.Proxy.Engine == config.CaddyEngine {
			reserved[settings.Hostnames.HTTPSPort] = true
		}
	}
	add(settings)
	desired, source, err := config.LoadSettingsWithSource()
	if err != nil {
		return nil, err
	}
	if source.ConfigPresent {
		add(desired)
	}
	if entry, ok := runtime.Get("__proxy"); ok && state.EntryAlive(entry) {
		if entry.Proxy == nil {
			reserved[entry.Port] = true // legacy native worker
		} else {
			reserved[entry.Proxy.HTTPPort] = true
			if entry.Proxy.Engine == config.CaddyEngine {
				reserved[entry.Proxy.HTTPSPort] = true
			}
		}
	}
	return reserved, nil
}

// NextFreePort returns the lowest unassigned, unbound backend port, excluding
// the public listener inventory computed once by the calling operation.
func NextFreePort(reg *config.Registry, settings config.Settings, reserved map[int]bool) (int, error) {
	if settings.PortRangeStart < 1 || settings.PortRangeStart > 65535 {
		return 0, fmt.Errorf("port_range_start must be between 1 and 65535")
	}
	for p := settings.PortRangeStart; p <= 65535; p++ {
		if !reg.HasPort(p) && !reserved[p] && netcheck.PortFree(settings.BindHost, p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free backend port in range %d–65535", settings.PortRangeStart)
}
