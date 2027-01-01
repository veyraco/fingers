package prompt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// toy is a request family whose bytes a person can read: one line for each tool, part, block and mark.
type toy struct {
	dialect.Family // the methods the builder must not call

	mu       sync.Mutex
	prefixes int // calls of EncodePrefix
	pieces   int // calls of EncodePiece
}

var errToy = errors.New("the toy family refuses this")

func mark(life time.Duration) string { return fmt.Sprintf("[mark %s]\n", life) }

func (f *toy) EncodePrefix(parts dialect.StableParts, tools []dialect.ToolDef, m dialect.ModelRecord) (dialect.Prefix, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prefixes++
	var b bytes.Buffer
	for _, t := range tools {
		fmt.Fprintf(&b, "tool %s deferred=%t\n", t.Name, t.Deferred)
	}
	at := -1
	for i := 0; i <= len(parts.Parts); i++ {
		if i == parts.Shared && m.CacheMarks {
			b.WriteString(mark(parts.MarkLife))
			at = b.Len()
		}
		if i < len(parts.Parts) {
			b.WriteString(string(parts.Parts[i].Text) + "\n")
		}
	}
	return dialect.Prefix{
		Family: "toy", Bytes: b.Bytes(), Mark: at, Offsets: []int{0}, MovingMark: m.CacheMarks, Hash: sha256.Sum256(b.Bytes()),
	}, nil
}

func (f *toy) EncodePiece(b dialect.Block) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pieces++
	if string(b.Text) == "refuse" {
		return nil, errToy
	}
	out := fmt.Sprintf("<%d>%s", b.Kind, b.Text)
	for _, p := range b.Content {
		out += fmt.Sprintf(" %s%s", p.Text, p.Image.Data)
	}
	for _, p := range b.Parts {
		out += fmt.Sprintf(" %s%s", p.Text, p.CallID)
	}
	for _, r := range b.Results {
		out += fmt.Sprintf(" %s=%s", r.CallID, r.Body)
		for _, p := range r.Content {
			out += fmt.Sprintf("%s%s", p.Text, p.Image.Data)
		}
	}
	if out += "\n"; b.Mark {
		out += mark(b.MarkLife)
	}
	return []byte(out), nil
}

func (f *toy) Assemble(p dialect.Prefix, pieces [][]byte) dialect.Content {
	data := append(net.Buffers{p.Bytes}, pieces...)
	if p.MovingMark {
		data = append(data, []byte("[moving mark]"))
	}
	return dialect.Content{Sections: []dialect.Section{{Name: "all", Data: data}}}
}

func (f *toy) counts() (prefixes, pieces int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prefixes, f.pieces
}

// host is a definition reader and a tool gateway in memory.
type host struct {
	port.Definitions
	port.ToolGateway

	model     dialect.ModelRecord
	catalogue port.ToolCatalogue
	parts     map[[32]byte]dialect.StableParts
	fail      error
}

func (h *host) Model(context.Context, port.ManifestRef, port.ConnectionRef) (port.ModelRecord, error) {
	return h.model, h.fail
}

func (h *host) Parts(_ context.Context, m port.ManifestRef) (port.StableParts, error) {
	return h.parts[m.Hash], nil
}

func (h *host) Catalogue(context.Context, port.ManifestRef) (port.ToolCatalogue, error) {
	return h.catalogue, nil
}

func tools(names ...string) (out []dialect.ToolDef) {
	for _, name := range names {
		out = append(out, dialect.ToolDef{Name: name, Description: "about " + name, Schema: []byte(`{}`)})
	}
	return out
}

func partsOf(shared int, texts map[dialect.StableKind]string) dialect.StableParts {
	out := dialect.StableParts{Shared: shared}
	for kind := dialect.StableRules; kind <= dialect.StableAgent; kind++ {
		if text, ok := texts[kind]; ok {
			out.Parts = append(out.Parts, dialect.StablePart{Kind: kind, Text: []byte(text), Hash: sha256.Sum256([]byte(text))})
		}
	}
	out.Hash = hashOf(out.Parts)
	return out
}

// everyPart is a manifest of an organization with one text for each place in the order of FG17.
func everyPart(org string) dialect.StableParts {
	return partsOf(4, map[dialect.StableKind]string{
		dialect.StableRules: "rules", dialect.StablePersona: "persona", dialect.StableJob: "job",
		dialect.StableSkillIndex: "skill index", dialect.StableSkills: "skills of " + org, dialect.StableApps: "apps of " + org,
		dialect.StableOrganization: "organization " + org, dialect.StableWorkspace: "workspace of " + org,
		dialect.StableAgent: "agent of " + org,
	})
}

func newHost() *host {
	return &host{
		model: dialect.ModelRecord{
			Family: "toy", Model: "large", DeferredTools: true, CacheMarks: true, CacheDefault: 5 * time.Minute, CacheLong: time.Hour,
		},
		catalogue: port.ToolCatalogue{
			Core: tools("write", "bash"), Deferred: tools("notes", "mail"), Search: tools("search")[0], Run: tools("run")[0],
			Index: []byte("tool index"),
		},
		parts: map[[32]byte]dialect.StableParts{{1}: everyPart("A"), {2}: everyPart("B")},
	}
}

func newBuilder(h *host, maxBytes int64) (*Builder, *toy) {
	f := &toy{}
	return New(h, h, map[string]dialect.Family{"toy": f}, maxBytes), f
}

func manifest(n byte) port.ManifestRef {
	return port.ManifestRef{Org: core.OrgID{n}, Hash: [32]byte{n}}
}

func prefixOf(t *testing.T, b *Builder, n byte) *Prefix {
	t.Helper()
	p, err := b.Prefix(context.Background(), manifest(n), port.ConnectionRef{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func add(t *testing.T, ps *Pieces, blocks ...dialect.Block) {
	t.Helper()
	for _, b := range blocks {
		if err := ps.Add(b); err != nil {
			t.Fatal(err)
		}
	}
}

func say(kind dialect.BlockKind, text string) dialect.Block {
	return dialect.Block{Kind: kind, Text: []byte(text)}
}

// calls is an answer of the model of newHost that calls tools.
func calls(ids ...string) dialect.Block {
	b := dialect.Block{Kind: dialect.BlockAnswer, Author: dialect.Author{Family: "toy", Model: "large"}}
	for _, id := range ids {
		b.Parts = append(b.Parts, dialect.AnswerPart{Kind: dialect.AnswerToolCall, CallID: id})
	}
	return b
}

func results(ids ...string) dialect.Block {
	b := dialect.Block{Kind: dialect.BlockResults}
	for _, id := range ids {
		b.Results = append(b.Results, dialect.CallResult{CallID: id, Body: []byte("done")})
	}
	return b
}

// sent returns the bytes of a request.
func sent(c dialect.Content) string {
	var out strings.Builder
	for _, s := range c.Sections {
		for _, b := range s.Data {
			out.Write(b)
		}
	}
	return out.String()
}
