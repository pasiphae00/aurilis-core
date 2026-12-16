package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/pasiphae00/aurilis-core/internal/control"
	"github.com/pasiphae00/aurilis-core/internal/secret"
)

// secrets is `aurilis secret`: saving the credentials tools use (RFC 0012). A value is
// typed at a prompt that doesn't show it, or piped in. It is never an argument, where the
// shell would remember it and other users could see it.
func secrets(c *control.Client, cmd command, stdin io.Reader, out io.Writer) error {
	usage := errors.New("use: aurilis secret set NAME, aurilis secret list, or aurilis secret delete NAME")
	if len(cmd.args) == 0 {
		return usage
	}
	switch op, rest := cmd.args[0], cmd.args[1:]; {
	case op == "list" && len(rest) == 0:
		return show(c, cmd, control.CmdSecrets, out, func(list []control.Secret) string {
			if len(list) == 0 {
				return "No credentials are saved. Save one with: aurilis secret set NAME\n"
			}
			var b strings.Builder
			for _, s := range list {
				used := "no extension is given it"
				if len(s.UsedBy) > 0 {
					used = "given to " + strings.Join(s.UsedBy, ", ")
				}
				fmt.Fprintf(&b, "%s%s\n", cmd.bold(s.Name), cmd.dim(": saved "+s.Changed.Local().Format("2006-01-02 15:04")+", "+used))
			}
			return b.String()
		})
	case op == "set" && len(rest) == 1:
		// Checked here too, so a bad name is refused before anything is typed.
		if !secret.ValidName(rest[0]) {
			return errors.New("a credential's name is a lower-case word: letters, digits and _, at most 40")
		}
		value, err := readSecret(stdin, out, "Value for "+rest[0]+" (not shown): ")
		if err != nil {
			return err
		}
		return text(c, control.Request{Cmd: control.CmdSecretSet, Name: rest[0], Value: value}, out)
	case op == "set" && len(rest) > 1:
		return errors.New("the value isn't given on the command line, where the shell keeps it: run `aurilis secret set NAME` and type it, or pipe it in")
	case op == "delete" && len(rest) == 1:
		return text(c, control.Request{Cmd: control.CmdSecretDelete, Name: rest[0]}, out)
	}
	return usage
}

// readSecret reads a credential from in. At a terminal it asks with prompt and one line is
// read without being shown; from a pipe or a file, everything is read.
func readSecret(in io.Reader, out io.Writer, prompt string) (string, error) {
	f, ok := in.(*os.File)
	var saved *unix.Termios
	if ok {
		// It answers only for a terminal. The value it returns on an error isn't nil.
		if t, err := unix.IoctlGetTermios(int(f.Fd()), ioctlGetTermios); err == nil {
			saved = t
		}
	}
	if saved == nil { // not a terminal
		b, err := io.ReadAll(io.LimitReader(in, secret.MaxValue+2))
		return string(b), err
	}
	fd := int(f.Fd())
	quiet := *saved
	quiet.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &quiet); err != nil {
		return "", fmt.Errorf("can't hide what is typed: %w", err)
	}
	restore := func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, saved) }
	defer restore()
	// Ctrl-C must not leave the terminal hiding what is typed.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)
	go func() {
		if _, ok := <-interrupt; ok {
			restore()
			os.Exit(130)
		}
	}()
	fmt.Fprint(out, prompt)
	line, err := bufio.NewReader(f).ReadString('\n')
	fmt.Fprintln(out)
	if err != nil && err != io.EOF {
		return "", err
	}
	return line, nil
}
