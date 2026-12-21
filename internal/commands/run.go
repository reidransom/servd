package commands

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/reidransom/servd/internal/app"
	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/flock"
	"github.com/reidransom/servd/internal/launcher"
	"github.com/reidransom/servd/internal/proxy"
	"github.com/reidransom/servd/internal/registration"
	"github.com/reidransom/servd/internal/state"
	"github.com/reidransom/servd/internal/supervisor"
	"github.com/spf13/cobra"
)

func newUpCmd() *cobra.Command {
	var all, ensure, wait, jsonOut, single bool
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "up [slug|path...]",
		Short: "Start one or more sites (use --all for every site)",
		Long:  "Start one or more sites by slug or registered root directory path. Slugs take precedence over directory names. Without targets, " + cwdConfigHelp + ". Use --all for every site. With --ensure, the target is a directory and defaults to the current directory.",
		Args: func(cmd *cobra.Command, args []string) error {
			if single && !jsonOut {
				return fmt.Errorf("--single requires --json")
			}
			if single && (all || len(args) > 1) {
				return fmt.Errorf("--single accepts at most one target and cannot be used with --all")
			}
			if ensure && (all || len(args) > 1) {
				return fmt.Errorf("--ensure accepts at most one directory and cannot be used with --all")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, reg, _, err := app.Load()
			if err != nil {
				return err
			}
			var sites []config.Site
			if ensure {
				var site config.Site
				site, err = ensureSite(reg, settings, args)
				if single && err != nil && site.Path != "" {
					return printSingleUp(cmd.OutOrStdout(), singleSiteInfo{Path: site.Path}, err)
				}
				sites = []config.Site{site}
			} else if single {
				site, cwd, err := singleTarget(reg, args)
				if err != nil {
					return err
				}
				if site == nil {
					return fmt.Errorf("current directory %q is not registered (use --ensure to register it)", cwd)
				}
				sites = []config.Site{*site}
			} else {
				sites, err = selectSites(reg, args, all)
			}
			if err != nil {
				return err
			}
			if all && len(sites) == 0 && !jsonOut {
				fmt.Println("No sites registered.")
				return nil
			}
			type upResult struct {
				siteInfo
				Error string `json:"error,omitempty"`
			}
			results := make([]upResult, 0, len(sites))
			failed := 0
			for _, s := range sites {
				err := startUpSite(s, settings, ensure)
				deadline := time.Now().Add(timeout)
				if err == nil && wait {
					err = supervisor.WaitReady(s, settings, timeout)
				}
				// Start may replace an occupied backend port.
				st, lerr := state.Load()
				if lerr != nil {
					return lerr
				}
				effective := proxy.EffectiveSettings(settings, st)
				if single {
					info := newSingleSiteInfo(effective, s, st)
					if err == nil && wait && info.URL == info.ProxyURL && effective.Proxy.Engine == config.CaddyEngine {
						err = proxy.WaitCaddyRoute(effective, s, st, deadline)
					}
					return printSingleUp(cmd.OutOrStdout(), info, err)
				}
				if entry, ok := st.Get(s.Slug); ok {
					s.Port = entry.Port
				}
				if jsonOut {
					r := upResult{siteInfo: newSiteInfo(effective, s, st)}
					if err != nil {
						r.Error = err.Error()
					}
					results = append(results, r)
				}
				switch {
				case err != nil:
					failed++
					if !jsonOut {
						fmt.Printf("  %-20s ERROR: %v\n", s.Slug, err)
					}
				case jsonOut:
				case wait:
					fmt.Printf("  %-20s ready on :%d — %s\n", s.Slug, s.Port, effective.SiteURL(s))
				default:
					fmt.Printf("  %-20s started on :%d — %s\n", s.Slug, s.Port, effective.SiteURL(s))
				}
			}
			if jsonOut {
				if err := printJSONTo(cmd.OutOrStdout(), results); err != nil {
					return err
				}
			}
			if failed > 0 {
				return fmt.Errorf("%d site(s) failed to start", failed)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&all, "all", false, "start every registered site")
	c.Flags().BoolVar(&ensure, "ensure", false, "register the directory if needed using .servd.toml or [servd] in project.toml")
	c.Flags().BoolVar(&wait, "wait", false, "block until each server accepts connections (exit non-zero on failure)")
	c.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "per-site readiness timeout (with --wait)")
	c.Flags().BoolVar(&jsonOut, "json", false, "emit machine-readable JSON results")
	c.Flags().BoolVar(&single, "single", false, "emit one site as a JSON object (requires --json)")
	return c
}

func printSingleUp(w io.Writer, info singleSiteInfo, startErr error) error {
	if startErr != nil {
		info.Running = false
		info.URL = ""
		info.Status = supervisor.Error.String()
		info.Error = startErr.Error()
	}
	if err := printJSONTo(w, info); err != nil {
		return err
	}
	return startErr
}

// ensureSite resolves a directory, never a slug, and only registers configured projects.
func ensureSite(reg *config.Registry, settings config.Settings, args []string) (config.Site, error) {
	target := "."
	if len(args) == 1 {
		target = args[0]
	}
	dir, err := filepath.Abs(target)
	if err != nil {
		return config.Site{}, fmt.Errorf("resolve site directory %q: %w", target, err)
	}
	existing, err := findSiteByDirectory(reg, dir)
	if err != nil {
		return config.Site{}, err
	}
	if existing == nil || len(args) == 0 {
		configured, err := launcher.HasProjectConfig(dir)
		if err != nil {
			return config.Site{Path: dir}, err
		}
		if !configured {
			return config.Site{}, fmt.Errorf("--ensure requires %q to contain .servd.toml or a [servd] table in project.toml", dir)
		}
	}
	if existing != nil {
		return *existing, nil
	}

	// A concurrent registration may have won the lock. Returning an error
	// from the callback skips the otherwise unconditional registry save.
	alreadyRegistered := errors.New("site already registered")
	var site config.Site
	err = config.MutateRegistry(func(reg *config.Registry) error {
		existing, err := findSiteByDirectory(reg, dir)
		if err != nil {
			return err
		}
		if existing != nil {
			site = *existing
			return alreadyRegistered
		}
		site, err = registration.AddSite(reg, settings, registration.AddParams{Path: dir})
		return err
	})
	if errors.Is(err, alreadyRegistered) {
		return site, nil
	}
	if err != nil {
		// The target is known even when its launch command fails validation.
		return config.Site{Path: dir}, err
	}
	return site, nil
}

func startUpSite(site config.Site, settings config.Settings, ensure bool) error {
	if !ensure {
		return supervisor.Start(site, settings)
	}
	// A server may bind its port before Start records its PID. A second
	// --ensure must wait for that record before checking for port conflicts.
	return flock.WithLock(filepath.Join(config.StateDir(), "up-"+site.Slug), func() error {
		return supervisor.Start(site, settings)
	})
}

func newDownCmd() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:   "down [slug|path...]",
		Short: "Stop one or more sites (use --all for every site)",
		Long:  "Stop one or more sites by slug or registered root directory path. Slugs take precedence over directory names. Without targets, " + cwdConfigHelp + ". Use --all for every site.",
		RunE: func(cmd *cobra.Command, args []string) error {
			_, reg, _, err := app.Load()
			if err != nil {
				return err
			}
			sites, err := selectSites(reg, args, all)
			if err != nil {
				return err
			}
			failed := 0
			for _, s := range sites {
				if err := supervisor.Stop(s.Slug); err != nil {
					failed++
					fmt.Printf("  %-20s ERROR: %v\n", s.Slug, err)
					continue
				}
				fmt.Printf("  %-20s stopped\n", s.Slug)
			}
			if failed > 0 {
				return fmt.Errorf("%d site(s) failed to stop", failed)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&all, "all", false, "stop every registered site")
	return c
}

func newRestartCmd() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:   "restart [slug|path...]",
		Short: "Restart one or more sites",
		Long:  "Restart one or more sites by slug or registered root directory path. Slugs take precedence over directory names. Without targets, " + cwdConfigHelp + ". Use --all for every site.",
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, err := config.LoadSettings()
			if err != nil {
				return err
			}
			reg, err := config.LoadRegistry()
			if err != nil {
				return err
			}
			sites, err := selectSites(reg, args, all)
			if err != nil {
				return err
			}
			failed := 0
			for _, s := range sites {
				if err := supervisor.Restart(s, settings); err != nil {
					failed++
					fmt.Printf("  %-20s ERROR: %v\n", s.Slug, err)
					continue
				}
				st, err := state.Load()
				if err != nil {
					return err
				}
				if entry, ok := st.Get(s.Slug); ok {
					s.Port = entry.Port
				}
				fmt.Printf("  %-20s restarted on :%d — %s\n", s.Slug, s.Port, proxy.EffectiveSettings(settings, st).SiteURL(s))
			}
			if failed > 0 {
				return fmt.Errorf("%d site(s) failed to restart", failed)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&all, "all", false, "restart every registered site")
	return c
}

func newLogsCmd() *cobra.Command {
	var follow bool
	c := &cobra.Command{
		Use:   "logs [slug|path]",
		Short: "Show a site's server output",
		Long:  "Show a site's server output by slug or registered root directory path. Slugs take precedence over directory names. Without a target, " + cwdConfigHelp + ".",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, reg, _, err := app.Load()
			if err != nil {
				return err
			}
			s, err := selectSite(cmd, reg, args)
			if err != nil {
				return err
			}
			path := supervisor.LogPath(s.Slug)
			f, err := os.Open(path)
			if err != nil {
				return fmt.Errorf("no logs yet for %q", s.Slug)
			}
			defer func() { _ = f.Close() }()
			if _, err := io.Copy(os.Stdout, f); err != nil {
				return err
			}
			if !follow {
				return nil
			}
			// Tail: keep reading appended bytes, reopening if the file is
			// replaced and rewinding if it is truncated in place.
			r := bufio.NewReader(f)
			for {
				line, err := r.ReadString('\n')
				if len(line) > 0 {
					fmt.Print(line)
				}
				if err == nil {
					continue
				}
				if err != io.EOF {
					return err
				}

				// Logical read offset = underlying position minus unread buffer.
				offset, serr := f.Seek(0, io.SeekCurrent)
				if serr == nil {
					offset -= int64(r.Buffered())
				}
				fi, ferr := f.Stat()
				di, derr := os.Stat(path)
				switch {
				case ferr == nil && derr == nil && !os.SameFile(fi, di):
					// Rotated: a new file lives at path; follow it from the top.
					if nf, oerr := os.Open(path); oerr == nil {
						_ = f.Close()
						f = nf
						r = bufio.NewReader(f)
					}
				case serr == nil && derr == nil && di.Size() < offset:
					// Truncated in place: rewind.
					if _, err := f.Seek(0, io.SeekStart); err != nil {
						return err
					}
					r = bufio.NewReader(f)
				}
				time.Sleep(300 * time.Millisecond)
			}
		},
	}
	c.Flags().BoolVarP(&follow, "follow", "f", false, "follow the log (like tail -f)")
	return c
}

func selectedSiteURL(cmd *cobra.Command, args []string) (string, error) {
	settings, reg, st, err := app.Load()
	if err != nil {
		return "", err
	}
	site, err := selectSite(cmd, reg, args)
	if err != nil {
		return "", err
	}
	return proxy.EffectiveSettings(settings, st).SiteURL(*site), nil
}

func newLinkCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "link [slug|path]",
		Short: "Print a site's primary URL to stdout",
		Long:  "Print a site's primary URL to stdout by slug or registered root directory path. Slugs take precedence over directory names. Without a target, " + cwdConfigHelp + ".",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			url, err := selectedSiteURL(cmd, args)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), url)
			return err
		},
	}
}

func newCopyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "copy [slug|path]",
		Short: "Copy a site's primary URL to the clipboard",
		Long:  "Copy a site's primary URL to the clipboard by slug or registered root directory path. Slugs take precedence over directory names. Without a target, " + cwdConfigHelp + ".",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			url, err := selectedSiteURL(cmd, args)
			if err != nil {
				return err
			}
			return app.WriteClipboard(cmd.OutOrStdout(), url)
		},
	}
}

func newOpenCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "open [slug|path]",
		Short: "Open a site's primary URL in the browser",
		Long:  "Open a site's primary URL in the browser by slug or registered root directory path. Slugs take precedence over directory names. Without a target, " + cwdConfigHelp + ".",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			url, err := selectedSiteURL(cmd, args)
			if err != nil {
				return err
			}
			fmt.Println(url)
			return app.OpenBrowser(url)
		},
	}
}
