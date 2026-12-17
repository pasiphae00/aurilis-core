package control

import (
	"context"
)

// Remote is the daemon as a surface in another process uses it: the client API (RFC 0007),
// one call at a time over the socket. Each call has a connection of its own, so a long
// turn doesn't hold up a status page, and a daemon that restarts is simply found again.
type Remote struct {
	Socket string
}

func (r Remote) do(ctx context.Context, req Request, out any) error {
	c, err := Dial(r.Socket)
	if err != nil {
		return err
	}
	defer c.Close()
	// Giving up on a call is closing its connection. A turn the daemon has started still
	// runs to its end.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			c.Close()
		case <-done:
		}
	}()
	if err := c.Do(req, out); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return nil
}

// Hello asks the daemon who it is.
func (r Remote) Hello() (Hello, error) {
	c, err := Dial(r.Socket)
	if err != nil {
		return Hello{}, err
	}
	defer c.Close()
	return c.Hello, nil
}

func (r Remote) text(ctx context.Context, req Request) (string, error) {
	var t Text
	err := r.do(ctx, req, &t)
	return t.Text, err
}

// Say sends a message from the owner and returns the reply.
func (r Remote) Say(ctx context.Context, text string) (string, error) {
	return r.text(ctx, Request{Cmd: CmdSay, Text: text})
}

// Answer approves or declines what is waiting under code.
func (r Remote) Answer(ctx context.Context, approve bool, code, pick string) (string, error) {
	req := Request{Cmd: CmdDeny, Code: code}
	if approve {
		req.Cmd, req.Pick = CmdApprove, pick
	}
	return r.text(ctx, req)
}

// Mode switches the mode, or with no mode says which is on.
func (r Remote) Mode(ctx context.Context, mode string, hours float64) (string, error) {
	return r.text(ctx, Request{Cmd: CmdMode, Mode: mode, Hours: hours})
}

// Status is the daemon at a glance.
func (r Remote) Status(ctx context.Context) (Status, error) {
	var s Status
	return s, r.do(ctx, Request{Cmd: CmdStatus}, &s)
}

// Approvals is what is waiting for the owner.
func (r Remote) Approvals(ctx context.Context) ([]Approval, error) {
	var a []Approval
	return a, r.do(ctx, Request{Cmd: CmdApprovals}, &a)
}

// Checks is what the guards flagged lately.
func (r Remote) Checks(ctx context.Context) (Checks, error) {
	var c Checks
	return c, r.do(ctx, Request{Cmd: CmdChecks}, &c)
}

// History is the last max things the owner was shown, oldest first.
func (r Remote) History(ctx context.Context, max int) ([]Line, error) {
	var l []Line
	return l, r.do(ctx, Request{Cmd: CmdHistory, Max: max}, &l)
}

// Records lists one kind of thing the assistant keeps.
func (r Remote) Records(ctx context.Context, kind string) ([]Record, error) {
	var out []Record
	return out, r.do(ctx, Request{Cmd: CmdRecords, Name: kind}, &out)
}

// AddRecord adds one, and returns its id.
func (r Remote) AddRecord(ctx context.Context, kind, text string) (int64, error) {
	var a Added
	return a.ID, r.do(ctx, Request{Cmd: CmdRecordAdd, Name: kind, Text: text}, &a)
}

// DeleteRecord removes one.
func (r Remote) DeleteRecord(ctx context.Context, kind string, id int64) error {
	return r.do(ctx, Request{Cmd: CmdRecordDelete, Name: kind, ID: id}, nil)
}

// ActRecord does one of a record's own actions to it.
func (r Remote) ActRecord(ctx context.Context, kind string, id int64, action string) error {
	return r.do(ctx, Request{Cmd: CmdRecordAct, Name: kind, ID: id, Action: action}, nil)
}

// Watch reports what changes, by name, over a connection of its own, until cancel is
// called or the daemon goes away; the channel is closed then.
func (r Remote) Watch(ctx context.Context) (<-chan string, func()) {
	out := make(chan string, 16)
	c, err := Dial(r.Socket)
	if err != nil {
		close(out)
		return out, func() {}
	}
	c.OnChange = func(what string) {
		select {
		case out <- what:
		default: // a reader that is behind will ask again anyway
		}
	}
	go func() {
		defer close(out)
		if c.Do(Request{Cmd: CmdWatch}, nil) != nil {
			return
		}
		select {
		case <-ctx.Done():
			c.Close()
		case <-c.done:
		}
		<-c.done
	}()
	return out, func() { c.Close() }
}
