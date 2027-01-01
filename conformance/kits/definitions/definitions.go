// Package definitions is the conformance kit for the source of definitions: the port.Definitions that a host gives the
// engine. The rules are in docs/architecture/turn.md, "What the source of the definitions must do"; the number of a
// finding is the number of the rule.
//
// Whether the source answers, and whether a definition can be read, is up to the host: the kit asks it to change that
// through the Subject, and skips the rules for which it cannot. Stopped is not looked at.
package definitions

import (
	"context"
	"errors"
	"reflect"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// Subject is the source under test.
type Subject struct {
	// Runtime gives the kit its time.
	Runtime core.Runtime
	// Connect returns the source as a new engine copy sees it, with nothing of it held from before.
	Connect func() port.Definitions
	// Manifest is a manifest that the source can read, and Connection a pair that it names.
	Manifest   port.ManifestRef
	Connection port.ConnectionRef
	// Other is a second manifest that names the pair too, of another release. Nil skips rule 4.
	Other *port.ManifestRef
	// SetAway makes the source that is behind every connection stop answering, or answer again. Nil skips rule 2.
	SetAway func(away bool)
	// SetUnreadable takes the definitions of a manifest away, or brings them back. Nil skips rules 3 and 4.
	SetUnreadable func(m port.ManifestRef, unreadable bool)
}

// Run plays every case against the subject and leaves its source as it found it.
func Run(ctx context.Context, s Subject) kits.Report {
	if s.Runtime == nil || s.Connect == nil || s.Manifest.Doc == nil {
		return kits.Unusable("it needs a runtime, a way to connect and a manifest")
	}
	away := kits.Case{Rule: 2, Name: "the source is away", Play: func(n *kits.Notes) { s.away(ctx, n) }}
	if s.SetAway == nil {
		away.Skip = "the subject cannot make the source go away"
	}
	unreadable := kits.Case{Rule: 3, Name: "a definition cannot be read", Play: func(n *kits.Notes) { s.unreadable(ctx, n) }}
	others := kits.Case{Rule: 4, Name: "another manifest", Play: func(n *kits.Notes) { s.others(ctx, n) }}
	if s.SetUnreadable == nil {
		unreadable.Skip = "the subject cannot take a definition away"
		others.Skip = unreadable.Skip
	} else if s.Other == nil {
		others.Skip = "the subject has one manifest"
	}
	return kits.Play([]kits.Case{
		{Rule: 1, Name: "the same answer", Play: func(n *kits.Notes) { s.same(ctx, n) }},
		away, unreadable, others,
	})
}

// answer is what the source said about one manifest.
type answer struct {
	parts           port.StableParts
	model           port.ModelRecord
	partsErr, noRec error
}

// ask asks a newly connected source about a manifest.
func (s Subject) ask(ctx context.Context, m port.ManifestRef) (a answer) {
	source := s.Connect()
	a.parts, a.partsErr = kits.Within(ctx, s.Runtime, kits.Patience, func(ctx context.Context) (port.StableParts, error) {
		return source.Parts(ctx, m)
	})
	a.model, a.noRec = kits.Within(ctx, s.Runtime, kits.Patience, func(ctx context.Context) (port.ModelRecord, error) {
		return source.Model(ctx, m, s.Connection)
	})
	return a
}

// read asks and notes it when the source does not answer with both.
func (s Subject) read(ctx context.Context, n *kits.Notes, m port.ManifestRef, when string) (answer, bool) {
	a := s.ask(ctx, m)
	if a.partsErr != nil || a.noRec != nil {
		n.Wrong("%s the parts are not to be had (%v) or the record is not (%v)", when, a.partsErr, a.noRec)
		return a, false
	}
	return a, true
}

// unchanged notes it when the source answers differently than before.
func (s Subject) unchanged(ctx context.Context, n *kits.Notes, before answer, when string) {
	a, ok := s.read(ctx, n, s.Manifest, when)
	if !ok {
		return
	}
	if !reflect.DeepEqual(a.parts, before.parts) {
		n.Wrong("%s the parts of the manifest are not what they were", when)
	}
	if !reflect.DeepEqual(a.model, before.model) {
		n.Wrong("%s the record of the model is not what it was", when)
	}
}

func (s Subject) same(ctx context.Context, n *kits.Notes) {
	if first, ok := s.read(ctx, n, s.Manifest, "at first"); ok {
		s.unchanged(ctx, n, first, "the second time")
	}
}

func (s Subject) away(ctx context.Context, n *kits.Notes) {
	first, ok := s.read(ctx, n, s.Manifest, "at first")
	if !ok {
		return
	}
	s.SetAway(true)
	a := s.ask(ctx, s.Manifest)
	s.SetAway(false)
	for _, got := range []struct {
		method string
		err    error
	}{{"Parts", a.partsErr}, {"Model", a.noRec}} {
		if _, ok := errors.AsType[port.ErrAway](got.err); !ok {
			n.Wrong("while the source is away %s says %v, not port.ErrAway", got.method, got.err)
		}
	}
	s.unchanged(ctx, n, first, "after the source came back")
}

func (s Subject) unreadable(ctx context.Context, n *kits.Notes) {
	first, ok := s.read(ctx, n, s.Manifest, "at first")
	if !ok {
		return
	}
	s.SetUnreadable(s.Manifest, true)
	a := s.ask(ctx, s.Manifest)
	s.SetUnreadable(s.Manifest, false)
	for _, got := range []struct {
		method string
		err    error
	}{{"Parts", a.partsErr}, {"Model", a.noRec}} {
		if _, ok := errors.AsType[port.ErrUnreadable](got.err); !ok {
			n.Wrong("for a definition that is gone %s says %v, not port.ErrUnreadable", got.method, got.err)
		}
	}
	s.unchanged(ctx, n, first, "after the definition came back")
}

func (s Subject) others(ctx context.Context, n *kits.Notes) {
	first, ok := s.read(ctx, n, *s.Other, "at first, for the other manifest,")
	if !ok {
		return
	}
	s.SetUnreadable(s.Manifest, true)
	defer s.SetUnreadable(s.Manifest, false)
	if a, ok := s.read(ctx, n, *s.Other, "while a definition of one manifest is gone, for another,"); ok &&
		!reflect.DeepEqual(a, first) {
		n.Wrong("a definition of one manifest that is gone changes what another one reads")
	}
}
