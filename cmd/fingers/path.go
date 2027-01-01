package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/local"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
)

// modelPath is the way to the models for one session. It is the port.ModelStepper of its machine.
//
// The rules:
//
//   - Credentials that came over managed RPC are here and nowhere else: not in the environment, not in an error, not in a log.
//   - A request goes only to a host that the caller allows. It is asked when the credentials come, before a key can leave.
//   - After a limit no request goes out.
//   - Every token that a provider reports is counted once, when the call ends, also when it breaks off. An answer brings its use
//     along (used). What a call for a summary used goes to summed at once, because the run can end before the next answer.
//     A call for a summary that went out and told no use goes to tried, so that every try is heard of.
type modelPath struct {
	set     *config
	network rpc.Network
	managed bool // the credentials come over rpc, and never from the environment
	open    func(map[string]local.Connection) port.ModelStepper
	door    door
	summed  func(m model, u dialect.Usage) // hears what a call for a summary used
	tried   func(m model)                  // hears of a call for a summary that told no use

	mu    sync.Mutex
	paths map[string]port.ModelStepper // provider -> its models
	level string
	last  dialect.Usage // of the last answer, with the tries of it that were cut off
}

// newModelPath returns the path. Without managed every model of the settings can be asked at once.
func newModelPath(set *config, network rpc.Network, managed bool, open func(map[string]local.Connection) port.ModelStepper) *modelPath {
	p := &modelPath{set: set, network: network, managed: managed, open: open, paths: map[string]port.ModelStepper{}}
	if !managed {
		for _, m := range set.Models {
			if p.paths[m.Provider] == nil {
				p.paths[m.Provider] = open(p.connections(m.Provider, nil))
			}
		}
	}
	return p
}

func (p *modelPath) connections(provider string, c *rpc.Credentials) map[string]local.Connection {
	out := map[string]local.Connection{}
	for _, m := range p.set.Models {
		if m.Provider != provider {
			continue
		}
		conn := local.Connection{Family: m.Family, BaseURL: m.BaseURL, KeyEnv: m.KeyEnv, Model: m.ID, Record: m.record()}
		conn.Agent = "Fingers/" + version
		if m.SignIn != "" && p.set.plan != nil {
			// The token goes to the address that it is for, whatever the settings say.
			conn.BaseURL, conn.KeyEnv = p.set.plan.Provider.Resource, ""
			conn.Authorize, conn.Refused = p.set.plan.Authorize, p.set.plan.Refused
		}
		if c != nil {
			conn.BaseURL, conn.KeyEnv = c.BaseURL, ""
			conn.Authorize = func(h http.Header) error { return p.authorize(h, m.Family, c) }
		}
		out[m.alias()] = conn
	}
	return out
}

// authorize writes the headers of the caller, and above them the credential, so that no header of the caller replaces it.
func (p *modelPath) authorize(h http.Header, family string, c *rpc.Credentials) error {
	for name, value := range c.Headers {
		h.Set(name, value.Reveal())
	}
	for name, value := range p.door.RequestHeaders() {
		h.Set(name, value)
	}
	if family == dialect.AnthropicMessages && c.Kind != "oauth_access_token" {
		h.Set("X-Api-Key", c.Secret.Reveal())
	} else {
		h.Set("Authorization", "Bearer "+c.Secret.Reveal())
	}
	return nil
}

// use takes the credentials of a provider, in the place of the ones before.
func (p *modelPath) use(c *rpc.Credentials) error {
	address, err := url.Parse(c.BaseURL)
	if err != nil {
		return errors.New("base_url is no address") // the text of err holds the address, and an address can hold a key
	}
	if planHost(c.BaseURL) {
		return fmt.Errorf("the host %s serves the keys of a plan, which only fingers chat takes", address.Hostname())
	}
	if !allowed(p.network, address) {
		return fmt.Errorf("configure.network does not allow the host of base_url: %s", address.Host)
	}
	conns := p.connections(c.Provider, c)
	if len(conns) == 0 {
		return fmt.Errorf("the settings have no model of %q", c.Provider)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paths[c.Provider] = p.open(conns)
	return nil
}

// forget drops the credentials.
func (p *modelPath) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.paths)
}

// allowed reports whether the network rules let a request go to an address. A host without a port allows every port.
func allowed(n rpc.Network, address *url.URL) bool {
	if !n.AllowList {
		return true
	}
	host, port := strings.ToLower(address.Hostname()), address.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[address.Scheme]
	}
	for _, rule := range n.Hosts {
		want, err := url.Parse("//" + strings.ToLower(rule))
		if err != nil || want.Port() != "" && want.Port() != port {
			continue
		}
		name := want.Hostname()
		if domain, wild := strings.CutPrefix(name, "*."); name == host || wild && strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// setLevel names the thinking level of the next job.
func (p *modelPath) setLevel(level string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.level = level
}

// used returns what the last answer used, once.
func (p *modelPath) used() dialect.Usage {
	p.mu.Lock()
	defer p.mu.Unlock()
	u := p.last
	p.last = dialect.Usage{}
	return u
}

// Step implements port.ModelStepper.
func (p *modelPath) Step(ctx context.Context, r port.StepRequest) (port.StepStream, error) {
	provider, _, _ := strings.Cut(r.Conn.Model, "/")
	p.mu.Lock()
	next := p.paths[provider]
	p.mu.Unlock()
	switch {
	case p.door.Stopped():
		return nil, port.ErrBadRequest{Detail: "a limit of the caller is reached"}
	case next == nil:
		return nil, port.ErrBadRequest{Detail: "there are no credentials for " + provider}
	}
	return next.Step(ctx, r)
}

// around counts what the calls of a job use, and gives those of the answers the thinking level.
func (p *modelPath) around(next port.ModelStepper, summary bool) port.ModelStepper {
	return counted{next, p, summary}
}

type counted struct {
	next    port.ModelStepper
	path    *modelPath
	summary bool
}

// Step implements port.ModelStepper.
func (c counted) Step(ctx context.Context, r port.StepRequest) (port.StepStream, error) {
	if !c.summary {
		c.path.mu.Lock()
		r.Options.Reasoning = c.path.level
		c.path.mu.Unlock()
	}
	var asked model
	if i := slices.IndexFunc(c.path.set.Models, func(m model) bool { return m.alias() == r.Conn.Model }); i >= 0 {
		asked = c.path.set.Models[i]
	}
	// After a limit the path refuses the call: nothing goes out, so it is no try.
	refused := c.summary && c.path.door.Stopped()
	s, err := c.next.Step(ctx, r)
	if err != nil {
		// A try that only found its credential renewed is repeated, and is no call of its own.
		renewed, ok := errors.AsType[port.ErrRenewed](err)
		if c.summary && !refused && !(ok && !renewed.Started) {
			c.path.try(asked)
		}
		return nil, err
	}
	out := &countedStream{StepStream: s, c: c, model: asked}
	if family := families[r.Family]; family != nil {
		out.reader = family.NewReader(out.model.record())
	}
	return out, nil
}

// try tells tried of a call for a summary that told no use.
func (p *modelPath) try(m model) {
	if p.tried != nil {
		p.tried(m)
	}
}

// countedStream counts one call when it is over. The count of record comes with the end of the stream. A call that breaks off, or
// that nobody reads to its end, has none; then the last report inside the stream counts, so it is read here too.
type countedStream struct {
	port.StepStream
	c     counted
	model model

	mu       sync.Mutex           // Close can come from another task
	reader   dialect.StreamReader // nil once it met an error
	seen     dialect.Usage
	reported bool // the provider told seen
	done     bool
}

// Read implements port.StepStream.
func (s *countedStream) Read(b []byte) (int, error) {
	n, err := s.StepStream.Read(b)
	if n > 0 {
		s.mu.Lock()
		if s.reader != nil && s.reader.Feed(b[:n], s.event) != nil {
			s.reader = nil
		}
		s.mu.Unlock()
	}
	if err != nil {
		_, cut := errors.AsType[port.ErrCut](err)
		s.count(cut || errors.Is(err, io.EOF))
	}
	return n, err
}

// Close implements port.StepStream.
func (s *countedStream) Close() error {
	s.count(false)
	return s.StepStream.Close()
}

func (s *countedStream) event(e dialect.Event) {
	if e.Kind == dialect.EventUsage {
		s.seen, s.reported = e.Usage, true
	}
}

// count counts the call, the first time that it is called. ended says that the stream came to its end.
func (s *countedStream) count(ended bool) {
	s.mu.Lock()
	first, u, known := !s.done, s.seen, s.reported
	s.done = true
	s.mu.Unlock()
	if !first {
		return
	}
	if ended {
		if record, ok := s.Usage(); ok {
			u, known = dialect.Usage{
				Input: record.Input, CachedInput: record.CachedInput, CacheWrite: record.CacheWrite, Output: record.Output,
			}, true
		}
	}
	p := s.c.path
	switch {
	case !known:
		if s.c.summary {
			p.try(s.model)
		}
	case s.c.summary:
		if p.summed != nil {
			p.summed(s.model, u)
		}
	default: // it adds up: a try that was cut off cost something too
		p.mu.Lock()
		p.last.Input += u.Input
		p.last.CachedInput += u.CachedInput
		p.last.CacheWrite += u.CacheWrite
		p.last.Output += u.Output
		p.mu.Unlock()
	}
}
