package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/pasiphae00/aurilis-core/internal/channel"
	"github.com/pasiphae00/aurilis-core/internal/peercred"
)

// Backend is what the socket serves: the daemon, seen from a client.
type Backend interface {
	Hello() Hello
	Say(ctx context.Context, text string) (string, error)
	Answer(ctx context.Context, approve bool, code, pick string) (string, error)
	Mode(ctx context.Context, mode string, hours float64) (string, error)
	Status(ctx context.Context) (Status, error)
	Approvals(ctx context.Context) ([]Approval, error)
	Checks(ctx context.Context) (Checks, error)
	WebLink(ctx context.Context, name string) (string, error)
	History(ctx context.Context, max int) ([]Line, error)
	Records(ctx context.Context, kind string) ([]Record, error)
	AddRecord(ctx context.Context, kind, text string) (int64, error)
	DeleteRecord(ctx context.Context, kind string, id int64) error
	ActRecord(ctx context.Context, kind string, id int64, action string) error
	// Watch reports what changes, by name (ChangeTranscript...), until cancel is called.
	Watch(ctx context.Context) (changes <-chan string, cancel func())
	Secrets(ctx context.Context) ([]Secret, error)
	SetSecret(ctx context.Context, name, value string) (string, error)
	DeleteSecret(ctx context.Context, name string) (string, error)
	Subscribe(ctx context.Context) (backlog []channel.Message, next <-chan channel.Message, cancel func(), err error)
}

// Server listens on the control socket.
type Server struct {
	Backend Backend
	Log     *slog.Logger
	// Allow is the set of user ids served. A peer whose id isn't in it is dropped before
	// anything is read from it.
	Allow map[uint32]bool
}

// Listen creates the socket at path. It refuses to replace a socket another process is
// serving, and removes one left behind by a process that died.
func Listen(path string, shared bool) (*net.UnixListener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, fmt.Errorf("control: %s is already being served: is the daemon already running?", path)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("control: listen on %s: %w", path, err)
	}
	// Connecting needs write permission on the socket. Alone, only the daemon's user gets
	// it. Shared with other users, anyone may connect and the peer-credential check
	// decides who is served.
	mode := os.FileMode(0o600)
	if shared {
		mode = 0o666
	}
	if err := os.Chmod(path, mode); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Serve accepts connections until ctx ends.
func (s *Server) Serve(ctx context.Context, l *net.UnixListener) error {
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.Close()
			uid, err := peercred.UID(c)
			if err != nil || !s.Allow[uid] {
				s.Log.Warn("control: refused a connection", "uid", uid, "error", err)
				return
			}
			s.serve(ctx, c)
		}()
	}
}

func (s *Server) serve(ctx context.Context, c net.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { // unblock the read when the daemon stops
		<-ctx.Done()
		c.Close()
	}()
	var mu sync.Mutex // one writer at a time: replies and pushed messages share the connection
	send := func(r Reply) error {
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		_, err = c.Write(append(b, '\n'))
		return err
	}
	result := func(v any) Reply {
		b, err := json.Marshal(v)
		if err != nil {
			return Reply{Type: TypeError, Error: err.Error()}
		}
		return Reply{Type: TypeResult, Data: b}
	}
	if send(result(s.Backend.Hello())) != nil {
		return
	}
	listening, watching := false, false
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64<<10), MaxLine)
	for sc.Scan() {
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			if send(Reply{Type: TypeError, Error: "not a JSON request"}) != nil {
				return
			}
			continue
		}
		var out any
		var err error
		switch req.Cmd {
		case CmdSay:
			var t string
			t, err = s.Backend.Say(ctx, req.Text)
			out = Text{t}
		case CmdApprove, CmdDeny:
			var t string
			t, err = s.Backend.Answer(ctx, req.Cmd == CmdApprove, req.Code, req.Pick)
			out = Text{t}
		case CmdMode:
			var t string
			t, err = s.Backend.Mode(ctx, req.Mode, req.Hours)
			out = Text{t}
		case CmdWebLink:
			var t string
			t, err = s.Backend.WebLink(ctx, req.Text)
			out = Text{t}
		case CmdHistory:
			out, err = s.Backend.History(ctx, req.Max)
		case CmdRecords:
			out, err = s.Backend.Records(ctx, req.Name)
		case CmdRecordAdd:
			var id int64
			id, err = s.Backend.AddRecord(ctx, req.Name, req.Text)
			out = Added{id}
		case CmdRecordDelete:
			err = s.Backend.DeleteRecord(ctx, req.Name, req.ID)
			out = Text{"deleted"}
		case CmdRecordAct:
			err = s.Backend.ActRecord(ctx, req.Name, req.ID, req.Action)
			out = Text{"done"}
		case CmdWatch:
			if watching {
				err = errors.New("already watching")
				break
			}
			changes, stop := s.Backend.Watch(ctx)
			watching = true
			defer stop()
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case what := <-changes:
						if send(Reply{Type: TypeChange, Change: what}) != nil {
							return
						}
					}
				}
			}()
			out = Text{"watching"}
		case CmdSecrets:
			out, err = s.Backend.Secrets(ctx)
		case CmdSecretSet:
			var t string
			t, err = s.Backend.SetSecret(ctx, req.Name, req.Value)
			out = Text{t}
		case CmdSecretDelete:
			var t string
			t, err = s.Backend.DeleteSecret(ctx, req.Name)
			out = Text{t}
		case CmdStatus:
			out, err = s.Backend.Status(ctx)
		case CmdApprovals:
			out, err = s.Backend.Approvals(ctx)
		case CmdChecks:
			out, err = s.Backend.Checks(ctx)
		case CmdListen:
			if listening {
				err = errors.New("already listening")
				break
			}
			backlog, next, stop, serr := s.Backend.Subscribe(ctx)
			if err = serr; err != nil {
				break
			}
			listening = true
			defer stop()
			for _, m := range backlog {
				if send(Reply{Type: TypeMessage, Message: &m}) != nil {
					return
				}
			}
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case m := <-next:
						if send(Reply{Type: TypeMessage, Message: &m}) != nil {
							return
						}
					}
				}
			}()
			out = Text{"listening"}
		default:
			err = fmt.Errorf("unknown command %q", req.Cmd)
		}
		reply := result(out)
		if err != nil {
			// Errors here are the daemon's own, never a model's or a third party's text.
			s.Log.Warn("control: command failed", "cmd", req.Cmd, "error", err)
			reply = Reply{Type: TypeError, Error: err.Error()}
		}
		if send(reply) != nil {
			return
		}
	}
}
