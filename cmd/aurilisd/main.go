// Command aurilisd is the Aurilis daemon: the assistant's engine, running as a service on
// the owner's own machine.
//
//	aurilisd          run until interrupted
//	aurilisd check    read the configuration, report what's wrong, and exit
//	aurilisd offline  run on a stand-in model that calls nothing: for development
//	aurilisd version
//
// Configuration is config.toml under $AURILIS_HOME (default ~/.aurilis), or the file
// $AURILIS_CONFIG names. The model provider's credentials come from the environment, and a
// .env file in the directory the daemon is started in adds to it: the local convention, so
// that `go run ./cmd/aurilisd` in a checkout needs nothing exported. What the environment
// already holds wins over the file.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/pasiphae00/aurilis-core/internal/buildinfo"
	"github.com/pasiphae00/aurilis-core/internal/config"
	"github.com/pasiphae00/aurilis-core/internal/daemon"
	"github.com/pasiphae00/aurilis-core/internal/dotenv"
	"github.com/pasiphae00/aurilis-core/internal/llm"
	"github.com/pasiphae00/aurilis-core/internal/llm/anthropic"
	"github.com/pasiphae00/aurilis-core/internal/llm/offline"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

const usage = `aurilisd: the Aurilis daemon

  aurilisd          run until interrupted
  aurilisd check    read the configuration, report what's wrong, and exit
  aurilisd offline  run on a stand-in model that calls nothing: for development
  aurilisd version

Configuration is config.toml under $AURILIS_HOME (default ~/.aurilis), or the file
$AURILIS_CONFIG names. The model provider's key comes from the environment, or from
a .env file in the directory aurilisd is started in (see .env.example).
Talk to a running daemon with the aurilis command.
`

func run(args []string) int {
	cmd := "run"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "version", "--version":
		fmt.Println(buildinfo.Version)
		return 0
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0
	case "run", "check", "offline":
		if len(args) > 1 {
			fmt.Fprintf(os.Stderr, "aurilisd: %s takes nothing after it (got %q)\n", cmd, args[1])
			return 2
		}
	default:
		fmt.Fprintf(os.Stderr, "aurilisd: unknown command %q\n\n%s", cmd, usage)
		return 2
	}
	// Before anything reads the environment. Only names are ever reported, never values.
	env, err := dotenv.Load(".env")
	if err != nil {
		fmt.Fprintf(os.Stderr, "aurilisd: %v\n", err)
		return 1
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aurilisd: %v\n", err)
		return 1
	}
	if cmd == "check" {
		fmt.Printf("configuration ok: %s, home %s, %d mode(s), default %s\n", cfg.Assistant.Name, cfg.Home, len(cfg.Modes), cfg.Assistant.DefaultMode)
		return 0
	}
	// Everything the daemon creates (database, journals, socket) is its user's alone.
	syscall.Umask(0o077)
	// Logs are structured lines on stderr; under systemd the journal keeps them.
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if len(env.Names) > 0 {
		log.Info("aurilisd: read .env", "names", env.Names)
	}
	if env.Open {
		log.Warn("aurilisd: .env can be read by other users of this machine: chmod 600 .env")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var client llm.Client = anthropic.New()
	if cmd == "offline" {
		// Nothing that needs a real model is left on: the guards are model calls, and the
		// web tools are the provider's.
		cfg.Guard.Policy.Enabled, cfg.Guard.Facts.Enabled = false, false
		cfg.Web.Search, cfg.Web.Fetch = false, false
		client = &offline.Client{}
		log.Warn("aurilisd: offline: a stand-in is answering, no model is called, and the guards are off")
	}
	d, err := daemon.New(ctx, cfg, client, log)
	if err != nil {
		log.Error("aurilisd: can't start", "error", err)
		return 1
	}
	if err := d.Run(ctx); err != nil {
		log.Error("aurilisd: stopped on an error", "error", err)
		return 1
	}
	return 0
}
