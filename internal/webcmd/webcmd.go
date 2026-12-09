// Package webcmd is the aurilis-web command: the web surface (RFC 0008) as a program of
// its own. It is a client of the daemon like the command line and the Mac app: it reaches
// the daemon over the control socket (RFC 0007) and holds nothing the daemon needs. What
// it keeps for itself is which browsers are signed in.
package webcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/buildinfo"
	"github.com/pasiphae00/pasiphae-aurilis/internal/config"
	"github.com/pasiphae00/pasiphae-aurilis/internal/control"
	"github.com/pasiphae00/pasiphae-aurilis/internal/store"
	"github.com/pasiphae00/pasiphae-aurilis/internal/web"
)

// Usage is the help text.
const Usage = `aurilis-web: the Aurilis web pages, as a client of the daemon on this machine

  aurilis-web serve --url URL --listen ADDR    serve /chat, /ops and /library
  aurilis-web link [NAME] --url URL            print a one-time link that signs a browser in
  aurilis-web version

  --url URL            how you reach the pages: https://aurilis.example.com
  --listen ADDR        where to serve: 127.0.0.1:8788, or unix:/path for a reverse proxy
  --proxy-uid N        with unix:, the user the reverse proxy runs as; only it is served
  --hosts A,B          names a request may address the pages by (default: the host in --url)
  --allow-logins A,B   also require the caller to be one of these Tailscale logins
  --tailscale-socket P tailscaled's socket (default /run/tailscale/tailscaled.sock)
  --state DIR          where sign-ins are kept (default: web/ under $AURILIS_HOME, else ~/.aurilis)
  --instance NAME      the installed instance to talk to (/run/aurilis-NAME/control.sock)
  --socket PATH        the daemon's control socket (default: $AURILIS_SOCKET, else
                       control.sock under $AURILIS_HOME, else ~/.aurilis)

Whether these pages are shown approval codes is the socket's setting ([control] show_codes).
`

type options struct {
	cmd      string
	args     []string
	url      string
	listen   string
	proxyUID *uint32
	hosts    []string
	allow    []string
	tsSocket string
	state    string
	socket   string
}

func parse(args []string, env func(string) string) (options, error) {
	o := options{tsSocket: "/run/tailscale/tailscaled.sock"}
	list := func(v string) []string {
		var out []string
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, v, inline := strings.Cut(a, "=")
		value := func() (string, error) {
			if inline {
				return v, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", name)
			}
			i++
			return args[i], nil
		}
		var err error
		var s string
		switch name {
		case "--url":
			o.url, err = value()
		case "--listen":
			o.listen, err = value()
		case "--state":
			o.state, err = value()
		case "--socket":
			o.socket, err = value()
		case "--tailscale-socket":
			o.tsSocket, err = value()
		case "--hosts":
			s, err = value()
			o.hosts = list(s)
		case "--allow-logins":
			s, err = value()
			o.allow = list(s)
		case "--instance":
			if s, err = value(); err == nil {
				if s == "" || strings.ContainsAny(s, "/. ") {
					return o, errors.New("--instance needs an instance name")
				}
				o.socket = "/run/aurilis-" + s + "/control.sock"
			}
		case "--proxy-uid":
			if s, err = value(); err == nil {
				n, perr := strconv.ParseUint(s, 10, 32)
				if perr != nil {
					return o, errors.New("--proxy-uid needs a user id, a number: `id -u caddy`")
				}
				uid := uint32(n)
				o.proxyUID = &uid
			}
		case "-h", "--help":
			o.cmd = "help"
		default:
			switch {
			case strings.HasPrefix(a, "-"):
				return o, fmt.Errorf("unknown option %s", a)
			case o.cmd == "":
				o.cmd = a
			default:
				o.args = append(o.args, a)
			}
		}
		if err != nil {
			return o, err
		}
	}
	if o.cmd == "" {
		o.cmd = "help"
	}
	home, err := config.Home(env)
	if err != nil {
		return o, err
	}
	if o.socket == "" {
		o.socket = env("AURILIS_SOCKET")
	}
	if o.socket == "" {
		o.socket = filepath.Join(home, "control.sock")
	}
	if o.state == "" {
		o.state = filepath.Join(home, "web")
	}
	return o, nil
}

// check reports the first thing wrong with how the pages are to be reached and served.
func (o *options) check(serving bool) error {
	u, err := url.Parse(o.url)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") != "" {
		return errors.New(`--url must be how you reach the pages, like "https://aurilis.example.com"`)
	}
	if len(o.hosts) == 0 {
		o.hosts = []string{u.Host}
	}
	if !serving {
		return nil
	}
	if path, ok := strings.CutPrefix(o.listen, "unix:"); ok {
		if !filepath.IsAbs(path) || o.proxyUID == nil {
			return errors.New("a unix: listener needs an absolute path and --proxy-uid")
		}
	} else if _, _, err := net.SplitHostPort(o.listen); err != nil {
		return errors.New("--listen must be address:port or unix:/path")
	}
	return nil
}

// Run is the whole command: it returns the exit status.
func Run(args []string, env func(string) string, _ io.Reader, stdout, stderr io.Writer) int {
	o, err := parse(args, env)
	if err != nil {
		fmt.Fprintf(stderr, "aurilis-web: %v\n\n%s", err, Usage)
		return 2
	}
	switch o.cmd {
	case "help":
		fmt.Fprint(stdout, Usage)
		return 0
	case "version":
		fmt.Fprintln(stdout, buildinfo.Version)
		return 0
	case "serve", "link":
	default:
		fmt.Fprintf(stderr, "aurilis-web: unknown command %q\n\n%s", o.cmd, Usage)
		return 2
	}
	if err := o.check(o.cmd == "serve"); err != nil {
		fmt.Fprintf(stderr, "aurilis-web: %v\n", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if o.cmd == "link" {
		err = link(ctx, o, stdout)
	} else {
		// What this program creates (its state, a socket file) is its user's alone.
		syscall.Umask(0o077)
		err = Serve(ctx, o, slog.New(slog.NewJSONHandler(stderr, nil)))
	}
	if err != nil {
		fmt.Fprintf(stderr, "aurilis-web: %v\n", err)
		return 1
	}
	return 0
}

// devices opens the surface's own state: which browsers are signed in. It is the only
// thing this program keeps, and the daemon has no use for it.
func devices(ctx context.Context, o options) (*web.Devices, *store.DB, error) {
	if err := os.MkdirAll(o.state, 0o700); err != nil {
		return nil, nil, err
	}
	path := filepath.Join(o.state, "web.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, nil, err
	}
	d, err := web.NewDevices(ctx, db, time.Now)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	return d, db, nil
}

func link(ctx context.Context, o options, out io.Writer) error {
	d, db, err := devices(ctx, o)
	if err != nil {
		return err
	}
	defer db.Close()
	token, err := d.NewLink(ctx, strings.Join(o.args, " "))
	if err != nil {
		return err
	}
	s := &web.Server{URL: o.url}
	_, err = fmt.Fprintf(out, "%s\n\nOpen it on the device to sign in. It works once, for %s.\n", s.Link(token), web.LinkTTL)
	return err
}

// Serve runs the pages until ctx ends.
func Serve(ctx context.Context, o options, log *slog.Logger) error {
	d, db, err := devices(ctx, o)
	if err != nil {
		return err
	}
	defer db.Close()
	api := control.Remote{Socket: o.socket}
	// The daemon may still be starting. Who it is and where its owner lives are asked once.
	var hello control.Hello
	for tries := 0; ; tries++ {
		if hello, err = api.Hello(); err == nil {
			break
		}
		if tries >= 30 {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	loc, err := time.LoadLocation(hello.Timezone)
	if err != nil {
		loc = time.UTC
	}
	s := &web.Server{Backend: api, Name: hello.Name, Location: loc, Devices: d, Log: log, URL: o.url, Hosts: o.hosts, Allow: o.allow}
	if o.proxyUID != nil {
		s.ProxyUID = *o.proxyUID
	}
	if len(o.allow) > 0 {
		s.ID = web.NewTailscale(o.tsSocket)
	}
	log.Info("web: serving", "listen", o.listen, "url", o.url, "daemon", o.socket, "assistant", hello.Name)
	return s.Serve(ctx, o.listen)
}
