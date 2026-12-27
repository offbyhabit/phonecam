package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"phonecam/internal/config"
	"phonecam/internal/discovery"
	"phonecam/internal/pipeline"
	"phonecam/internal/server"
	"phonecam/internal/state"
	"phonecam/web"
)

func main() {
	cfg := config.ParseFlags()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store := state.NewStore(
		cfg.V4L2Device,
		cfg.DefaultWidth,
		cfg.DefaultHeight,
		cfg.DefaultFPS,
		cfg.DefaultBitrate,
		cfg.DemoMode,
	)

	aiStage := pipeline.NewModularBackgroundStage(cfg.AIWorkerSocket, cfg.BackgroundsDir)
	previewHub := pipeline.NewPreviewHub()
	mgr := pipeline.NewManager(cfg, store, aiStage, previewHub)

	probe := mgr.Probe(ctx)
	log.Printf("PhoneCam controller starting on %s (tcp-ingest %s) | v4l2=%s (%s) | scrcpy=%v | adb=%v | ffmpeg=%v",
		cfg.ListenAddr,
		cfg.IngestAddr,
		cfg.V4L2Device,
		probe.V4L2.Summary,
		probe.ScrcpyFound,
		probe.ADBFound,
		probe.FFmpegFound,
	)

	if err := mgr.StartAndroidIngestServer(ctx); err != nil {
		log.Printf("android tcp ingest listener error: %v", err)
	}

	wsPort := parsePort(cfg.ListenAddr, 8090)
	ingestPort := parsePort(cfg.IngestAddr, 9000)
	discSvc := discovery.NewService(cfg.DiscoveryPort, wsPort, ingestPort)
	if err := discSvc.Start(ctx); err != nil {
		log.Printf("udp discovery listener error: %v", err)
	}

	if cfg.DemoMode {
		if err := mgr.Start(ctx); err != nil {
			log.Printf("demo pipeline start failed: %v", err)
		}
	}

	srv := server.New(ctx, cfg, store, mgr, previewHub, discSvc, web.Assets)
	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		log.Println("Shutting down PhoneCam controller...")
		mgr.Stop()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server error: %v", err)
	}
}

func parsePort(addr string, fallback int) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return fallback
	}
	v, err := strconv.Atoi(p)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}
