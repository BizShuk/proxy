package proxy

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"github.com/bizshuk/agentsdk/provider/usagemetric"
	"os"
	"path/filepath"
	"strings"

	"github.com/bizshuk/proxy/config/example"

	gosdkconfig "github.com/bizshuk/gosdk/config"
	"github.com/bizshuk/proxy/svc/upstream"
	"github.com/spf13/viper"
)

// APP_NAME is the gosdk config namespace the proxy loads settings from
// (~/.config/agentSDK). The auth CLI defaults to the "agentsdk" namespace;
// use auth_dir to point both at the same credential directory.
const APP_NAME = "agentSDK"

// Config is the fully-resolved runtime configuration, loaded through gosdk's
// layered viper loader (settings.json + settings.local.json for snake_case
// settings, .env for SCREAMING_SNAKE credentials such as API_KEYS, a
// comma-separated list). Field keys mirror the settings.json layout via
// mapstructure tags.
type Config struct {
	Server    ServerConfig           `mapstructure:"server"`
	AuthDir   string                 `mapstructure:"auth_dir"`
	APIKeys   []string               `mapstructure:"api_keys"`
	BodyLimit int                    `mapstructure:"body_limit_mb"`
	Timeouts  upstream.TimeoutConfig `mapstructure:"timeouts"`
	Realtime  RealtimeConfig         `mapstructure:"realtime"`
	Stats     StatsConfig            `mapstructure:"stats"`
	Cloaking  map[string]any         `mapstructure:"cloaking"`
}

type ServerConfig struct {
	Host string `mapstructure:"host"`
	Port int    `mapstructure:"port"`
}

type StatsConfig struct {
	Enabled bool `mapstructure:"enabled"`
}

// RealtimeConfig controls the OpenAI Realtime transport without adding it to
// the pairwise request/response format matrix.
type RealtimeConfig struct {
	Enabled           bool  `mapstructure:"enabled"`
	MaxConnections    int   `mapstructure:"max_connections"`
	MaxHandshakeBytes int64 `mapstructure:"max_handshake_bytes"`
}

// LoadConfig runs gosdk's config.Default (which merges settings.json →
// settings.local.json into the global viper, plus APP_* env override for
// keys whose flat form is a valid env name) and unmarshals the result
// into a typed Config. Defaults come from config/example/settings.example.json
// (the WithDefaultValue layer); API_KEYS has none, so a first run mints one.
func LoadConfig() (*Config, error) {
	gosdkconfig.Default(gosdkconfig.WithAppName(APP_NAME), gosdkconfig.WithDefaultValue(string(example.Settings)))
	// 每次 agentSDK chat 呼叫的 token 與費用都送到 VictoriaMetrics (llm_tokens / llm_cost_usd).
	usagemetric.Install("proxy", viper.GetString("metric_url"))

	cfg := &Config{}
	if err := viper.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}

	cfg.AuthDir = resolveAuthDir(cfg.AuthDir)
	if err := cfg.ensureAPIKey(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ensureAPIKey mirrors the TS behaviour: if no API_KEYS are configured, mint
// an in-memory one so a first run is usable; it is never written back.
func (c *Config) ensureAPIKey() error {
	if len(c.APIKeys) > 0 {
		return nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Errorf("generate api key: %w", err)
	}
	c.APIKeys = []string{"sk-" + hex.EncodeToString(buf)}
	return nil
}

func resolveAuthDir(dir string) string {
	if dir == "" {
		return filepath.Join(gosdkconfig.GetAppDataDir(), "auth")
	}
	if strings.HasPrefix(dir, "~") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(dir, "~"))
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}

// APIKeySet returns the configured keys as a lookup set for O(1) auth checks.
func (c *Config) APIKeySet() map[string]struct{} {
	set := make(map[string]struct{}, len(c.APIKeys))
	for _, k := range c.APIKeys {
		set[k] = struct{}{}
	}
	return set
}
