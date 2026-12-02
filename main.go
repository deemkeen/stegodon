package main

import (
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	_ "net/http/pprof"
	"os"

	"github.com/deemkeen/stegodon/app"
	"github.com/deemkeen/stegodon/util"
)

func main() {
	// Parse command line flags
	versionFlag := flag.Bool("v", false, "Print version information")
	flag.Parse()

	// Handle version flag
	if *versionFlag {
		fmt.Printf("stegodon v%s\n", util.GetVersion())
		os.Exit(0)
	}

	// Load configuration
	conf, err := util.ReadConf()
	if err != nil {
		log.Fatalln(err)
	}

	// Setup structured logging (text or JSON, optionally to journald)
	util.SetupLogging(conf)
	util.SetAllowPrivateNetworks(conf.Conf.AllowPrivateNetworks)
	if conf.Conf.AllowPrivateNetworks {
		slog.Warn("SSRF guard disabled: outbound requests may reach private networks (allowPrivateNetworks)")
	}

	slog.Info("Starting stegodon", "version", util.GetVersion())
	slog.Info("Configuration", "config", conf.Conf)

	// Start pprof server for profiling (if enabled)
	if conf.Conf.WithPprof {
		go func() {
			slog.Info("pprof server listening", "host", "localhost", "port", 6060, "url", "http://localhost:6060/debug/pprof/")
			if err := http.ListenAndServe("localhost:6060", nil); err != nil {
				slog.Error("pprof server error", "error", err)
			}
		}()
	}

	// Create and initialize the application
	application, err := app.New(conf)
	if err != nil {
		log.Fatalf("Failed to create application: %v", err)
	}

	if err := application.Initialize(); err != nil {
		log.Fatalf("Failed to initialize application: %v", err)
	}

	// Start the application (blocks until shutdown signal)
	if err := application.Start(); err != nil {
		log.Fatalf("Application error: %v", err)
	}
}
