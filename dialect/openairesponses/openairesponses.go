// Package openairesponses is the request family openai_responses (FG19, FP2).
package openairesponses

import (
	"errors"
	"net"

	"github.com/veyraco/fingers/dialect"
)

// Name is the name of the family (GR76).
const Name = "openai_responses"

// Family implements dialect.Family for openai_responses (FG19, FP2).
type Family struct{}

var (
	_ dialect.Family        = Family{}
	_ dialect.OptionChecker = Family{}
)

// ErrRequest is wrapped by every error of the encoders.
var ErrRequest = errors.New("openairesponses: cannot encode")

// Name returns "openai_responses".
func (Family) Name() string { return Name }

// EncodePrefix is not written yet.
func (Family) EncodePrefix(dialect.StableParts, []dialect.ToolDef, dialect.ModelRecord) (dialect.Prefix, error) {
	return dialect.Prefix{}, nil
}

// EncodePiece is not written yet.
func (Family) EncodePiece(dialect.Block) ([]byte, error) { return nil, nil }

// Assemble is not written yet.
func (Family) Assemble(dialect.Prefix, [][]byte) dialect.Content { return dialect.Content{} }

// Frame is not written yet.
func (Family) Frame(dialect.CallOptions, []byte, dialect.Content) net.Buffers { return nil }

// CheckOptions is not written yet.
func (Family) CheckOptions(dialect.CallOptions) error { return nil }

// NewReader is not written yet.
func (Family) NewReader(dialect.ModelRecord) dialect.StreamReader { return stub{} }

type stub struct{}

func (stub) Feed([]byte, func(dialect.Event)) error { return nil }
func (stub) Complete() bool                         { return false }
