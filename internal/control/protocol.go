// Package control is the daemon's local control socket (RFC 0007): the protocol, the server
// the daemon runs, and the client the CLI uses.
//
// The socket is a unix socket, so there is no listener on the network. Each side sends one
// JSON object per line. The daemon checks who is on the other end with the kernel's peer
// credentials and serves only its own user and the users the config lists; everyone it
// serves can act as the owner.
package control

import (
	"encoding/json"
	"time"

	"github.com/pasiphae00/pasiphae-aurilis/internal/channel"
	"github.com/pasiphae00/pasiphae-aurilis/internal/extension"
	"github.com/pasiphae00/pasiphae-aurilis/internal/guard"
	"github.com/pasiphae00/pasiphae-aurilis/internal/module"
	"github.com/pasiphae00/pasiphae-aurilis/internal/sched"
	"github.com/pasiphae00/pasiphae-aurilis/internal/usage"
)

// Protocol is the version both ends must share. It changes only when an existing message
// changes meaning; new commands and new fields don't bump it.
const Protocol = 1

// MaxLine is the longest line either side accepts.
const MaxLine = 1 << 20

// Commands a client can send.
const (
	CmdSay       = "say"       // Text: a message from the owner
	CmdStatus    = "status"    //
	CmdApprovals = "approvals" //
	CmdApprove   = "approve"   // Code, and optionally Pick: "except 2" or "only 1 3"
	CmdDeny      = "deny"      // Code
	CmdMode      = "mode"      // Mode ("" to ask), Hours
	CmdChecks    = "checks"    // recent guard results
	CmdListen    = "listen"    // start receiving what the daemon says unprompted
	CmdWebLink   = "weblink"   // Text: a name; a one-time link that signs a browser in
	// What a surface needs to show the conversation and what the assistant keeps.
	CmdHistory      = "history"       // Max: what the owner was shown, oldest first
	CmdRecords      = "records"       // Name: a kind of record, as Status lists them
	CmdRecordAdd    = "record_add"    // Name, Text
	CmdRecordDelete = "record_delete" // Name, ID
	// Credentials (RFC 0012). A value travels this way only, and never comes back.
	CmdSecrets      = "secrets"       // the saved credentials, by name
	CmdSecretSet    = "secret_set"    // Name, Value
	CmdSecretDelete = "secret_delete" // Name
)

// Request is one line from a client.
type Request struct {
	Cmd   string  `json:"cmd"`
	Text  string  `json:"text,omitempty"`
	Code  string  `json:"code,omitempty"`
	Pick  string  `json:"pick,omitempty"`
	Mode  string  `json:"mode,omitempty"`
	Hours float64 `json:"hours,omitempty"`
	Name  string  `json:"name,omitempty"`
	Value string  `json:"value,omitempty"`
	Max   int     `json:"max,omitempty"`
	ID    int64   `json:"id,omitempty"`
}

// Reply types.
const (
	TypeHello   = "hello"   // first line of every connection: Hello in Data
	TypeResult  = "result"  // a command's answer, in Data
	TypeError   = "error"   // a command failed: Error says why
	TypeMessage = "message" // something the daemon said unprompted (after CmdListen): Message
)

// Reply is one line from the daemon.
type Reply struct {
	Type    string           `json:"type"`
	Data    json.RawMessage  `json:"data,omitempty"`
	Error   string           `json:"error,omitempty"`
	Message *channel.Message `json:"message,omitempty"`
}

// Hello opens a connection.
type Hello struct {
	Protocol int    `json:"protocol"`
	Version  string `json:"version"`
	Name     string `json:"name"` // what the assistant is called
	// Timezone is the owner's, as an IANA name. Times cross the socket as instants; a
	// surface shows them in this zone.
	Timezone string `json:"timezone"`
}

// Line is one thing said in the conversation, as the owner saw it on any surface.
type Line struct {
	At   time.Time `json:"at"`
	Who  string    `json:"who"` // "owner", "assistant" or "daemon"
	Text string    `json:"text"`
}

// Record is one thing the assistant keeps (a note, a reminder), as a surface shows it.
type Record = module.Record

// Added is the answer to record_add.
type Added struct {
	ID int64 `json:"id"`
}

// Text is the answer to say, approve, deny and mode.
type Text struct {
	Text string `json:"text"`
}

// Approval is one action waiting for the owner. The code is present only when the daemon
// is configured to show codes on the socket.
type Approval struct {
	Code    string `json:"code,omitempty"`
	Batch   int64  `json:"batch"`
	Item    int    `json:"item"`
	Tool    string `json:"tool"`
	Summary string `json:"summary"`
	Expires string `json:"expires"`
}

// Secret is a saved credential: its name, when it last changed and which extensions are
// given it. Never its value.
type Secret struct {
	Name    string    `json:"name"`
	Changed time.Time `json:"changed"`
	UsedBy  []string  `json:"used_by"`
}

// Status is the daemon at a glance.
type Status struct {
	Name      string        `json:"name"`
	Version   string        `json:"version"`
	Started   time.Time     `json:"started"`
	Mode      string        `json:"mode"`
	Approvals int           `json:"approvals"` // actions waiting for the owner
	Waiting   int           `json:"waiting"`   // messages in the outbox, undelivered
	Guards    []string      `json:"guards"`    // the checks that are on
	Modes     []string      `json:"modes"`     // the modes the conversation can run in
	Records   []string      `json:"records"`   // the kinds of record kept: "notes", "reminders"
	Tools     int           `json:"tools"`
	Jobs      []sched.State `json:"jobs"`
	// Extensions are the programs that add tools (RFC 0011), and how each is doing.
	Extensions []extension.State `json:"extensions,omitempty"`
	Today      []usage.Total     `json:"today"` // tokens since local midnight, per model
}

// Checks is the answer to checks.
type Checks = []guard.Recorded
