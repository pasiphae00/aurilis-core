package extension

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// maxLine is the longest message an extension may send. A longer one ends it.
const maxLine = 4 << 20

// rpcMsg is one JSON-RPC 2.0 message, either way. One line each.
type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError is an error the extension answered with. Its message is the extension's words.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("error %d: %s", e.Code, e.Message) }

var errStopped = errors.New("the process stopped")

// proc is one run of an extension's process.
type proc struct {
	cmd  *exec.Cmd
	wmu  sync.Mutex // guards writes to in
	in   io.WriteCloser
	resp chan rpcMsg
	quit chan struct{} // closed by kill
	done chan struct{} // closed when the process has gone and been reaped
	once sync.Once
	next int64
}

func run(cmd *exec.Cmd) (*proc, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// A child of the extension that keeps its pipes open must not hold up the reaping.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &proc{cmd: cmd, in: in, resp: make(chan rpcMsg, 1), quit: make(chan struct{}), done: make(chan struct{})}
	go p.read(out)
	return p, nil
}

// read takes the extension's messages until its output ends, then reaps it.
func (p *proc) read(out io.Reader) {
	defer close(p.done)
	defer func() {
		p.kill()
		p.cmd.Wait()
	}()
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *rpcError       `json:"error"`
		}
		// A line that isn't a message is noise on the pipe, not a reason to stop.
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			// The extension asks something of the daemon. It is offered nothing (no model
			// calls, no files, no questions to the owner), so everything but a ping is refused.
			reply := rpcMsg{JSONRPC: "2.0", ID: m.ID}
			if m.Method == "ping" {
				reply.Result = json.RawMessage(`{}`)
			} else {
				reply.Error = &rpcError{Code: -32601, Message: "not supported"}
			}
			if p.write(reply) != nil {
				return
			}
		case m.Method != "":
			// A notification: nothing the daemon acts on.
		default:
			select {
			case p.resp <- rpcMsg{ID: m.ID, Result: m.Result, Error: m.Error}:
			case <-p.quit:
				return
			}
		}
	}
}

func (p *proc) write(m rpcMsg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	if _, err := p.in.Write(append(b, '\n')); err != nil {
		return errStopped
	}
	return nil
}

func (p *proc) notify(method string) error {
	return p.write(rpcMsg{JSONRPC: "2.0", Method: method})
}

// call sends a request and waits for its answer. If ctx ends first the process is killed:
// a request that may still be running can't be told apart from one that never will answer.
func (p *proc) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p.next++
	id := strconv.FormatInt(p.next, 10)
	if err := p.write(rpcMsg{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: params}); err != nil {
		return nil, err
	}
	for {
		select {
		case m := <-p.resp:
			if string(m.ID) != id {
				continue // an answer to nothing that was asked
			}
			if m.Error != nil {
				return nil, m.Error
			}
			return m.Result, nil
		case <-ctx.Done():
			p.kill()
			return nil, ctx.Err()
		case <-p.done:
			return nil, errStopped
		}
	}
}

func (p *proc) kill() {
	p.once.Do(func() {
		close(p.quit)
		p.cmd.Process.Kill()
	})
}

func (p *proc) stopped() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}
