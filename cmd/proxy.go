// Package cmd exposes the proxy server as a reusable cobra command, so the
// proxy module carries its own CLI surface: the aggregated auth-cli mounts
// it, and a standalone binary can do the same.
package cmd

import (
	"context"
	"fmt"
	"os/signal"
	"syscall"

	gosdkcmd "github.com/bizshuk/gosdk/v2/cmd"
	gosdkconfig "github.com/bizshuk/gosdk/v2/config"
	pxconfig "github.com/bizshuk/proxy/config"
	"github.com/bizshuk/proxy/config/example"
	"github.com/bizshuk/proxy/handlers"
	"github.com/spf13/cobra"
)

const DEFAULT_PORT = 8317

var (
	port = DEFAULT_PORT

	// ProxyCmd starts the proxy server. Settings come from pxconfig.LoadConfig
	// (gosdk layered viper under the proxy namespace).
	ProxyCmd = &cobra.Command{
		Use:   "proxy",
		Short: "Start the proxy server",
		// 子命令 (config default/show) 也需要 app config dir, 所以在 root 先初始化.
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			gosdkconfig.Default(gosdkconfig.WithAppName(pxconfig.APP_NAME), gosdkconfig.WithDefaultValue(string(example.Settings)))
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := pxconfig.LoadConfig()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			cfg.Server.Port = port

			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			server, err := handlers.New(cfg)
			if err != nil {
				return fmt.Errorf("create proxy server: %w", err)
			}
			return server.Run(ctx)
		},
	}
)

func init() {
	ProxyCmd.PersistentFlags().IntVar(&port, "port", DEFAULT_PORT, "Server port")
	// gosdk 提供的現成 config 子命令,顯示/修改分層設定 (settings.local.json)。
	ProxyCmd.AddCommand(gosdkcmd.ConfigCmd)
}
