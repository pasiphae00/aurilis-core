// Command aurilis-web serves the Aurilis web pages as a client of the daemon.
package main

import (
	"os"

	"github.com/pasiphae00/pasiphae-aurilis/internal/webcmd"
)

func main() {
	os.Exit(webcmd.Run(os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
}
