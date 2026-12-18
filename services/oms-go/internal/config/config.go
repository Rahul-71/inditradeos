// Package config loads oms-go configuration from environment variables only.
// No configuration file is read and secrets are never included in errors or
// log-friendly representations.
package config

import (
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"inditradeos/oms-go/internal/vault"
)

const (
	EnvEnvironment       = "OMS_ENV"
	EnvHTTPAddr          = "OMS_HTTP_ADDR"
	EnvDatabaseURL       = "OMS_DATABASE_URL"
	EnvRedisAddr         = "OMS_REDIS_ADDR"
	EnvRedisPassword     = "OMS_REDIS_PASSWORD"
	EnvRedisDB           = "OMS_REDIS_DB"
	EnvLogLevel          = "OMS_LOG_LEVEL"
	EnvShutdownTimeout   = "OMS_SHUTDOWN_TIMEOUT"
	EnvVaultKeys         = "OMS_VAULT_KEYS"
	EnvVaultActiveKeyVer = "OMS_VAULT_ACTIVE_KEY_VERSION"

	// Step 4 settings.
	EnvWebhookAllowedIPs     = "OMS_WEBHOOK_ALLOWED_IPS"
	EnvWebhookTrustedProxies = "OMS_WEBHOOK_TRUSTED_PROXIES"
	EnvWebhookIdempotencyTTL = "OMS_WEBHOOK_IDEMPOTENCY_TTL"
	EnvTelegramBotToken      = "OMS_TELEGRAM_BOT_TOKEN"
	EnvRMSMaxOrderQuantity   = "OMS_RMS_MAX_ORDER_QUANTITY"
	EnvMISEntryCutoff        = "OMS_MIS_ENTRY_CUTOFF"
	EnvReconcileInterval     = "OMS_RECONCILE_INTERVAL"
	EnvAutoSquareOffInterval = "OMS_AUTO_SQUARE_OFF_INTERVAL"

	// Step 6 settings (web terminal API).
	EnvWebAllowedOrigins = "OMS_WEB_ALLOWED_ORIGINS"
	EnvAPIToken          = "OMS_API_TOKEN"
)

// Config is immutable after loading. Fields are unexported so ad-hoc struct
// printing cannot leak credentials; use the accessors or LogValue.
type Config struct {
	environment       string
	httpAddr          string
	databaseURL       string
	redisAddr         string
	redisPassword     string
	redisDB           int
	logLevel          slog.Level
	shutdownTimeout   time.Duration
	vault             *vault.Vault
	webhookAllowedIPs []netip.Prefix
	trustedProxies    []netip.Prefix
	webhookIdemTTL    time.Duration
	telegramBotToken  string
	maxOrderQuantity  int64
	misEntryCutoff    int // minutes since 00:00 IST
	reconcileInterval time.Duration
	autoSquareOffTick time.Duration
	webAllowedOrigins []string
	apiToken          string
}

// Load reads configuration from the process environment.
func Load() (*Config, error) {
	return LoadFrom(os.Getenv)
}

// LoadFrom reads configuration using the supplied lookup function. It is used
// directly by tests. Secrets are validated but never echoed in errors.
func LoadFrom(getenv func(string) string) (*Config, error) {
	cfg := &Config{
		environment:       envOrDefault(getenv, EnvEnvironment, "development"),
		httpAddr:          envOrDefault(getenv, EnvHTTPAddr, ":8080"),
		databaseURL:       strings.TrimSpace(getenv(EnvDatabaseURL)),
		redisAddr:         strings.TrimSpace(getenv(EnvRedisAddr)),
		redisPassword:     getenv(EnvRedisPassword),
		logLevel:          slog.LevelInfo,
		shutdownTimeout:   10 * time.Second,
		webhookIdemTTL:    24 * time.Hour,
		telegramBotToken:  strings.TrimSpace(getenv(EnvTelegramBotToken)),
		maxOrderQuantity:  100000,
		misEntryCutoff:    15*60 + 10, // 15:10 IST
		reconcileInterval: 5 * time.Second,
		autoSquareOffTick: 15 * time.Second,
		webAllowedOrigins: []string{"http://localhost:3000", "http://127.0.0.1:3000"},
		apiToken:          strings.TrimSpace(getenv(EnvAPIToken)),
	}

	if cfg.databaseURL == "" {
		return nil, fmt.Errorf("%s is required", EnvDatabaseURL)
	}
	parsed, err := url.Parse(cfg.databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Host == "" {
		return nil, fmt.Errorf("%s must be a postgres:// or postgresql:// URL", EnvDatabaseURL)
	}

	if raw := strings.TrimSpace(getenv(EnvRedisDB)); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 15 {
			return nil, fmt.Errorf("%s must be an integer between 0 and 15", EnvRedisDB)
		}
		cfg.redisDB = n
	}

	if raw := strings.TrimSpace(getenv(EnvLogLevel)); raw != "" {
		switch strings.ToLower(raw) {
		case "debug":
			cfg.logLevel = slog.LevelDebug
		case "info":
			cfg.logLevel = slog.LevelInfo
		case "warn", "warning":
			cfg.logLevel = slog.LevelWarn
		case "error":
			cfg.logLevel = slog.LevelError
		default:
			return nil, fmt.Errorf("%s must be one of debug, info, warn, error", EnvLogLevel)
		}
	}

	if raw := strings.TrimSpace(getenv(EnvShutdownTimeout)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 || d > 2*time.Minute {
			return nil, fmt.Errorf("%s must be a positive duration no greater than 2m", EnvShutdownTimeout)
		}
		cfg.shutdownTimeout = d
	}

	keySpec := getenv(EnvVaultKeys)
	if strings.TrimSpace(keySpec) == "" {
		return nil, fmt.Errorf("%s is required (comma-separated version:base64-32-byte-key entries)", EnvVaultKeys)
	}
	var activeVersion uint16
	if raw := strings.TrimSpace(getenv(EnvVaultActiveKeyVer)); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || v == 0 {
			return nil, fmt.Errorf("%s must be a positive integer", EnvVaultActiveKeyVer)
		}
		activeVersion = uint16(v)
	}
	v, err := vault.ParseKeyRing(keySpec, activeVersion)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvVaultKeys, err)
	}
	cfg.vault = v

	if raw := strings.TrimSpace(getenv(EnvWebhookAllowedIPs)); raw != "" {
		list, err := ParsePrefixList(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvWebhookAllowedIPs, err)
		}
		cfg.webhookAllowedIPs = list
	}
	if raw := strings.TrimSpace(getenv(EnvWebhookTrustedProxies)); raw != "" {
		list, err := ParsePrefixList(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvWebhookTrustedProxies, err)
		}
		cfg.trustedProxies = list
	}
	if raw := strings.TrimSpace(getenv(EnvWebhookIdempotencyTTL)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < time.Minute || d > 7*24*time.Hour {
			return nil, fmt.Errorf("%s must be a duration between 1m and 168h", EnvWebhookIdempotencyTTL)
		}
		cfg.webhookIdemTTL = d
	}
	if raw := strings.TrimSpace(getenv(EnvRMSMaxOrderQuantity)); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 || n > 1_000_000_000 {
			return nil, fmt.Errorf("%s must be a positive integer", EnvRMSMaxOrderQuantity)
		}
		cfg.maxOrderQuantity = n
	}
	if raw := strings.TrimSpace(getenv(EnvMISEntryCutoff)); raw != "" {
		mins, err := parseClockHHMM(raw)
		if err != nil {
			return nil, fmt.Errorf("%s must be HH:MM in 24h format", EnvMISEntryCutoff)
		}
		cfg.misEntryCutoff = mins
	}
	if raw := strings.TrimSpace(getenv(EnvReconcileInterval)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < time.Second || d > 10*time.Minute {
			return nil, fmt.Errorf("%s must be a duration between 1s and 10m", EnvReconcileInterval)
		}
		cfg.reconcileInterval = d
	}
	if raw := strings.TrimSpace(getenv(EnvAutoSquareOffInterval)); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < time.Second || d > 10*time.Minute {
			return nil, fmt.Errorf("%s must be a duration between 1s and 10m", EnvAutoSquareOffInterval)
		}
		cfg.autoSquareOffTick = d
	}
	if raw := strings.TrimSpace(getenv(EnvWebAllowedOrigins)); raw != "" {
		origins := make([]string, 0, 4)
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			u, err := url.Parse(part)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, fmt.Errorf("%s entries must be absolute http(s) origins", EnvWebAllowedOrigins)
			}
			origins = append(origins, strings.TrimRight(part, "/"))
		}
		if len(origins) == 0 {
			return nil, fmt.Errorf("%s must contain at least one origin", EnvWebAllowedOrigins)
		}
		cfg.webAllowedOrigins = origins
	}

	return cfg, nil
}

// ParsePrefixList parses a comma-separated list of IP addresses or CIDR
// prefixes. Bare addresses become /32 (IPv4) or /128 (IPv6).
func ParsePrefixList(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			p, err := netip.ParsePrefix(part)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q", part)
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("invalid IP address %q", part)
		}
		out = append(out, netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()))
	}
	return out, nil
}

func parseClockHHMM(raw string) (int, error) {
	parts := strings.Split(raw, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, fmt.Errorf("invalid clock")
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil || h < 0 || h > 23 {
		return 0, fmt.Errorf("invalid hour")
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > 59 {
		return 0, fmt.Errorf("invalid minute")
	}
	if len(parts) == 3 {
		s, err := strconv.Atoi(parts[2])
		if err != nil || s < 0 || s > 59 {
			return 0, fmt.Errorf("invalid second")
		}
	}
	return h*60 + m, nil
}

func envOrDefault(getenv func(string) string, key, fallback string) string {
	if value := strings.TrimSpace(getenv(key)); value != "" {
		return value
	}
	return fallback
}

func (c *Config) Environment() string            { return c.environment }
func (c *Config) HTTPAddr() string               { return c.httpAddr }
func (c *Config) DatabaseURL() string            { return c.databaseURL }
func (c *Config) RedisAddr() string              { return c.redisAddr }
func (c *Config) RedisPassword() string          { return c.redisPassword }
func (c *Config) RedisDB() int                   { return c.redisDB }
func (c *Config) LogLevel() slog.Level           { return c.logLevel }
func (c *Config) ShutdownTimeout() time.Duration { return c.shutdownTimeout }
func (c *Config) Vault() *vault.Vault            { return c.vault }

func (c *Config) WebhookAllowedIPs() []netip.Prefix    { return c.webhookAllowedIPs }
func (c *Config) TrustedProxies() []netip.Prefix       { return c.trustedProxies }
func (c *Config) WebhookIdempotencyTTL() time.Duration { return c.webhookIdemTTL }
func (c *Config) TelegramBotToken() string             { return c.telegramBotToken }
func (c *Config) MaxOrderQuantity() int64              { return c.maxOrderQuantity }
func (c *Config) MISEntryCutoffMinutes() int           { return c.misEntryCutoff }
func (c *Config) ReconcileInterval() time.Duration     { return c.reconcileInterval }
func (c *Config) AutoSquareOffInterval() time.Duration { return c.autoSquareOffTick }
func (c *Config) WebAllowedOrigins() []string          { return c.webAllowedOrigins }
func (c *Config) APIToken() string                     { return c.apiToken }

// String returns a sanitized summary safe for logs.
func (c *Config) String() string {
	if c == nil {
		return "config(nil)"
	}
	database, redisPassword := "unset", "unset"
	if c.databaseURL != "" {
		database = "[REDACTED]"
	}
	if c.redisPassword != "" {
		redisPassword = "[REDACTED]"
	}
	vaultState := "unset"
	if c.vault != nil {
		vaultState = fmt.Sprintf("configured(active_version=%d)", c.vault.ActiveKeyVersion())
	}
	telegram := "disabled"
	if c.telegramBotToken != "" {
		telegram = "[REDACTED]"
	}
	apiToken := "unset"
	if c.apiToken != "" {
		apiToken = "[REDACTED]"
	}
	return fmt.Sprintf(
		"config{env=%s http_addr=%s database_url=%s redis_addr=%s redis_password=%s vault=%s telegram=%s api_token=%s}",
		c.environment, c.httpAddr, database, c.redisAddr, redisPassword, vaultState, telegram, apiToken,
	)
}

// LogValue implements slog.LogValuer so structured logging also stays safe.
func (c *Config) LogValue() slog.Value {
	if c == nil {
		return slog.StringValue("config(nil)")
	}
	return slog.GroupValue(
		slog.String("env", c.environment),
		slog.String("http_addr", c.httpAddr),
		slog.Bool("database_configured", c.databaseURL != ""),
		slog.String("redis_addr", c.redisAddr),
		slog.Bool("redis_password_configured", c.redisPassword != ""),
		slog.Int("redis_db", c.redisDB),
		slog.String("log_level", c.logLevel.String()),
		slog.Duration("shutdown_timeout", c.shutdownTimeout),
		slog.Bool("vault_configured", c.vault != nil),
		slog.Bool("telegram_configured", c.telegramBotToken != ""),
		slog.Int("webhook_allowed_ip_count", len(c.webhookAllowedIPs)),
		slog.Int("trusted_proxy_count", len(c.trustedProxies)),
		slog.Duration("webhook_idempotency_ttl", c.webhookIdemTTL),
		slog.Int64("rms_max_order_quantity", c.maxOrderQuantity),
		slog.Int("mis_entry_cutoff_minutes", c.misEntryCutoff),
		slog.Int("web_allowed_origin_count", len(c.webAllowedOrigins)),
		slog.Bool("api_token_configured", c.apiToken != ""),
	)
}
