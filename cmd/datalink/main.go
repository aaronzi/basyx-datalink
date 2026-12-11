// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Command datalink runs the AIMC mappings of a BaSyx infrastructure.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"

	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/eclipse-basyx/basyx-datalink/internal/discovery"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/events"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/reconfig"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

func main() {
	path := flag.String("config", os.Getenv("DATALINK_CONFIG"), "path of the configuration file")
	debug := flag.Bool("debug", false, "log at debug level")
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, *path, log)
	stop()
	if err != nil {
		log.Error("DataLink stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, path string, log *slog.Logger) error {
	cfg, err := config.Load(path)
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}

	// Runners poll AAS sources and the writer patches sinks on one server,
	// more than the default transport's two idle connections per host.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 32
	aas := client.Server{
		HTTPClient: &http.Client{Timeout: 30 * time.Second, Transport: transport},
		BaseURL:    cfg.AAS.SubmodelRepository,
	}
	if len(cfg.Allowlist) == 0 {
		log.Warn("the allowlist is empty, so no device can be reached")
	}
	pool := endpoint.NewPool(netguard.New(cfg.Allowlist), secrets.Store(cfg.Credentials), aas, log)
	defer pool.Close() // after the runners stop
	w := writer.New(aas, cfg.AAS.Writes.MaxPerSecond, log)
	go w.Run(ctx)
	supervisor := runtime.NewSupervisor(pool, w, log)
	defer supervisor.StopAll()

	options := plan.Options{
		DefaultPolling: cfg.Polling.Default,
		MinimumPolling: cfg.Polling.Minimum,
		Lua: luasandbox.Limits{
			Timeout:         cfg.Lua.Timeout,
			CallStackSize:   cfg.Lua.CallStackSize,
			RegistryMaxSize: cfg.Lua.RegistryMaxSize,
		},
	}
	log.Info("DataLink started", "repository", cfg.AAS.SubmodelRepository,
		"events", cfg.Events.Source, "resync", cfg.Events.Resync.String())

	// The feed starts before the first discovery, so that no change between
	// the two is missed; the loop applies its events after the discovery.
	in := make(chan events.Event, 1024)
	lost := make(chan struct{}, 1)
	if cfg.Events.Source == "feed" {
		feed := &events.Feed{URL: cfg.Events.Feed.URL, Interval: cfg.Events.Feed.Interval, Client: aas.HTTPClient, Log: log}
		go feed.Run(ctx, time.Now(),
			func(e events.Event) {
				select {
				case in <- e:
				case <-ctx.Done():
				}
			},
			func() {
				select {
				case lost <- struct{}{}:
				default:
				}
			})
	}
	loop := &reconfig.Loop{
		Load:     loader{aas, options},
		Apply:    supervisor.Apply,
		Resync:   cfg.Events.Resync,
		Debounce: 500 * time.Millisecond,
		Log:      log,
	}
	loop.Run(ctx, in, lost)
	return nil
}

// loader reads the plans from the repository.
type loader struct {
	server  client.Server
	options plan.Options
}

func (l loader) All(ctx context.Context) (map[string][]plan.Plan, error) {
	return discovery.Plans(ctx, l.server, l.options)
}

func (l loader) One(ctx context.Context, id string) ([]plan.Plan, error) {
	return discovery.AIMC(ctx, l.server, id, l.options)
}
