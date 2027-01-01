package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
)

// protocolVersion is the newest version of the protocol that this client speaks.
const protocolVersion = "2025-06-18"

// versions are those that a server may answer with: they have the same four messages that this client uses.
var versions = []string{protocolVersion, "2025-03-26", "2024-11-05"}

// spoken returns the version that the answer to initialize names, when this client speaks it, and else nothing.
func spoken(answer json.RawMessage) string {
	var said struct {
		Version string `json:"protocolVersion"`
	}
	if json.Unmarshal(answer, &said) != nil || !slices.Contains(versions, said.Version) {
		return ""
	}
	return said.Version
}

// maxMessage is the longest message of a server: a picture of the largest size as base64 and some text.
const maxMessage = 8 << 20

// listChanged is the notification of a server whose tools are others now.
const listChanged = "notifications/tools/list_changed"

var (
	// errNotSent means that the server never got the request.
	errNotSent = errors.New("the server is gone")
	// errLost means that the server got the request and no answer came: nobody knows what it did.
	errLost = errors.New("the server gave no answer")
	// errEnded means that the server ended while the request waited.
	errEnded = errors.New("the server ended before it answered")
	errSlow  = errors.New("the server did not answer in time")
)

// refusal is the error answer of a server.
type refusal struct{ message string }

func (r refusal) Error() string { return r.message }

// message is a line of JSON-RPC, in either direction.
type message struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// outcome is what an answer says.
func (m message) outcome() (json.RawMessage, error) {
	if m.Error != nil {
		return nil, refusal{m.Error.Message}
	}
	return m.Result, nil
}

// reply is the answer to a request of a server: a ping is answered, and nothing else is offered.
func reply(request message) message {
	out := message{Version: "2.0", ID: request.ID, Result: json.RawMessage(`{}`)}
	if request.Method != "ping" {
		out.Result = nil
		out.Error = &struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{-32601, "this client offers nothing"}
	}
	return out
}

// transport carries the messages of one server. The end of ctx ends the wait for an answer, and the server is told.
type transport interface {
	call(ctx context.Context, method string, params any) (json.RawMessage, error)
	notify(ctx context.Context, method string, params any) error
	close()
}

// ended is the error of a wait that ctx ended.
func ended(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errSlow
	}
	return ctx.Err()
}
