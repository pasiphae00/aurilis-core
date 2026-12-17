package control

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"

	"github.com/pasiphae00/aurilis-core/internal/channel"
)

// Client is a connection to the daemon. One goroutine reads the socket for the life of the
// connection, so what the daemon says unprompted arrives as it is said, not only between
// commands.
type Client struct {
	conn    net.Conn
	sc      *bufio.Scanner
	Hello   Hello
	results chan Reply
	done    chan struct{}
	err     error // why the reader stopped; read after done is closed
	// OnMessage receives what the daemon says unprompted, once CmdListen has been sent.
	// It is called from the reader goroutine. Set it before sending CmdListen.
	OnMessage func(channel.Message)
	// OnChange receives the name of what changed, once CmdWatch has been sent. The same
	// rules as OnMessage.
	OnChange func(string)
}

// Dial connects to the socket at path, turning the common failures into what to do about them.
func Dial(path string) (*Client, error) {
	conn, err := net.Dial("unix", path)
	if err != nil {
		switch {
		case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
			return nil, fmt.Errorf("permission denied on %s: the daemon runs as another user; ask for your uid to be added to [control] allow_uids", path)
		case errors.Is(err, syscall.ENOENT):
			return nil, fmt.Errorf("%s doesn't exist: is aurilisd running? (AURILIS_HOME or --socket points elsewhere?)", path)
		case errors.Is(err, syscall.ECONNREFUSED):
			return nil, fmt.Errorf("nothing is listening on %s: aurilisd isn't running, or is restarting", path)
		}
		return nil, fmt.Errorf("can't connect to %s: %w", path, err)
	}
	c := &Client{conn: conn, sc: bufio.NewScanner(conn)}
	c.sc.Buffer(make([]byte, 64<<10), MaxLine)
	r, err := c.read()
	if err != nil {
		conn.Close()
		// The daemon closes a connection from a user it doesn't serve without a word.
		return nil, fmt.Errorf("the daemon closed the connection: your user isn't allowed on this socket ([control] allow_uids)")
	}
	if err := json.Unmarshal(r.Data, &c.Hello); err != nil || c.Hello.Protocol != Protocol {
		conn.Close()
		return nil, fmt.Errorf("the daemon speaks control protocol %d and this client speaks %d: update whichever is older", c.Hello.Protocol, Protocol)
	}
	c.results, c.done = make(chan Reply), make(chan struct{})
	go c.loop()
	return c, nil
}

func (c *Client) loop() {
	defer close(c.done)
	for {
		r, err := c.read()
		if err != nil {
			c.err = err
			return
		}
		if r.Type == TypeMessage {
			if c.OnMessage != nil && r.Message != nil {
				c.OnMessage(*r.Message)
			}
			continue
		}
		if r.Type == TypeChange {
			if c.OnChange != nil {
				c.OnChange(r.Change)
			}
			continue
		}
		c.results <- r
	}
}

// Close ends the connection.
func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) read() (Reply, error) {
	if !c.sc.Scan() {
		if err := c.sc.Err(); err != nil {
			return Reply{}, err
		}
		return Reply{}, io.EOF
	}
	var r Reply
	if err := json.Unmarshal(c.sc.Bytes(), &r); err != nil {
		return Reply{}, fmt.Errorf("unreadable line from the daemon: %w", err)
	}
	return r, nil
}

// Do sends one command and decodes its answer into out (nil to ignore it). One command at
// a time.
func (c *Client) Do(req Request, out any) error {
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if _, err := c.conn.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("the daemon went away: %w", err)
	}
	select {
	case <-c.done:
		return fmt.Errorf("the daemon went away: %w", c.err)
	case r := <-c.results:
		if r.Type == TypeError {
			return errors.New(r.Error)
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(r.Data, out)
	}
}

// Wait blocks until the connection ends, and says why.
func (c *Client) Wait() error {
	<-c.done
	return c.err
}
