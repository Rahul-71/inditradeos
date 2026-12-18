package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"inditradeos/oms-go/internal/api"
	"inditradeos/oms-go/internal/audit"
	"inditradeos/oms-go/internal/broker"
	"inditradeos/oms-go/internal/broker/dhan"
	"inditradeos/oms-go/internal/broker/kite"
	"inditradeos/oms-go/internal/broker/live"
	"inditradeos/oms-go/internal/config"
	"inditradeos/oms-go/internal/egress"
	"inditradeos/oms-go/internal/execution"
	"inditradeos/oms-go/internal/instruments"
	"inditradeos/oms-go/internal/killswitch"
	"inditradeos/oms-go/internal/notify"
	"inditradeos/oms-go/internal/reconcile"
	"inditradeos/oms-go/internal/rms"
	"inditradeos/oms-go/internal/webhooks"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
		logger.Error("configuration error", "error", err.Error())
		os.Exit(1)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel()}))
	logger.Info("starting oms-go", "config", cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL())
	if err != nil {
		logger.Error("invalid database configuration")
		os.Exit(1)
	}
	poolCfg.MaxConns = 20
	poolCfg.MinConns = 1
	poolCfg.MaxConnLifetime = 30 * time.Minute
	poolCfg.MaxConnIdleTime = 5 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		logger.Error("failed to create database pool", "error", err.Error())
		os.Exit(1)
	}
	defer pool.Close()

	pingCtx, cancelPing := context.WithTimeout(ctx, 5*time.Second)
	err = pool.Ping(pingCtx)
	cancelPing()
	if err != nil {
		logger.Error("database unreachable at startup", "error", err.Error())
		os.Exit(1)
	}

	// Redis backs the SEBI 8 OPS egress limiter and webhook idempotency locks.
	var rdb *redis.Client
	if cfg.RedisAddr() != "" {
		rdb = redis.NewClient(&redis.Options{
			Addr:     cfg.RedisAddr(),
			Password: cfg.RedisPassword(),
			DB:       cfg.RedisDB(),
		})
		redisCtx, cancelRedis := context.WithTimeout(ctx, 5*time.Second)
		err = rdb.Ping(redisCtx).Err()
		cancelRedis()
		if err != nil {
			logger.Error("redis unreachable at startup", "error", err.Error())
			os.Exit(1)
		}
		defer func() { _ = rdb.Close() }()
	} else {
		logger.Warn("redis not configured; egress limiter and webhook idempotency disabled")
	}

	auditor := audit.NewWriter(pool)
	instrumentStore := instruments.NewStore(pool)

	paperBroker, err := broker.NewPaperBroker(pool)
	if err != nil {
		logger.Error("failed to create paper broker", "error", err.Error())
		os.Exit(1)
	}
	kiteAdapter := kite.NewAdapter(pool, cfg.Vault())
	dhanAdapter := dhan.NewAdapter(pool, cfg.Vault())
	exchangeOf := egress.DBExchangeResolver(pool)
	adapters := map[broker.Broker]broker.Adapter{
		broker.BrokerPaper:   paperBroker,
		broker.BrokerZerodha: kiteAdapter,
		broker.BrokerDhan:    dhanAdapter,
	}
	if rdb != nil {
		limiter := egress.NewLimiter(rdb)
		adapters[broker.BrokerZerodha] = egress.NewAdapterWrapper(kiteAdapter, limiter, exchangeOf)
		adapters[broker.BrokerDhan] = egress.NewAdapterWrapper(dhanAdapter, limiter, exchangeOf)
	}

	rmsEngine := rms.NewEngine(pool, rms.Config{
		MaxOrderQuantity:      cfg.MaxOrderQuantity(),
		MISEntryCutoffMinutes: cfg.MISEntryCutoffMinutes(),
	})
	execService := execution.NewService(pool, adapters, rmsEngine, auditor)

	// Market data mark-to-market: when candles close, refresh open position
	// unrealised P&L so RMS daily-loss checks use live MTM. (The markets
	// pipeline is wired in later steps; the processor API is ready.)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		checkCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(checkCtx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	webhookHandler := webhooks.NewHandler(pool, cfg.Vault(), instrumentStore, auditor, execService, webhooks.Config{
		AllowedIPs:     cfg.WebhookAllowedIPs(),
		TrustedProxies: cfg.TrustedProxies(),
		IdempotencyTTL: cfg.WebhookIdempotencyTTL(),
	}, webhooks.WithRedis(rdb), webhooks.WithLogger(logger))
	mux.Handle("POST /webhooks/tradingview/{token}", webhookHandler)
	mux.Handle("POST /webhooks/tradingview", webhookHandler)

	liveLoader := &live.Loader{Pool: pool, Vault: cfg.Vault()}
	lookup := reconcile.NewRESTLookup(pool, cfg.Vault())
	reconciler := reconcile.NewReconciler(pool, lookup, auditor,
		reconcile.WithInterval(cfg.ReconcileInterval()), reconcile.WithLogger(logger))
	postbackHandler := reconcile.NewPostbackHandler(pool, liveLoader, reconciler, auditor, reconcile.PostbackConfig{
		AllowedIPs:     cfg.WebhookAllowedIPs(),
		TrustedProxies: cfg.TrustedProxies(),
	}, reconcile.WithPostbackLogger(logger))
	mux.HandleFunc("POST /webhooks/broker/kite", postbackHandler.ServeKitePostback)
	mux.HandleFunc("POST /webhooks/broker/dhan", postbackHandler.ServeDhanPostback)

	killSwitchService := killswitch.NewService(pool, adapters, execService, auditor, killswitch.WithLogger(logger))
	autoSquareOff := killswitch.NewAutoSquareOff(killSwitchService, cfg.AutoSquareOffInterval())

	// Thin HTTP/WebSocket API for the Next.js trading terminal.
	apiServer := api.NewServer(pool, api.Config{
		AllowedOrigins: cfg.WebAllowedOrigins(),
		APIToken:       cfg.APIToken(),
	}, execService, killSwitchService, auditor, instrumentStore,
		api.WithRedis(rdb), api.WithLogger(logger), api.WithVault(cfg.Vault()))
	apiServer.Register(mux)

	backgroundCtx, cancelBackground := context.WithCancel(ctx)
	defer cancelBackground()
	go reconciler.Run(backgroundCtx)
	go autoSquareOff.Run(backgroundCtx)

	if sender := notify.NewTelegramSender(cfg.TelegramBotToken()); sender != nil {
		dispatcher := notify.NewDispatcher(pool, sender, notify.WithLogger(logger))
		go dispatcher.Run(backgroundCtx)
	} else {
		logger.Info("telegram notifications disabled (OMS_TELEGRAM_BOT_TOKEN unset)")
	}

	server := &http.Server{
		Addr:              cfg.HTTPAddr(),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serveErr := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", cfg.HTTPAddr())
		err := server.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-serveErr:
		if err != nil {
			logger.Error("http server failed", "error", err.Error())
			os.Exit(1)
		}
		return
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout())
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "error", err.Error())
		os.Exit(1)
	}
	logger.Info("oms-go stopped")
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
