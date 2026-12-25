package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/local"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/session"
)

// os.Setenv(

// parts are the things of the program that act outside of it, and its clock. Tests put their own here.
type parts struct {
	// runtime gives the clock and the tasks of a session.
	runtime func() core.Runtime
	// models opens the way to the models of a provider.
	models func(map[string]local.Connection) port.ModelStepper
	// tools starts the owner of the tools of one folder. next gives every job its own view of it, and end ends it.
	tools func(bin, folder string) (next func() (port.ToolGateway, port.SandboxBroker), end func() error, err error)
}

// onThisMachine asks the providers over the network and runs the tools in a tool host.
var onThisMachine = parts{runtime: core.NewRuntime, models: local.NewModelStepper, tools: startTools}

func startTools(bin, folder string) (func() (port.ToolGateway, port.SandboxBroker), func() error, error) {
	// It ends with the session and not with a context: a run that is stopped still wants the results of its last calls.
	th, err := local.StartToolHost(context.Background(), bin, folder)
	if err != nil {
		return nil, nil, err
	}
	next := func() (port.ToolGateway, port.SandboxBroker) {
		return local.NewToolGateway(th), local.NewSandboxBroker(th)
	}
	return next, th.Close, nil
}

// openTalk starts the tools and makes the session of a door, without its conversation: Replace brings it.
func (p parts) openTalk(link door, conf rpc.Configure, set *config, m model, managed bool) (*talk, error) {
	path := newModelPath(set, conf.Network, managed, p.models)
	t := newTalk(link, conf, set, m, path)
	next, end, err := p.tools(set.ToolHost, conf.Workspace)
	if err != nil {
		return nil, err
	}
	t.release = end
	t.machine, err = newMachine(p.runtime(), path, next, func(what string, err error) {
		more := map[string]any{}
		if err != nil {
			more["error"] = err.Error()
		}
		link.Log("warn", what, more)
	})
	if err != nil {
		return nil, errors.Join(err, t.Close())
	}
	return t, nil
}

// freshHeader begins a session.
func (t *talk) freshHeader(folder string) (session.Header, error) {
	id, err := t.machine.ids.New()
	return session.Header{Version: 3, ID: core.FormatID(id), Cwd: folder, CreatedAt: time.Now().UTC()}, err
}

// host is the rpc.Host of this program: the engine of this process, its own compaction and context control, and the tools of
// this machine.
//
// The rules:
//
//   - The settings give the catalogue and the tool host. The caller names one model of it, and brings the address and the key.
//     No key of the environment is used, so a run never pays with the key of somebody else.
//   - Nothing is looked for in the workspace, neither AGENTS.md nor skills: what the model is told comes from the caller.
//   - No session file is written. The caller asks for checkpoints.
type host struct {
	set  *config
	errs io.Writer
	parts
	// door stands in front of the link of a session. nil: the link itself. A test holds an event with it.
	door func(*rpc.Link) door
}

// About implements rpc.Host.
func (h *host) About() rpc.About {
	home, _ := os.UserHomeDir() // without one a path with ~ is refused
	return rpc.About{
		Version: protocolVersion(version), Env: h.set.Env, Home: home, Shell: h.set.Shell, Log: h.errs, Debug: h.set.debug,
	}
}

var threeNumbers = regexp.MustCompile(`^\d+\.\d+\.\d+([-+].*)?$`)

// protocolVersion returns the version in the form of the protocol: three numbers with an optional suffix. A build of a commit
// without a tag has only the name of the commit.
func protocolVersion(v string) string {
	if v = strings.TrimPrefix(v, "v"); threeNumbers.MatchString(v) {
		return v
	}
	return "0.0.0-" + v
}

// Open implements rpc.Host.
func (h *host) Open(ctx context.Context, c *rpc.Configure, link *rpc.Link) (rpc.Session, error) {
	if len(c.MCPServers) > 0 {
		return nil, errors.New("this program has no client for tool servers, so configure.mcp_servers must be empty")
	}
	m, ok := h.set.find(c.Provider, c.ModelID)
	if !ok {
		return nil, fmt.Errorf("the settings have no model %q of %q", c.ModelID, c.Provider)
	}
	var to door = link
	if h.door != nil {
		to = h.door(link)
	}
	t, err := h.openTalk(to, *c, h.set, m, true)
	if err != nil {
		return nil, err
	}
	system, err := systemText(c.Tools, c.Workspace, instructions{})
	if err == nil {
		t.texts = []string{system}
		var header session.Header
		if header, err = t.freshHeader(c.Workspace); err == nil {
			err = t.Replace(ctx, header, nil)
		}
	}
	if err != nil {
		return nil, errors.Join(err, t.Close())
	}
	return t, nil
}

// serveManaged is the command rpc -managed.
func serveManaged(ctx context.Context, cfg config, in io.Reader, out, errs io.Writer) error {
	return rpc.Serve(ctx, in, out, &host{set: &cfg, errs: errs, parts: onThisMachine})
}
