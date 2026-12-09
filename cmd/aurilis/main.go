// Command aurilis is the owner's command-line client for the Aurilis daemon.
package main

import (
	"os"

	"github.com/pasiphae00/pasiphae-aurilis/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
}
