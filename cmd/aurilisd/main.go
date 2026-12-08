// Command aurilisd is the Aurilis daemon: the assistant's engine, running as a service on
// the owner's own machine.
//
//	aurilisd          run until interrupted
//	aurilisd check    read the configuration, report what's wrong, and exit
//	aurilisd version
//
// Configuration is config.toml under $AURILIS_HOME (default ~/.aurilis), or the file
// $AURILIS_CONFIG names. The model provider's credentials come from the environment.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/pasiphae00/aurilis/internal/buildinfo"
	"github.com/pasiphae00/aurilis/internal/config"
	"github.com/pasiphae00/aurilis/internal/daemon"
	"github.com/pasiphae00/aurilis/internal/llm/anthropic"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	cmd := "run"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "version":
		fmt.Println(buildinfo.Version)
		return 0
	case "run", "check":
	default:
		fmt.Fprintf(os.Stderr, "aurilisd: unknown command %q (run, check, version)\n", cmd)
		return 2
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	d, err := daemon.New(ctx, cfg, anthropic.New(), log)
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
