package main

import "testing"

func TestDocsPassesDocumentedContracts(t *testing.T) {
	src := `// Package port is the contract.
package port

import "context"

// Store is the journal store (FG36).
type Store interface {
	Append(ctx context.Context) error
}

// Position and kind of an entry.
type (
	// Pos is a journal position (FG27, FG29).
	Pos struct{ Epoch, Number uint32 }

	// Kind is the kind of an entry (FG27).
	Kind uint8

	hidden struct{}
)

// The kinds of entries.
const (
	KindOpen Kind = 1
	KindAnswer Kind = 2
)

const (
	// Limit is the largest entry.
	Limit = 1 << 20
	Other = 2 // the other one
	inner = 3
)

// ErrFenced is returned by a fenced statement.
var ErrFenced error

// ToolDef is the definition of a tool as the model sees it (FG19).
type ToolDef = Kind

// String returns the name.
func (k Kind) String() string { return "" }

// Parse reads a kind (RFC 8785).
func Parse[T ~uint8](s string) T { return 0 }

func (h hidden) Exported() {}

func (h *hidden) Also() {}

func helper() {}

// List is a list (S-047).
type List[T any] struct{ items []T }

// Len returns the length.
func (l *List[T]) Len() int { return len(l.items) }
`
	got, err := checkDocs(tree("port/a.go", src))
	wantFindings(t, got, err)
}

func TestDocsNeedsADecisionOnEveryExportedType(t *testing.T) {
	src := `package core

type Bare struct{}

// Plain has a comment that names nothing.
type Plain struct{}

// Job is built by job FX-02 and holds 256 bytes of SHA256 in UTF-16.
type Job struct{}

// Coded carries out FG29.
type Coded struct{}

type (
	// Grouped has no code either.
	Grouped int

	Silent int
)

// The comment of a group is not the comment of its types (FG1).
type (
	First  int
	Second int
)
`
	got, err := checkDocs(tree("core/a.go", src))
	wantFindings(t, got, err,
		"core/a.go:3: exported type Bare has no comment",
		"core/a.go:6: the comment of type Plain names no decision code",
		"core/a.go:9: the comment of type Job names no decision code",
		"core/a.go:16: the comment of type Grouped names no decision code",
		"core/a.go:18: exported type Silent has no comment",
		"core/a.go:23: exported type First has no comment",
		"core/a.go:24: exported type Second has no comment",
	)
}

func TestDocsNeedsACommentOnEveryExportedName(t *testing.T) {
	src := `package core

func Open() {}

type t struct{}

// T is exported (FG1).
type T struct{}

func (T) Method() {}

func (*T) Pointer() {}

func (t) Hidden() {}

const Loose = 1

var (
	A, b = 1, 2
	c    = 3
)
`
	got, err := checkDocs(tree("core/a.go", src))
	wantFindings(t, got, err,
		"core/a.go:3: exported function Open has no comment",
		"core/a.go:10: exported function Method has no comment",
		"core/a.go:12: exported function Pointer has no comment",
		"core/a.go:16: exported const Loose has no comment",
		"core/a.go:19: exported var A has no comment",
	)
}

func TestDocsChecksOnlyContractFiles(t *testing.T) {
	src := "package x\n\ntype Bare struct{}\n\nfunc Open() {}\n"
	for _, path := range []string{"engine/turn.go", "journal/fold.go", "core/ids_test.go", "port/x_test.go", "cmd/fingers-dev/main.go", "ci/repocheck/main.go"} {
		got, err := checkDocs(tree(path, src))
		if err != nil || len(got) != 0 {
			t.Errorf("%s: err %v, findings:\n%s", path, err, texts(got))
		}
	}
	for _, path := range []string{"core/ids.go", "port/model.go", "port/sub/x.go", "journal/api.go", "runstate/api.go", "dialect/api.go", "sandbox/api.go"} {
		got, err := checkDocs(tree(path, src))
		if err != nil || len(got) != 2 {
			t.Errorf("%s: err %v, got %d findings, want 2:\n%s", path, err, len(got), texts(got))
		}
	}
}

func TestDecisionCode(t *testing.T) {
	named := []string{
		"FG29", "the rule (FG4).", "RC116", "S-047", "T16 to T19", "W10", "K7", "GR58, FP4", "OP4", "AD20",
		"RFC 8785", "MT4", "BM32", "NR13", "U81", "A12", "WD214", "TL18", "AS9", "C22",
	}
	for _, text := range named {
		if !decisionCode.MatchString(text) {
			t.Errorf("%q should name a decision", text)
		}
	}
	unnamed := []string{
		"", "job FX-02", "FX-01", "SHA256", "AES-256-GCM", "UTF-16", "HTTP/2", "UUIDv7", "1 MiB", "FG", "RFC 87",
		"x86_64", "fg29", "XFG29", "FG29x", "v1", "TS5", "S047", "RC1160",
	}
	for _, text := range unnamed {
		if decisionCode.MatchString(text) {
			t.Errorf("%q should not name a decision", text)
		}
	}
}
