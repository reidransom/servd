package commands

import (
	"fmt"
	"text/tabwriter"

	"github.com/reidransom/servd/internal/app"
	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/launcher"
	"github.com/reidransom/servd/internal/proxy"
	"github.com/reidransom/servd/internal/registration"
	"github.com/reidransom/servd/internal/supervisor"
	"github.com/spf13/cobra"
)

func newAddCmd() *cobra.Command {
	var slug, hostPrefix, cmdline string
	var port int
	var noWorktreePrefix bool
	c := &cobra.Command{
		Use:   "add <path> [-- <command>...]",
		Short: "Register a single project",
		Args: func(cmd *cobra.Command, args []string) error {
			// Exactly one <path>; anything after `--` is the launch command.
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				if dash != 1 {
					return fmt.Errorf("expected exactly one <path> before --, got %d", dash)
				}
				if len(args) == dash {
					return fmt.Errorf("no command given after --")
				}
				return nil
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				cmdline = launcher.ShellJoin(args[dash:])
			}
			settings, _, st, err := app.Load()
			if err != nil {
				return err
			}
			var site config.Site
			err = config.MutateRegistry(func(reg *config.Registry) error {
				site, err = registration.AddSite(reg, settings, registration.AddParams{
					Path: args[0], Slug: slug, HostPrefix: hostPrefix, NoWorktreePrefix: noWorktreePrefix,
					Port: port, Cmd: cmdline,
				})
				return err
			})
			if err != nil {
				return err
			}
			res, err := launcher.Resolve(site, settings)
			if err != nil {
				return err
			}
			effective := proxy.EffectiveSettings(settings, st)
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Added %s :%d\n  %s\n  %s\n  source: %s\n  command: %s\n  direct: http://127.0.0.1:%d/\n",
				site.Slug, site.Port, site.Path, effective.SiteURL(site), res.Source, res.Cmd, site.Port)
			return err
		},
	}
	c.Flags().StringVar(&slug, "slug", "", "stable CLI slug (defaults to inferred project name)")
	c.Flags().StringVar(&hostPrefix, "host-prefix", "", "hostname prefix for a linked worktree")
	c.Flags().BoolVar(&noWorktreePrefix, "no-worktree-prefix", false, "do not derive a hostname prefix from a linked worktree")
	c.Flags().IntVar(&port, "port", 0, "port (defaults to next free)")
	return c
}

func newRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rm [slug|path]",
		Short: "Remove a site from the registry (stops it first)",
		Long:  "Remove a site from the registry by slug or registered root directory path (stops it first). Slugs take precedence over directory names. Without a target, " + cwdConfigHelp + ". Project files are not deleted.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			reg, err := config.LoadRegistry()
			if err != nil {
				return err
			}
			s, err := selectSite(cmd, reg, args)
			if err != nil {
				return err
			}
			slug := s.Slug
			// Stop outside the registry lock — it can take several seconds.
			_ = supervisor.Stop(slug)
			err = config.MutateRegistry(func(reg *config.Registry) error {
				return registration.RemoveSite(reg, slug)
			})
			if err != nil {
				return err
			}
			fmt.Printf("Removed %s.\n", slug)
			return nil
		},
	}
}

func newWhichCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "which [slug|path]",
		Short: "Show the resolved launch command for a site",
		Long:  "Show the resolved launch command for a site by slug or registered root directory path. Slugs take precedence over directory names. Without a target, " + cwdConfigHelp + ".",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, reg, _, err := app.Load()
			if err != nil {
				return err
			}
			s, err := selectSite(cmd, reg, args)
			if err != nil {
				return err
			}
			res, err := launcher.Resolve(*s, settings)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "source: %s\ncommand: %s\n", res.Source, res.Cmd)
			return err
		},
	}
}

func newStatusCmd() *cobra.Command {
	var jsonOut, single bool
	c := &cobra.Command{
		Use:     "status [slug|path]",
		Aliases: []string{"ls"},
		Short:   "List sites with their port, URL, and live status",
		Long:    "Show site status by slug or registered root directory path. Slugs take precedence over directory names. Without a target, " + cwdConfigHelp + "; otherwise list all sites.",
		Args: func(cmd *cobra.Command, args []string) error {
			if single && !jsonOut {
				return fmt.Errorf("--single requires --json")
			}
			return cobra.MaximumNArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, reg, st, err := app.Load()
			if err != nil {
				return err
			}
			effective := proxy.EffectiveSettings(settings, st)
			if single {
				site, cwd, err := singleTarget(reg, args)
				if err != nil {
					return err
				}
				if site == nil {
					return printJSONTo(cmd.OutOrStdout(), singleSiteInfo{Path: cwd, Status: "unregistered"})
				}
				return printJSONTo(cmd.OutOrStdout(), newSingleSiteInfo(effective, *site, st))
			}
			args, err = defaultSiteArgs(reg, args)
			if err != nil {
				return err
			}
			sites, err := statusSites(reg, args)
			if err != nil {
				return err
			}
			if jsonOut {
				infos := make([]siteInfo, 0, len(sites))
				for _, s := range sites {
					infos = append(infos, newSiteInfo(effective, s, st))
				}
				if err := printJSONTo(cmd.OutOrStdout(), struct {
					Proxy proxyInfo  `json:"proxy"`
					Sites []siteInfo `json:"sites"`
				}{newProxyInfo(effective, st), infos}); err != nil {
					return err
				}
				if len(args) == 1 && infos[0].Status == supervisor.Error.String() {
					return fmt.Errorf("%s: %s", sites[0].Slug, infos[0].Error)
				}
				return nil
			}
			if len(sites) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "No sites registered. Run `servd add <path>`.")
				return err
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "SLUG\tPORT\tSTATUS\tUPTIME\tURL")
			var namedErr error
			for _, s := range sites {
				status := supervisor.Evaluate(s, effective, st)
				up := ""
				if d := supervisor.Uptime(s.Slug, st); d > 0 {
					up = app.FmtDuration(d)
				}
				_, _ = fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n",
					s.Slug, s.Port, status.Kind, app.Dash(up), effective.SiteURL(s))
				if len(args) == 1 && status.Kind == supervisor.Error {
					namedErr = fmt.Errorf("%s: %s", s.Slug, status.Reason)
				}
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			return namedErr
		},
	}
	c.Flags().BoolVar(&jsonOut, "json", false, "emit machine-readable JSON (proxy + sites)")
	c.Flags().BoolVar(&single, "single", false, "emit one site as a JSON object (requires --json)")
	return c
}
func statusSites(reg *config.Registry, args []string) ([]config.Site, error) {
	if len(args) == 0 {
		return reg.Sites, nil
	}
	s, err := resolveSiteTarget(reg, args[0])
	if err != nil {
		return nil, err
	}
	return []config.Site{*s}, nil
}
