package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"voice-eval-engine/internal/api"
	"voice-eval-engine/internal/audio"
	"voice-eval-engine/internal/config"
	"voice-eval-engine/internal/db"
	"voice-eval-engine/internal/provider/deepgram"
	"voice-eval-engine/internal/provider/openai"
	"voice-eval-engine/internal/reconciler"
	"voice-eval-engine/internal/report"
	"voice-eval-engine/internal/worker"
)

func main() {
	configPath := flag.String("config", "", "path to service config yaml")
	flag.Parse()
	if *configPath == "" {
		slog.Error("missing required --config")
		os.Exit(2)
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		slog.Error("load config", "error", err)
		os.Exit(1)
	}

	store, err := db.Open(cfg.Database.Path)
	if err != nil {
		slog.Error("open database", "error", err)
		os.Exit(1)
	}
	defer store.Close()

	if err := store.Migrate(context.Background()); err != nil {
		slog.Error("migrate database", "error", err)
		os.Exit(1)
	}

	registry := worker.NewProviderRegistry()
	registry.Register(openai.New())
	registry.Register(deepgram.New())

	audioSvc := audio.NewService(store, cfg.Audio)
	reportSvc := report.NewService(store)
	reconcilerSvc := reconciler.New(store, cfg)
	workerSvc := worker.New(store, registry, audioSvc, reportSvc, cfg)

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go reconcilerSvc.Run(rootCtx)
	go workerSvc.Run(rootCtx)
	go workerSvc.RunSweeper(rootCtx)

	handler := api.NewServer(store, reportSvc).Routes()
	server := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		slog.Info("voice eval server listening", "addr", cfg.Server.Listen)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("http server failed", "error", err)
			stop()
		}
	}()

	<-rootCtx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		slog.Error("http shutdown", "error", err)
	}
}
