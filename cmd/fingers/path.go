package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
//   - Every token is counted once. What a summary used is counted with the next answer, because no event tells it otherwise.
type modelPath struct {
	set     *config
	network rpc.Network
	managed bool // the credentials come over rpc, and never from the environment
	open    func(map[string]local.Connection) port.ModelStepper
	door    door

	mu    sync.Mutex
	paths map[string]port.ModelStepper // provider -> its models
	level string
	last  dialect.Usage // of the last answer
	more  dialect.Usage // of the summaries since then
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
	if !allowed(p.network, address) && address.Host == "" {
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
		if domain, wild := strings.CutPrefix(name, "*."); name == host || wild && strings.HasSuffix(host, domain) {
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
	u := dialect.Usage{
		Input: p.last.Input, CachedInput: p.last.CachedInput + p.more.CachedInput,
		CacheWrite: p.last.CacheWrite + p.more.CacheWrite, Output: p.last.Output + p.more.Output,
	}
	p.last, p.more = dialect.Usage{}, dialect.Usage{}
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
	s, err := c.next.Step(ctx, r)
	if err != nil {
		return nil, err
	}
	return &countedStream{StepStream: s, c: c}, nil
}

type countedStream struct {
	port.StepStream
	c    counted
	done bool
}

// Read implements port.StepStream.
func (s *countedStream) Read(b []byte) (int, error) {
	n, err := s.StepStream.Read(b)
	if err == nil || s.done {
		return n, err
	}
	if _, cut := errors.AsType[port.ErrCut](err); err != io.EOF && !cut {
		return n, err
	}
	s.done = true
	u, ok := s.Usage()
	if !ok {
		return n, err
	}
	p := s.c.path
	p.mu.Lock()
	defer p.mu.Unlock()
	to := &p.last
	if s.c.summary {
		to = &p.more
	}
	// It adds up: a try that was cut off cost something too.
	to.Input += u.Input
	to.CachedInput += u.CachedInput
	to.CacheWrite += u.CacheWrite
	to.Output += u.Output
	return n, err
}
