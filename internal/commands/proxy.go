package commands

import (
	"fmt"
	"reflect"

	"github.com/reidransom/servd/internal/app"
	"github.com/reidransom/servd/internal/config"
	"github.com/reidransom/servd/internal/mdns"
	"github.com/reidransom/servd/internal/proxy"
	"github.com/reidransom/servd/internal/state"
	"github.com/spf13/cobra"
)

func newProxyCmd() *cobra.Command {
	var enableMDNS bool
	c := &cobra.Command{
		Use:   "proxy",
		Short: "Run the selected hostname router (foreground)",
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, _, _, err := app.Load()
			if err != nil {
				return err
			}
			settings, err = withMDNS(settings, enableMDNS)
			if err != nil {
				return err
			}
			if err := requireMDNSSupport(settings); err != nil {
				return err
			}
			return proxy.ServeForeground(settings, func(active config.Settings) {
				fmt.Printf("servd proxy listening (%s) on %s:%d — sites at %s\n",
					active.Proxy.Engine, active.BindHost, active.PublicPort(), active.PrimaryURLPattern())
				for _, fallback := range active.FallbackURLPatterns() {
					fmt.Printf("Fallback URL: %s\n", fallback)
				}
			})
		},
	}
	c.PersistentFlags().BoolVar(&enableMDNS, "enable-mdns", false, "publish .local hostnames on the LAN with mDNS")
	c.AddCommand(newProxyUpCmd(&enableMDNS), newProxyDownCmd(), newProxyStatusCmd(&enableMDNS))
	return c
}

func newProxyUpCmd(enableMDNS *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "Start the reverse proxy in the background",
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, registry, st, err := app.Load()
			if err != nil {
				return err
			}
			settings, err = withMDNS(settings, *enableMDNS)
			if err != nil {
				return err
			}
			if err := requireMDNSSupport(settings); err != nil {
				return err
			}
			if running, pid := proxy.Running(st); running {
				printAlreadyRunningProxy(settings, proxy.EffectiveSettings(settings, st), pid)
				return nil
			}
			if err := syncHostsForProxy(settings, registry); err != nil {
				return err
			}
			result, err := proxy.StartBackground(settings)
			if err != nil {
				return err
			}
			if result.AlreadyRunning {
				st, err := state.Load()
				if err != nil {
					return err
				}
				running, pid := proxy.Running(st)
				if !running {
					return fmt.Errorf("proxy exited after concurrent startup")
				}
				printAlreadyRunningProxy(settings, proxy.EffectiveSettings(settings, st), pid)
				return nil
			}
			if settings.Proxy.Engine == config.NativeEngine {
				settings.Hostnames.HTTPPort = result.Port
			}
			if result.UsedFallback {
				fmt.Printf("Could not acquire port 80: %v\n", result.PreferredErr)
				fmt.Println("Falling back to 127.0.0.1:8080.")
			}
			if settings.Proxy.Engine == config.CaddyEngine {
				fmt.Printf("Proxy started (caddy HTTPS) on :%d — sites at %s\n", result.Port, settings.PrimaryURLPattern())
			} else {
				fmt.Printf("Proxy started on :%d — sites at %s\n", result.Port, settings.PrimaryURLPattern())
			}
			for _, fallback := range settings.FallbackURLPatterns() {
				fmt.Printf("Fallback URL: %s\n", fallback)
			}
			return nil
		},
	}
}

func newProxyDownCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "Stop the background reverse proxy",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := proxy.StopBackground(); err != nil {
				return err
			}
			fmt.Println("Proxy stopped.")
			return nil
		},
	}
}

func newProxyStatusCmd(enableMDNS *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether the reverse proxy is running",
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, _, st, err := app.Load()
			if err != nil {
				return err
			}
			settings, err = withMDNS(settings, *enableMDNS)
			if err != nil {
				return err
			}
			effective := proxy.EffectiveSettings(settings, st)
			running, pid := proxy.Running(st)
			switch {
			case running && proxy.Accepting(effective):
				fmt.Printf("running (%s, pid %d) on :%d — %s\n", effective.Proxy.Engine, pid, effective.PublicPort(), effective.LandingURL())
			case running:
				fmt.Printf("running (%s, pid %d), public listeners not accepting on :%d — %s\n", effective.Proxy.Engine, pid, effective.PublicPort(), effective.LandingURL())
			default:
				fmt.Printf("stopped — next start (%s): %s\n", effective.Proxy.Engine, effective.LandingURL())
			}
			if effective.Hostnames.EnableMDNS {
				if supported, hint := mdns.Supported(); supported {
					published := 0
					if entry, exists := st.Get(proxy.Slug); exists {
						published = len(entry.PublishedMDNS)
					}
					fmt.Printf("mDNS: supported, %d hostname(s) published\n", published)
				} else {
					fmt.Printf("mDNS: unavailable: %s\n", hint)
				}
			}
			return nil
		},
	}
}

func printAlreadyRunningProxy(desired, active config.Settings, pid int) {
	fmt.Printf("Proxy already running (%s, pid %d) on :%d.\n", active.Proxy.Engine, pid, active.PublicPort())
	if desired.Proxy != active.Proxy || desired.BindHost != active.BindHost || !reflect.DeepEqual(desired.Hostnames, active.Hostnames) {
		fmt.Println("Desired settings differ; use servd proxy down, then servd proxy up to apply them. App backends are not restarted.")
	}
}

func withMDNS(settings config.Settings, enabled bool) (config.Settings, error) {
	if enabled {
		settings.EnableMDNS()
	}
	return settings, nil
}

func requireMDNSSupport(settings config.Settings) error {
	if !settings.Hostnames.EnableMDNS {
		return nil
	}
	if supported, hint := mdns.Supported(); !supported {
		return fmt.Errorf("mDNS publishing is unavailable: %s", hint)
	}
	return nil
}
