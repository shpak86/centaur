package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/shpak86/centaur/internal/connector"
)

// defaultWebAddress is the web console listen address used when neither -web
// nor web.address in the configuration file is set. It is bound to loopback so
// the console is not exposed to the network by default.
const defaultWebAddress = "127.0.0.1:18184"

// consoleShutdownTimeout limits the console's graceful shutdown.
const consoleShutdownTimeout = 5 * time.Second

func main() {
	// -config is the path to the connector configuration file.
	configPath := flag.String("config", "/etc/centaur/connector.json", "Configuration path")
	// -web overrides web.address from the configuration file; empty means the
	// flag was not set.
	webAddress := flag.String("web", "", "Web console listen address (host:port); overrides web.address")
	flag.Parse()

	// A missing or invalid configuration file is not fatal: the console starts
	// anyway (in console-only mode) and the user fixes the configuration there.
	config, err := connector.LoadConfig(*configPath)

	// The console listen address: -web wins, then web.address from the file,
	// then the loopback default.
	resolvedWeb := *webAddress
	if resolvedWeb == "" {
		resolvedWeb = config.Web.Address
	}
	if resolvedWeb == "" {
		resolvedWeb = defaultWebAddress
	}

	manager := connector.NewManager(config, *configPath, resolvedWeb)

	// Install the JSON logger before logging anything, so even the warnings
	// below are JSON lines like the rest of the output — and so they show up
	// in the console's log panel.
	if loggerErr := manager.PrepareLogger(); loggerErr != nil {
		slog.Warn("logger level not applied", "error", loggerErr)
	}
	if err != nil {
		slog.Warn("configuration not loaded, starting the web console only",
			"path", *configPath, "error", err)
	}

	if err := (connector.WebConfiguration{Address: resolvedWeb}).Validate(); err != nil {
		slog.Error("Invalid web console address", "address", resolvedWeb, "error", err)
		os.Exit(1)
	}

	// Start the tunnel client automatically only when the configuration was
	// loaded and is complete; otherwise the connector comes up with the console
	// only and the user starts it from there.
	if err == nil {
		if startErr := manager.Start(); startErr != nil {
			slog.Warn("connector not started automatically", "error", startErr)
		}
	}

	console := connector.NewServer(resolvedWeb, manager)
	consoleErr := make(chan error, 1)
	go func() {
		consoleErr <- console.ListenAndServe()
	}()

	// shutdownCtx is cancelled on SIGINT/SIGTERM, or when the console stops.
	shutdownCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	select {
	case <-shutdownCtx.Done():
		// Restore the default signal handling: a second SIGINT/SIGTERM will
		// terminate the process immediately.
		stop()
		slog.Info("shutting down")
	case serveErr := <-consoleErr:
		if serveErr != nil {
			slog.Error("web console", "error", serveErr)
		}
	}

	if stopErr := manager.Stop(); stopErr != nil {
		slog.Warn("Stop connector", "error", stopErr)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), consoleShutdownTimeout)
	defer cancel()
	if stopErr := console.Stop(stopCtx); stopErr != nil {
		slog.Warn("Stop web console", "error", stopErr)
	}

	slog.Info("stopped")
}
