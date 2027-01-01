package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// web speaks with a server over streamable HTTP: every message is a POST, and the answer is a JSON body or a stream of
// events. The address and the token are those of the settings. No redirect is followed.
type web struct {
	address, token string
	client         *http.Client
	changed        func()

	mu      sync.Mutex
	last    int
	session string
	version string // of the answer to initialize, when this client speaks it
}

func newWeb(address, token string, transport http.RoundTripper, changed func()) *web {
	return &web{address: address, token: token, changed: changed, client: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// post sends one message. No error names the address: it can hold a key.
func (w *web) post(ctx context.Context, method string, m message) (*http.Response, error) {
	var body io.Reader
	if method == http.MethodPost {
		data, err := json.Marshal(m)
		if err != nil {
			return nil, errNotSent
		}
		body = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(ctx, method, w.address, body)
	if err != nil {
		return nil, errNotSent
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if w.token != "" {
		r.Header.Set("Authorization", "Bearer "+w.token)
	}
	w.mu.Lock()
	if w.session != "" {
		r.Header.Set("Mcp-Session-Id", w.session)
	}
	if w.version != "" {
		r.Header.Set("MCP-Protocol-Version", w.version)
	}
	w.mu.Unlock()
	response, err := w.client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ended(ctx)
		}
		return nil, errLost
	}
	if class := response.StatusCode / 100; class != 2 {
		response.Body.Close()
		status := fmt.Sprintf("the server answered with the HTTP status %d", response.StatusCode)
		switch class {
		case 3:
			return nil, refusal{"the server answered with a redirect, which is not followed"}
		case 5:
			// A gateway can give up on a call that the server then carries out: this is no refusal.
			return nil, errors.New(status)
		}
		return nil, refusal{status}
	}
	return response, nil
}

func (w *web) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	w.mu.Lock()
	w.last++
	id := strconv.Itoa(w.last)
	w.mu.Unlock()
	response, err := w.post(ctx, http.MethodPost, message{Version: "2.0", ID: json.RawMessage(id), Method: method, Params: params})
	var result json.RawMessage
	if err == nil {
		defer response.Body.Close()
		result, err = w.answer(response, id)
	}
	if ctx.Err() != nil && err != nil {
		told, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = w.notify(told, "notifications/cancelled", map[string]any{"requestId": json.RawMessage(id)})
		return nil, ended(ctx)
	}
	if err == nil && method == "initialize" {
		w.mu.Lock()
		// The caller refuses a server whose version is none of ours, and no header holds its text.
		w.session, w.version = response.Header.Get("Mcp-Session-Id"), spoken(result)
		w.mu.Unlock()
	}
	return result, err
}

// answer reads the answer with the id out of a body or a stream of events.
func (w *web) answer(response *http.Response, id string) (json.RawMessage, error) {
	body := &io.LimitedReader{R: response.Body, N: maxMessage}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		var m message
		if err := json.NewDecoder(body).Decode(&m); err != nil || string(m.ID) != id {
			return nil, errLost
		}
		return m.outcome()
	}
	lines := bufio.NewScanner(body)
	lines.Buffer(make([]byte, 64<<10), maxMessage)
	var data []byte
	for lines.Scan() {
		line := lines.Bytes()
		if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(append(data, bytes.TrimPrefix(rest, []byte(" "))...), '\n')
			continue
		}
		if len(line) > 0 {
			continue // the name or the id of an event
		}
		var m message
		if json.Unmarshal(data, &m) == nil {
			if m.Method == listChanged {
				w.changed()
			}
			if m.Method == "" && string(m.ID) == id {
				return m.outcome()
			}
		}
		data = data[:0]
	}
	return nil, errLost
}

func (w *web) notify(ctx context.Context, method string, params any) error {
	response, err := w.post(ctx, http.MethodPost, message{Version: "2.0", Method: method, Params: params})
	if err != nil {
		return err
	}
	return response.Body.Close()
}

// close ends the session of the server, when it gave one.
func (w *web) close() {
	w.mu.Lock()
	session := w.session
	w.mu.Unlock()
	if session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), stopGrace)
	defer cancel()
	response, err := w.post(ctx, http.MethodDelete, message{})
	if err != nil && !errors.Is(err, errNotSent) {
		return // the server keeps its session until it forgets it
	}
	if response != nil {
		response.Body.Close()
	}
}
