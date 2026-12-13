// Command ravenbin is a single-binary pastebin and diagnostic log server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/ravensrc/ravenbin/internal/config"
	"github.com/ravensrc/ravenbin/internal/httpapi"
	"github.com/ravensrc/ravenbin/internal/storage"
)

// version is stamped at build time: -ldflags "-X main.version=v1.2.3".
var version = "dev"

// buildVersion prefers the stamped version, then the module version recorded
// by `go install ...@vX.Y.Z`.
func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

func main() {
	healthcheck := flag.Bool("healthcheck", false, "probe the local server and exit (for containers)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("ravenbin", buildVersion())
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	cfg, err := config.Load()
	if err != nil {
		log.Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	if *healthcheck {
		if err := probe(cfg.ListenAddr); err != nil {
			log.Error("unhealthy", "err", err)
			os.Exit(1)
		}
		return
	}
	if err := run(cfg, log); err != nil {
		log.Error("ravenbin stopped", "err", err)
		os.Exit(1)
	}
}

func run(cfg config.Config, log *slog.Logger) error {
	store, err := storage.Open(storage.Options{
		Dir:           cfg.DataDir,
		CacheBytes:    cfg.CacheSizeMB << 20,
		MaxPasteBytes: int(cfg.MaxBodyBytes),
		Deduplicate:   cfg.Deduplicate,
		Logger:        log,
	})
	if err != nil {
		return err
	}
	defer store.Close()

	api, err := httpapi.New(cfg, store, log)
	if err != nil {
		return err
	}
	defer api.Close()
	srv := api.HTTPServer()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("ravenbin listening", "version", buildVersion(), "addr", cfg.ListenAddr, "data", cfg.DataDir,
		"pastes", store.Stats().ActivePastes, "uploads_require_token", len(cfg.WriteTokens) > 0)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	stop() // a second signal kills immediately
	log.Info("shutting down")

	// Longer than WriteTimeout so in-flight requests can finish.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func probe(listen string) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	client := http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}
