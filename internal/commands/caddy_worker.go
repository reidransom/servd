package commands

import (
	"github.com/reidransom/servd/internal/proxy"
	"github.com/spf13/cobra"
)

func newCaddyWorkerCmd() *cobra.Command {
	var runtime string
	command := &cobra.Command{
		Use: "__caddy-worker", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return proxy.ServeCaddyWorker(runtime, cmd.OutOrStdout())
		},
	}
	command.Flags().StringVar(&runtime, "runtime", "", "private immutable launch snapshot")
	_ = command.MarkFlagRequired("runtime")
	return command
}
