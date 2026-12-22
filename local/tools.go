package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// The limits of a call from the command line (docs/architecture/limits-and-clock.md).
const (
	maxLines      = 2000
	maxOutput     = 50 << 10
	maxImage      = 3_750_000
	fileTimeout   = 120_000 * time.Millisecond
	bashTimeout   = 2_147_483_647 * time.Millisecond
	grepLimit     = 100
	grepLineChars = 500
	findLimit     = 1000
	lsLimit       = 500

	// notesRoom is what the notes of a tool may take on top of maxOutput. They stand at the end of the
	// text, so a limit without this room would cut off what says that something was cut.
	notesRoom = 16 << 10
)

// The errors of the gateway and the broker.
var (
	// ErrNoSuchTool means that a call names none of the seven tools.
	ErrNoSuchTool = errors.New("local: there is no such tool")
	// ErrBadPlan means that a plan or a key is not one that this gateway and this run can have.
	ErrBadPlan = errors.New("local: this is not a planned call of the run")
)

// tool is one of the seven tools.
type tool struct {
	name    string
	effect  core.EffectKind
	timeout time.Duration
}

// tools are the seven tools, in the order the model gets them. The host remembers its calls only
// while it lives, so after its end nobody knows about a command that ran: bash must not run again then (FG32).
var tools = [...]tool{
	{"read", core.EffectReads, fileTimeout},
	{"bash", core.EffectNotRepeatable, bashTimeout},
	{"edit", core.EffectRepeatableWithKey, fileTimeout},
	{"write", core.EffectRepeatable, fileTimeout},
	{"grep", core.EffectReads, fileTimeout},
	{"find", core.EffectReads, fileTimeout},
	{"ls", core.EffectReads, fileTimeout},
}

// toolOf returns the tool of a name.
func toolOf(name string) (tool, error) {
	for _, t := range tools {
		if t.name == name {
			return t, nil
		}
	}
	return tool{}, fmt.Errorf("%w: %q", ErrNoSuchTool, name)
}

// limits returns the bounds of one call of the tool.
func (t tool) limits() limits {
	return limits{MaxBytes: maxOutput, MaxLines: maxLines, TimeoutMs: t.timeout.Milliseconds(), MaxImageBytes: maxImage}
}

// definition returns the tool as the model sees it, from the files of conformance/texts.
func (t tool) definition() port.ToolDef {
	number := strconv.Itoa
	fill := strings.NewReplacer(
		"{{shell_name}}", "bash",
		"{{max_lines}}", number(maxLines),
		"{{max_kib}}", number(maxOutput>>10),
		"{{grep_default_limit}}", number(grepLimit),
		"{{grep_max_line_chars}}", number(grepLineChars),
		"{{find_default_limit}}", number(findLimit),
		"{{ls_default_limit}}", number(lsLimit),
	)
	var schema bytes.Buffer
	if err := json.Compact(&schema, []byte(texts.Get("tools/"+t.name+"/schema.json"))); err != nil {
		panic(err) // the files are part of the program
	}
	return port.ToolDef{
		Name:        t.name,
		Description: fill.Replace(texts.Get("tools/" + t.name + "/description.txt")),
		Schema:      schema.Bytes(),
	}
}

// gateway offers the seven tools of one host to one run.
type gateway struct {
	runner    runner
	catalogue port.ToolCatalogue
}

// NewToolGateway returns the tool gateway of one run on this machine: the tools read, bash, edit, write,
// grep, find and ls (FG23, TS7), all of them in the core set. It has no grants and asks no person: whoever
// drives the run decides with a check of its own before each call.
//
// The keys of changing calls are honoured as docs/architecture/tools-and-changes.md asks of an owner: a
// call runs once per key, the same call again gets the first result, and a closed key is refused. The
// gateway remembers this for the time it lives, so a run has one gateway and keeps it.
//
// The catalogue is the same for every manifest. Its registry digest is the one a manifest of a local run
// names.
func NewToolGateway(th *ToolHost) port.ToolGateway {
	g := &gateway{runner: newRunner(th), catalogue: port.ToolCatalogue{Limits: map[string]port.ToolLimit{}}}
	digest := sha256.New()
	for _, t := range tools {
		def := t.definition()
		g.catalogue.Core = append(g.catalogue.Core, def)
		g.catalogue.Limits[t.name] = port.ToolLimit{MaxResultBytes: maxOutput + notesRoom, Timeout: t.timeout}
		fmt.Fprintf(digest, "%q %q %q %d\n", def.Name, def.Description, def.Schema, t.effect)
	}
	copy(g.catalogue.Registry[:], digest.Sum(nil))
	return g
}

// Catalogue implements port.ToolGateway. Every run may use every tool.
func (g *gateway) Catalogue(ctx context.Context, _ port.ManifestRef) (port.ToolCatalogue, error) {
	return g.catalogue, ctx.Err()
}

// Plan implements port.ToolGateway. It uses memory only.
func (g *gateway) Plan(ctx context.Context, _ port.RunContext, call port.ToolCall) (port.ToolPlan, error) {
	if err := ctx.Err(); err != nil {
		return port.ToolPlan{}, err
	}
	t, err := toolOf(call.Tool)
	if err != nil {
		return port.ToolPlan{}, err
	}
	canonical, err := core.CanonicalJSON(call.Arguments)
	if err != nil {
		return port.ToolPlan{}, err
	}
	if canonical[0] != '{' {
		return port.ToolPlan{}, fmt.Errorf("%w: they are no object", core.ErrBadJSON)
	}
	return port.ToolPlan{
		Tool:      t.name,
		Effect:    t.effect,
		Scope:     core.ScopeInside, // the host can be asked for the result by the key
		Target:    g.runner.target(t, canonical),
		Canonical: canonical,
		Digest:    core.DigestOf(t.name, canonical),
		Approval:  port.ApprovalNone,
		MaxBytes:  maxOutput + notesRoom,
	}, nil
}

// Execute implements port.ToolGateway.
func (g *gateway) Execute(ctx context.Context, rc port.RunContext, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error) {
	if err := checkKey(rc.Org, rc.Run, key); err != nil {
		return port.ToolResult{}, err
	}
	return g.runner.run(ctx, key, p)
}

// CloseKey implements port.ToolGateway.
func (g *gateway) CloseKey(ctx context.Context, rc port.RunContext, name string, key core.ToolKey) (port.CloseOutcome, error) {
	if err := checkKey(rc.Org, rc.Run, key); err != nil {
		return port.CloseOutcome{}, err
	}
	t, err := toolOf(name)
	if err != nil {
		return port.CloseOutcome{}, err
	}
	if !t.effect.Changes() {
		return port.CloseOutcome{}, fmt.Errorf("%w: %s changes nothing, so nobody keeps its key", ErrBadPlan, name)
	}
	return g.runner.close(ctx, key)
}

// checkKey refuses a key that cannot be one of the run.
func checkKey(org core.OrgID, run core.RunID, key core.ToolKey) error {
	if key.Org != org || key.Run != run || key.Run.IsZero() || key.Epoch == 0 || key.Turn == 0 || key.Call == 0 {
		return fmt.Errorf("%w: %s is no key of run %s", ErrBadPlan, key, run)
	}
	return nil
}

// runner runs planned calls on a host and keeps the keys of the changing ones: it is the owner of the
// seven tools (FG32, FG59). It holds the results of all changing calls of its run, which are texts within the
// limits above; the results of reading calls, which can be pictures, are not kept.
type runner struct {
	host *ToolHost
	keys *ledger
}

// ledger is what became of the changing calls.
type ledger struct {
	mu    sync.Mutex
	rows  map[core.ToolKey]*row
	reads map[core.ToolKey]core.Digest // the reading calls
}

// row is one key. A row without done is a key that was closed before a call came.
type row struct {
	digest core.Digest
	done   chan struct{} // closed when the call has ended
	result port.ToolResult
	err    error // set when nobody knows what became of the call
}

func newRunner(th *ToolHost) runner {
	return runner{host: th, keys: &ledger{rows: map[core.ToolKey]*row{}, reads: map[core.ToolKey]core.Digest{}}}
}

// target names what a call changes: the file, or the workspace for a command, which can change anything
// in it. A command itself does not become a name, because it can hold a secret.
func (r runner) target(t tool, canonical []byte) string {
	switch t.name {
	case "bash":
		return r.host.cwd
	case "edit", "write":
		var args struct {
			Path any `json:"path"`
		}
		_ = json.Unmarshal(canonical, &args) // it is an object
		path, _ := args.Path.(string)
		return path
	}
	return ""
}

// run runs one planned call.
func (r runner) run(ctx context.Context, key core.ToolKey, p port.ToolPlan) (port.ToolResult, error) {
	t, err := toolOf(p.Tool)
	if err != nil {
		return port.ToolResult{}, err
	}
	if p.Digest != core.DigestOf(p.Tool, p.Canonical) || p.Effect != t.effect {
		return port.ToolResult{}, fmt.Errorf("%w: %s", ErrBadPlan, p.Tool)
	}
	if !t.effect.Changes() {
		// The host takes another call under a known id as a fault and would have to be ended.
		r.keys.mu.Lock()
		first, known := r.keys.reads[key]
		if !known {
			r.keys.reads[key] = p.Digest
		}
		r.keys.mu.Unlock()
		if known && first != p.Digest {
			return port.ToolResult{Status: port.ToolDigestMismatch, Label: port.LabelInside}, nil
		}
		return r.ask(ctx, key, t, p)
	}

	r.keys.mu.Lock()
	first, known := r.keys.rows[key]
	if !known {
		first = &row{digest: p.Digest, done: make(chan struct{})}
		r.keys.rows[key] = first
	}
	r.keys.mu.Unlock()
	switch {
	case !known:
	case first.done == nil:
		return port.ToolResult{Status: port.ToolKeyClosed, Label: port.LabelInside}, nil
	case first.digest != p.Digest:
		return port.ToolResult{Status: port.ToolDigestMismatch, Label: port.LabelInside}, nil
	default:
		if err := first.wait(ctx); err != nil {
			return port.ToolResult{}, err
		}
		again := first.result
		if again.Status == port.ToolOK { // a failure stays one: the model must not read it as a success
			again.Status = port.ToolReplayed
		}
		return again, first.err
	}

	first.result, first.err = r.ask(ctx, key, t, p)
	if errors.Is(first.err, ErrNotSent) { // the key is as new
		r.keys.mu.Lock()
		delete(r.keys.rows, key)
		r.keys.mu.Unlock()
	}
	close(first.done)
	return first.result, first.err
}

// wait waits for the end of the call.
func (r *row) wait(ctx context.Context) error {
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// close says what became of a key, and closes one that no call came with. A call that still runs is
// awaited: its end is the only true answer.
func (r runner) close(ctx context.Context, key core.ToolKey) (port.CloseOutcome, error) {
	for {
		r.keys.mu.Lock()
		first, known := r.keys.rows[key]
		if !known {
			r.keys.rows[key] = &row{}
		}
		r.keys.mu.Unlock()
		if !known || first.done == nil {
			return port.CloseOutcome{State: port.CloseRefused}, nil
		}
		if err := first.wait(ctx); err != nil {
			return port.CloseOutcome{}, err
		}
		switch {
		case first.err == nil:
			return port.CloseOutcome{State: port.CloseDone, Result: first.result}, nil
		case !errors.Is(first.err, ErrNotSent):
			return port.CloseOutcome{State: port.CloseUnknown}, nil
		}
		// The call never ran and its row is gone: close the key now.
	}
}

// ask sends a call to the host and turns its answer into a result.
func (r runner) ask(ctx context.Context, key core.ToolKey, t tool, p port.ToolPlan) (port.ToolResult, error) {
	a, err := r.host.call(ctx, key.String(), t.name, p.Canonical, t.limits())
	if err != nil {
		return port.ToolResult{}, err
	}
	// What a file or a command says can come from anywhere, so none of it may give the model orders.
	out := port.ToolResult{Status: port.ToolOK, Label: port.LabelOutsideContent, Truncated: a.Truncated}
	if a.Status == "error" {
		out.Status = port.ToolError
	}
	out.Body = []byte(a.Text)
	if limit := maxOutput + notesRoom; len(out.Body) > limit {
		for limit > 0 && !utf8.RuneStart(out.Body[limit]) {
			limit--
		}
		out.Body, out.Truncated = out.Body[:limit:limit], true
	}
	if len(a.Images) > 0 {
		if len(out.Body) > 0 {
			out.Content = append(out.Content, dialect.ContentPart{Kind: dialect.ContentText, Text: out.Body})
			out.Body = nil
		}
		for _, image := range a.Images {
			out.Content = append(out.Content, dialect.ContentPart{Kind: dialect.ContentImage, Image: dialect.ImageRef{
				MediaType: image.MediaType, Size: uint64(len(image.Data)), Hash: sha256.Sum256(image.Data), Data: image.Data,
			}})
		}
	}
	if a.Full != "" { // where the whole output is; the text names it for the model
		if a.Details == nil {
			a.Details = map[string]json.RawMessage{}
		}
		if a.Details["full"], err = json.Marshal(a.Full); err != nil {
			return port.ToolResult{}, err
		}
	}
	if len(a.Details) > 0 {
		if out.Details, err = json.Marshal(a.Details); err != nil {
			return port.ToolResult{}, err
		}
	}
	return out, nil
}
