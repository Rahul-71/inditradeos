package config_test

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"inditradeos/oms-go/internal/config"
	"inditradeos/oms-go/internal/vault"
)

func testKeyB64(seed byte) string {
	b := make([]byte, vault.KeySize)
	for i := range b {
		b[i] = seed + byte(i)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func validEnv() map[string]string {
	return map[string]string{
		config.EnvEnvironment:       "test",
		config.EnvHTTPAddr:          "127.0.0.1:18080",
		config.EnvDatabaseURL:       "postgres://inditrade:db-super-secret@postgres:5432/inditrade?sslmode=disable",
		config.EnvRedisAddr:         "redis:6379",
		config.EnvRedisPassword:     "redis-super-secret",
		config.EnvRedisDB:           "2",
		config.EnvLogLevel:          "debug",
		config.EnvShutdownTimeout:   "3s",
		config.EnvVaultKeys:         "1:" + testKeyB64(1),
		config.EnvVaultActiveKeyVer: "1",
	}
}

func lookup(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}

func TestLoadFromValidAndRedacted(t *testing.T) {
	env := validEnv()
	cfg, err := config.LoadFrom(lookup(env))
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.Environment() != "test" || cfg.HTTPAddr() != "127.0.0.1:18080" {
		t.Fatalf("unexpected basic config: %s %s", cfg.Environment(), cfg.HTTPAddr())
	}
	if cfg.RedisDB() != 2 || cfg.LogLevel() != slog.LevelDebug || cfg.ShutdownTimeout() != 3*time.Second {
		t.Fatalf("unexpected parsed values: db=%d level=%s timeout=%s", cfg.RedisDB(), cfg.LogLevel(), cfg.ShutdownTimeout())
	}
	if cfg.Vault() == nil || cfg.Vault().ActiveKeyVersion() != 1 {
		t.Fatal("vault not configured")
	}

	secrets := []string{"db-super-secret", "redis-super-secret", testKeyB64(1)}
	representations := []string{cfg.String(), fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%v", cfg.LogValue())}
	for _, out := range representations {
		for _, secret := range secrets {
			if strings.Contains(out, secret) {
				t.Fatalf("config representation leaked a secret: %q", out)
			}
		}
	}
	if !strings.Contains(cfg.String(), "[REDACTED]") {
		t.Fatalf("expected redaction marker in %q", cfg.String())
	}
}

func TestLoadFromDefaults(t *testing.T) {
	env := map[string]string{
		config.EnvDatabaseURL: "postgresql://u:p@localhost/db",
		config.EnvVaultKeys:   "1:" + testKeyB64(3),
	}
	cfg, err := config.LoadFrom(lookup(env))
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.Environment() != "development" || cfg.HTTPAddr() != ":8080" || cfg.LogLevel() != slog.LevelInfo {
		t.Fatalf("defaults wrong: %s %s %s", cfg.Environment(), cfg.HTTPAddr(), cfg.LogLevel())
	}
	if cfg.ShutdownTimeout() != 10*time.Second || cfg.RedisDB() != 0 {
		t.Fatalf("default timeout/db wrong: %s %d", cfg.ShutdownTimeout(), cfg.RedisDB())
	}
}

func TestLoadFromRejectsInvalidWithoutLeakingSecrets(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]string)
		want   string
	}{
		{"missing database url", func(e map[string]string) { delete(e, config.EnvDatabaseURL) }, config.EnvDatabaseURL},
		{"bad database scheme", func(e map[string]string) { e[config.EnvDatabaseURL] = "mysql://u:topsecret@host/db" }, "postgres://"},
		{"bad redis db", func(e map[string]string) { e[config.EnvRedisDB] = "99" }, config.EnvRedisDB},
		{"bad log level", func(e map[string]string) { e[config.EnvLogLevel] = "verbose" }, config.EnvLogLevel},
		{"bad timeout", func(e map[string]string) { e[config.EnvShutdownTimeout] = "-1s" }, config.EnvShutdownTimeout},
		{"missing vault keys", func(e map[string]string) { delete(e, config.EnvVaultKeys) }, config.EnvVaultKeys},
		{"bad vault key", func(e map[string]string) { e[config.EnvVaultKeys] = "1:short" }, config.EnvVaultKeys},
		{"active key missing", func(e map[string]string) { e[config.EnvVaultActiveKeyVer] = "7" }, "active key version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := validEnv()
			tc.mutate(env)
			_, err := config.LoadFrom(lookup(env))
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err.Error(), tc.want)
			}
			for _, secret := range []string{"topsecret", "db-super-secret", "redis-super-secret", testKeyB64(1)} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked secret: %q", err.Error())
				}
			}
		})
	}
}

func TestNilConfigSafe(t *testing.T) {
	var c *config.Config
	if c.String() != "config(nil)" || c.LogValue().Kind() != slog.KindString {
		t.Fatal("nil config representation unsafe")
	}
}

func TestStep4ConfigParsingAndRedaction(t *testing.T) {
	env := validEnv()
	env[config.EnvWebhookAllowedIPs] = "52.89.214.238, 34.212.75.30/32, 2001:db8::/32"
	env[config.EnvWebhookTrustedProxies] = "127.0.0.1, 10.0.0.0/8"
	env[config.EnvWebhookIdempotencyTTL] = "30m"
	env[config.EnvTelegramBotToken] = "123456:telegram-super-secret-token"
	env[config.EnvRMSMaxOrderQuantity] = "25000"
	env[config.EnvMISEntryCutoff] = "15:05"
	env[config.EnvReconcileInterval] = "2s"
	env[config.EnvAutoSquareOffInterval] = "30s"
	cfg, err := config.LoadFrom(lookup(env))
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if len(cfg.WebhookAllowedIPs()) != 3 || len(cfg.TrustedProxies()) != 2 {
		t.Fatalf("prefix lists = %v / %v", cfg.WebhookAllowedIPs(), cfg.TrustedProxies())
	}
	if cfg.WebhookIdempotencyTTL() != 30*time.Minute {
		t.Fatalf("idempotency ttl = %s", cfg.WebhookIdempotencyTTL())
	}
	if cfg.TelegramBotToken() != "123456:telegram-super-secret-token" {
		t.Fatalf("telegram token mismatch")
	}
	if cfg.MaxOrderQuantity() != 25000 || cfg.MISEntryCutoffMinutes() != 15*60+5 {
		t.Fatalf("rms config = %d / %d", cfg.MaxOrderQuantity(), cfg.MISEntryCutoffMinutes())
	}
	if cfg.ReconcileInterval() != 2*time.Second || cfg.AutoSquareOffInterval() != 30*time.Second {
		t.Fatalf("intervals = %s / %s", cfg.ReconcileInterval(), cfg.AutoSquareOffInterval())
	}
	// Telegram bot token must never appear in loggable representations.
	for _, out := range []string{cfg.String(), fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), cfg.LogValue().String()} {
		if strings.Contains(out, "telegram-super-secret-token") {
			t.Fatalf("telegram token leaked in %q", out)
		}
	}
}

func TestStep4ConfigDefaultsAndRejections(t *testing.T) {
	cfg, err := config.LoadFrom(lookup(validEnv()))
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.WebhookIdempotencyTTL() != 24*time.Hour || cfg.MaxOrderQuantity() != 100000 ||
		cfg.MISEntryCutoffMinutes() != 15*60+10 || cfg.ReconcileInterval() != 5*time.Second ||
		cfg.AutoSquareOffInterval() != 15*time.Second || cfg.TelegramBotToken() != "" {
		t.Fatalf("unexpected step 4 defaults")
	}

	cases := []struct {
		name, key, value, want string
	}{
		{"bad allowed ip", config.EnvWebhookAllowedIPs, "not-an-ip", config.EnvWebhookAllowedIPs},
		{"bad cidr proxy", config.EnvWebhookTrustedProxies, "10.0.0.0/99", config.EnvWebhookTrustedProxies},
		{"ttl too small", config.EnvWebhookIdempotencyTTL, "10s", config.EnvWebhookIdempotencyTTL},
		{"ttl too large", config.EnvWebhookIdempotencyTTL, "200h", config.EnvWebhookIdempotencyTTL},
		{"bad max qty", config.EnvRMSMaxOrderQuantity, "0", config.EnvRMSMaxOrderQuantity},
		{"bad cutoff", config.EnvMISEntryCutoff, "25:00", config.EnvMISEntryCutoff},
		{"bad reconcile interval", config.EnvReconcileInterval, "100ms", config.EnvReconcileInterval},
		{"bad squareoff interval", config.EnvAutoSquareOffInterval, "20m", config.EnvAutoSquareOffInterval},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := validEnv()
			env[tc.key] = tc.value
			_, err := config.LoadFrom(lookup(env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want mention of %s", err, tc.want)
			}
		})
	}
}

func TestParsePrefixListBareAddresses(t *testing.T) {
	list, err := config.ParsePrefixList("1.2.3.4,2001:db8::1,10.0.0.0/8")
	if err != nil {
		t.Fatalf("ParsePrefixList: %v", err)
	}
	if len(list) != 3 || list[0].Bits() != 32 || list[2].Bits() != 8 {
		t.Fatalf("list = %v", list)
	}
}
