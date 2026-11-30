package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/app"
	"github.com/SamWang8891/agent-call/server/internal/config"
)

func init() {
	register("serve", "Run the server (REST, SSE, media WebSocket, /mcp)", runServe)
}

// defaultConfigPath picks AGENTCALL_CONFIG, then ./config.yaml, then /etc/agentcall/config.yaml.
func defaultConfigPath() string {
	if p := os.Getenv("AGENTCALL_CONFIG"); p != "" {
		return p
	}
	for _, p := range []string{"config.yaml", "../config.yaml", "/etc/agentcall/config.yaml"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func newLogger(level string, json bool) *slog.Logger {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		lv = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: lv}
	if json {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config file (env AGENTCALL_CONFIG)")
	logLevel := fs.String("log-level", envOr("AGENTCALL_LOG_LEVEL", "info"), "debug | info | warn | error")
	logText := fs.Bool("log-text", false, "human-readable logs on stderr instead of JSON on stdout")
	if err := fs.Parse(args); err != nil {
		return 64
	}
	log := newLogger(*logLevel, !*logText)
	slog.SetDefault(log)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *cfgPath == "" {
		log.Warn("no config file found, running on defaults (apns.driver=log)")
	}
	a, err := app.New(cfg, app.Options{Log: log, Version: version})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           a.Handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("agentcall listening", "addr", cfg.Listen, "public_base_url", cfg.PublicBaseURL, "apns_driver", cfg.APNs.Driver, "version", version)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			return 1
		}
	case s := <-sig:
		log.Info("shutting down", "signal", s.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a.Close(ctx)
	_ = srv.Shutdown(ctx)
	return 0
}
