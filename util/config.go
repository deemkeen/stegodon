package util

import (
	_ "embed"
	"fmt"
	"gopkg.in/yaml.v3"
	"log/slog"
	"os"
	"strconv"
)

const Name = "stegodon"
const ConfigFileName = "config.yaml"

//go:embed config_default.yaml
var embeddedConfig []byte

type AppConfig struct {
	Conf struct {
		Host            string
		SshPort         int    `yaml:"sshPort"`
		HttpPort        int    `yaml:"httpPort"`
		SslDomain       string `yaml:"sslDomain"`
		WithAp          bool   `yaml:"withAp"`
		Single          bool   `yaml:"single"`
		Closed          bool   `yaml:"closed"`
		NodeDescription string `yaml:"nodeDescription"`
		WithJournald    bool   `yaml:"withJournald"`
		WithPprof       bool   `yaml:"withPprof"`
		MaxChars        int    `yaml:"maxChars"`
		ShowGlobal      bool   `yaml:"showGlobal"`
		SshOnly         bool   `yaml:"sshOnly"`
		ShowTos         bool   `yaml:"showTos"`
		IdleTimeout     int    `yaml:"idleTimeout"`
		// TrustedProxies lists reverse proxy IPs/CIDRs (comma-separated) whose
		// X-Forwarded-For / X-Real-IP headers are trusted for the client IP.
		// Empty means: trust no proxy and use the TCP peer address.
		TrustedProxies string `yaml:"trustedProxies"`
		// AllowPrivateNetworks disables the SSRF guard for outbound requests
		// (development only, e.g. instances on the same LAN).
		AllowPrivateNetworks bool   `yaml:"allowPrivateNetworks"`
		LogFormat            string `yaml:"logFormat"` // text (default) or json
		LogLevel             string `yaml:"logLevel"`  // debug, info (default), warn, error
		// RelayRetentionDays: relay posts nobody here interacted with are removed
		// after this many days (0 = keep forever).
		RelayRetentionDays int `yaml:"relayRetentionDays"`
		// ActivityRetentionDays: processed log activities (Delete, Undo, Update,
		// Like, ...) are removed after this many days (0 = keep forever).
		ActivityRetentionDays int `yaml:"activityRetentionDays"`
	}
}

// Retention defaults, used when neither the config file nor the environment
// sets a value.
const (
	DefaultRelayRetentionDays    = 30
	DefaultActivityRetentionDays = 7
)

func ReadConf() (*AppConfig, error) {

	c := &AppConfig{}
	// Defaults for settings that existing config files do not contain yet
	// (yaml.Unmarshal only overwrites keys that are present).
	c.Conf.RelayRetentionDays = DefaultRelayRetentionDays
	c.Conf.ActivityRetentionDays = DefaultActivityRetentionDays

	// Try to resolve config file path (local first, then user dir)
	configPath := ResolveFilePath(ConfigFileName)

	var buf []byte
	var err error

	// Try to read from resolved path
	buf, err = os.ReadFile(configPath)
	if err != nil {
		// If file doesn't exist, use embedded config and create user config file
		slog.Info("Config file not found, using embedded defaults", "path", configPath)
		buf = embeddedConfig

		// Try to write default config to user config directory
		configDir, dirErr := GetConfigDir()
		if dirErr == nil {
			userConfigPath := configDir + "/" + ConfigFileName
			writeErr := os.WriteFile(userConfigPath, embeddedConfig, 0600)
			if writeErr != nil {
				slog.Warn("Could not write default config", "path", userConfigPath, "error", writeErr)
			} else {
				slog.Info("Created default config file", "path", userConfigPath)
			}
		}
	}

	err = yaml.Unmarshal(buf, c)
	if err != nil {
		return nil, fmt.Errorf("in config file: %w", err)
	}

	envHost := os.Getenv("STEGODON_HOST")
	envSshPort := os.Getenv("STEGODON_SSHPORT")
	envHttpPort := os.Getenv("STEGODON_HTTPPORT")
	envSslDomain := os.Getenv("STEGODON_SSLDOMAIN")
	envWithAp := os.Getenv("STEGODON_WITH_AP")
	envSingle := os.Getenv("STEGODON_SINGLE")
	envClosed := os.Getenv("STEGODON_CLOSED")
	envNodeDescription := os.Getenv("STEGODON_NODE_DESCRIPTION")
	envWithJournald := os.Getenv("STEGODON_WITH_JOURNALD")
	envWithPprof := os.Getenv("STEGODON_WITH_PPROF")
	envMaxChars := os.Getenv("STEGODON_MAX_CHARS")
	envShowGlobal := os.Getenv("STEGODON_SHOW_GLOBAL")
	envSshOnly := os.Getenv("STEGODON_SSH_ONLY")
	envShowTos := os.Getenv("STEGODON_SHOW_TOS")
	envIdleTimeout := os.Getenv("STEGODON_IDLE_TIMEOUT")
	envTrustedProxies, hasTrustedProxies := os.LookupEnv("STEGODON_TRUSTED_PROXIES")
	envAllowPrivate := os.Getenv("STEGODON_ALLOW_PRIVATE_NETWORKS")
	envLogFormat := os.Getenv("STEGODON_LOG_FORMAT")
	envLogLevel := os.Getenv("STEGODON_LOG_LEVEL")
	envRelayRetention := os.Getenv("STEGODON_RELAY_RETENTION_DAYS")
	envActivityRetention := os.Getenv("STEGODON_ACTIVITY_RETENTION_DAYS")

	if envHost != "" {
		c.Conf.Host = envHost
	}

	if envSshPort != "" {
		v, err := strconv.Atoi(envSshPort)
		if err != nil {
			slog.Warn("Error parsing STEGODON_SSHPORT", "error", err)
		}
		c.Conf.SshPort = v
	}

	if envHttpPort != "" {
		v, err := strconv.Atoi(envHttpPort)
		if err != nil {
			slog.Warn("Error parsing STEGODON_HTTPPORT", "error", err)
		}
		c.Conf.HttpPort = v
	}

	if envSslDomain != "" {
		c.Conf.SslDomain = envSslDomain
	}

	if envWithAp == "true" {
		c.Conf.WithAp = true
	}

	if envSingle == "true" {
		c.Conf.Single = true
	}

	if envClosed == "true" {
		c.Conf.Closed = true
	}

	if envNodeDescription != "" {
		c.Conf.NodeDescription = envNodeDescription
	}

	if envWithJournald == "true" {
		c.Conf.WithJournald = true
	}

	if envWithPprof == "true" {
		c.Conf.WithPprof = true
	}

	if envShowGlobal == "true" {
		c.Conf.ShowGlobal = true
	}

	if envSshOnly == "true" {
		c.Conf.SshOnly = true
	}

	if envShowTos == "true" {
		c.Conf.ShowTos = true
	}

	if envIdleTimeout != "" {
		v, err := strconv.Atoi(envIdleTimeout)
		if err != nil {
			slog.Warn("Error parsing STEGODON_IDLE_TIMEOUT", "error", err)
		} else if v < 1 {
			slog.Warn("STEGODON_IDLE_TIMEOUT is less than minimum of 1, setting to default 30", "value", v)
			c.Conf.IdleTimeout = 30
		} else {
			c.Conf.IdleTimeout = v
		}
	}

	c.Conf.RelayRetentionDays = parseRetentionDays("STEGODON_RELAY_RETENTION_DAYS", envRelayRetention, c.Conf.RelayRetentionDays)
	c.Conf.ActivityRetentionDays = parseRetentionDays("STEGODON_ACTIVITY_RETENTION_DAYS", envActivityRetention, c.Conf.ActivityRetentionDays)

	if envMaxChars != "" {
		v, err := strconv.Atoi(envMaxChars)
		if err != nil {
			slog.Warn("Error parsing STEGODON_MAX_CHARS", "error", err)
		} else {
			// Apply maximum limit of 300 characters
			if v > 300 {
				slog.Warn("STEGODON_MAX_CHARS exceeds maximum of 300, capping at 300", "value", v)
				c.Conf.MaxChars = 300
				// Catch less then 1 character in config.
			} else if v < 1 {
				slog.Warn("STEGODON_MAX_CHARS is less than minimum of 1, setting to default 150", "value", v)
				c.Conf.MaxChars = 150
			} else {
				c.Conf.MaxChars = v
			}
		}
	}

	if hasTrustedProxies {
		c.Conf.TrustedProxies = envTrustedProxies
	}

	if envAllowPrivate == "true" {
		c.Conf.AllowPrivateNetworks = true
	}

	if envLogFormat != "" {
		c.Conf.LogFormat = envLogFormat
	}

	if envLogLevel != "" {
		c.Conf.LogLevel = envLogLevel
	}

	// Set default idle timeout if not set in config or environment
	if c.Conf.IdleTimeout == 0 {
		c.Conf.IdleTimeout = 30
	}

	// Set default value if not set in config or environment
	if c.Conf.MaxChars == 0 {
		c.Conf.MaxChars = 150
	} else if c.Conf.MaxChars > 300 {
		// Apply maximum limit of 300 characters for config file values too
		slog.Warn("maxChars in config exceeds maximum of 300, capping at 300", "value", c.Conf.MaxChars)
		c.Conf.MaxChars = 300
	} else if c.Conf.MaxChars < 1 {
		slog.Warn("maxChars in config is less than minimum of 1, setting to default 150", "value", c.Conf.MaxChars)
		c.Conf.MaxChars = 150
	}

	return c, nil
}

// parseRetentionDays applies an environment override to a retention setting.
// 0 disables the cleanup; negative values are treated as 0.
func parseRetentionDays(name, env string, current int) int {
	v := current
	if env != "" {
		parsed, err := strconv.Atoi(env)
		if err != nil {
			slog.Warn("Error parsing retention setting", "setting", name, "error", err)
		} else {
			v = parsed
		}
	}
	return max(v, 0)
}
