// Package app wires the server together. `agentcall serve` and the e2e tests
// both build the server through New.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/api"
	"github.com/SamWang8891/agent-call/server/internal/apns"
	"github.com/SamWang8891/agent-call/server/internal/call"
	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/escalate"
	"github.com/SamWang8891/agent-call/server/internal/events"
	"github.com/SamWang8891/agent-call/server/internal/mcpserver"
	"github.com/SamWang8891/agent-call/server/internal/media"
	"github.com/SamWang8891/agent-call/server/internal/metrics"
	"github.com/SamWang8891/agent-call/server/internal/push"
	"github.com/SamWang8891/agent-call/server/internal/store"
	"github.com/SamWang8891/agent-call/server/internal/stt"
	"github.com/SamWang8891/agent-call/server/internal/textproc"
	"github.com/SamWang8891/agent-call/server/internal/tts"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Options struct {
	Log     *slog.Logger
	Version string
	Timing  *call.Timing // nil = call.DefaultTiming()
	Pusher  push.Pusher  // overrides apns.driver (tests)
	// MCP overrides the /mcp handler factory (nil = the agentcall MCP tools).
	MCP func(b *api.Backend) http.Handler
	// NoWarmUp skips the STT warm-up request at start (tests count STT calls).
	NoWarmUp bool
}

type App struct {
	Config  *config.Config
	Store   *store.Store
	Engine  *call.Engine
	Hub     *media.Hub
	Bus     *events.Bus
	Fake    *push.Fake
	Metrics *metrics.Metrics
	Handler http.Handler
	log     *slog.Logger
	stop    context.CancelFunc
}

func New(cfg *config.Config, opt Options) (*App, error) {
	if err := cfg.RequireServerSecret(); err != nil {
		return nil, err
	}
	lg := opt.Log
	if lg == nil {
		lg = slog.Default()
	}
	st, err := store.Open(cfg.Storage.SQLite)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if n, err := st.MarkUnfinishedCalls(context.Background(), time.Now()); err == nil && n > 0 {
		lg.Warn("ended calls left open by a previous run", "count", n)
	}

	a := &App{Config: cfg, Store: st, Metrics: metrics.New(), log: lg}
	a.Hub = media.NewHub(lg)
	a.Bus = events.NewBus(st, lg, cfg.ServerSecret)

	pusher := opt.Pusher
	if pusher == nil {
		switch cfg.APNs.Driver {
		case "real":
			key, err := apns.LoadKey(cfg.APNs.KeyPath)
			if err != nil {
				st.Close()
				return nil, fmt.Errorf("apns key: %w", err)
			}
			pusher = apns.New(apns.Config{
				TeamID: cfg.APNs.TeamID, KeyID: cfg.APNs.KeyID, Key: key, BundleID: cfg.APNs.BundleID,
				AckTimeout: time.Duration(cfg.APNs.AckTimeoutS) * time.Second,
			}, nil)
		case "fake":
			a.Fake = push.NewFake()
			pusher = a.Fake
		default:
			pusher = push.Log{Logger: lg}
		}
	}
	if f, ok := pusher.(*push.Fake); ok {
		a.Fake = f
	}

	ttsMap := map[string]tts.Synthesizer{}
	for name, p := range cfg.TTS.Providers {
		c := tts.New(tts.Provider{Name: name, BaseURL: p.BaseURL, Model: p.Model, Voice: p.Voice, APIKey: p.ResolvedAPIKey(), Timeout: p.Timeout(), FFmpegPath: cfg.FFmpegPath, Format: p.Format}, nil)
		if cfg.Storage.TTSCacheDir != "" {
			ttsMap[name] = tts.NewCache(c, filepath.Join(cfg.Storage.TTSCacheDir, name))
		} else {
			ttsMap[name] = c
		}
	}
	sttMap := map[string]stt.Transcriber{}
	for name, p := range cfg.STT.Providers {
		sttMap[name] = stt.New(stt.Provider{Name: name, BaseURL: p.BaseURL, Model: p.Model, APIKey: p.ResolvedAPIKey(), Timeout: p.Timeout()}, nil)
	}
	conv, err := textproc.NewConverter(cfg.STT.OpenCC)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("stt.opencc: %w", err)
	}
	blocklist := cfg.STT.HallucinationBlocklist
	if len(blocklist) == 0 {
		blocklist = textproc.DefaultBlocklist
	}

	var escalators []call.Escalator
	if b := cfg.Escalation.Bark; b.Enabled {
		u := os.Getenv(b.URLEnv)
		if u == "" {
			lg.Warn("escalation.bark is enabled but the URL env var is empty", "env", b.URLEnv)
		} else {
			escalators = append(escalators, &escalate.Bark{URL: u, Level: b.Level})
		}
	}

	timing := call.DefaultTiming()
	if opt.Timing != nil {
		timing = *opt.Timing
	}
	a.Engine = call.New(call.Deps{
		Config: cfg, Store: st, Pusher: pusher, Hub: a.Hub, Bus: a.Bus, Metrics: a.Metrics, Log: lg,
		TTS: ttsMap, STT: sttMap, Converter: conv, Hallucination: textproc.NewHallucinationFilter(blocklist),
		Escalators: escalators,
	}, timing)

	mcpFactory := opt.MCP
	if mcpFactory == nil {
		mcpFactory = func(b *api.Backend) http.Handler {
			// Stateless: every request carries its own API key, so the tools are
			// built per request with that key. The tools never call back into
			// the client, so no session is needed.
			return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
				return mcpserver.NewServer(b, opt.Version)
			}, &mcp.StreamableHTTPOptions{Stateless: true})
		}
	}
	srv := &api.Server{
		Config: cfg, Store: st, Engine: a.Engine, Hub: a.Hub, Bus: a.Bus, Fake: a.Fake,
		Metrics: a.Metrics, Log: lg, Version: opt.Version, MCP: mcpFactory,
	}
	a.Handler = srv.Handler()

	ctx, cancel := context.WithCancel(context.Background())
	a.stop = cancel
	go a.retentionLoop(ctx)
	if t, ok := sttMap[cfg.STT.Default]; ok && !opt.NoWarmUp {
		go warmUpSTT(ctx, lg, cfg.STT.Default, t)
	}
	return a, nil
}

// Close ends live calls and closes the database.
func (a *App) Close(ctx context.Context) {
	a.stop()
	a.Engine.Shutdown(ctx)
	a.Store.Close()
}

// warmUpSTT sends half a second of silence so a local model is loaded before
// the first call needs it.
func warmUpSTT(ctx context.Context, lg *slog.Logger, name string, t stt.Transcriber) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	t0 := time.Now()
	if _, err := t.Transcribe(ctx, stt.Request{PCM: make([]byte, 16000)}); err != nil {
		lg.Warn("stt warm-up failed", "provider", name, "err", err)
		return
	}
	lg.Info("stt warmed up", "provider", name, "ms", time.Since(t0).Milliseconds())
}

// retentionLoop removes old recordings and events every hour.
func (a *App) retentionLoop(ctx context.Context) {
	days := a.Config.Storage.RetentionDays
	if days <= 0 {
		return
	}
	purge := func() {
		paths, err := a.Store.PurgeBefore(ctx, time.Now().AddDate(0, 0, -days))
		if err != nil {
			a.log.Error("retention purge", "err", err)
			return
		}
		for _, p := range paths {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				a.log.Warn("remove recording", "path", p, "err", err)
			}
			_ = os.Remove(filepath.Dir(p)) // drop the per-call dir once empty
		}
		if len(paths) > 0 {
			a.log.Info("retention purge", "recordings", len(paths))
		}
	}
	purge()
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			purge()
		}
	}
}
