package engine

import (
	"context"
	"errors"
	"io"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

const (
	readBuffer = 32 << 10
	// answerRoom is what the largest answer leaves free in its journal entry for the plans of the calls and the notices.
	answerRoom = 128 << 10
)

var (
	errBrokenStream = errors.New("engine: the stream of the answer broke")
	errAnswerSize   = errors.New("engine: the answer is too large for one journal entry")
)

// reply is a model step that began to answer.
type reply struct {
	id     string
	author dialect.Author
	stream port.StepStream // nil when the step failed before it answered
	reader dialect.StreamReader
	left   []string // what Event.LeftOut says about the request of this step
	sent   sent
}

// sent is where the request of a model step went. The run may go on to another connection before the answer is taken
// back.
type sent struct {
	conn  port.ConnectionRef
	model string
}

// answer is one answer of the model while its turn lasts.
type answer struct {
	id     string
	author dialect.Author
	parts  []dialect.AnswerPart // a call that was not finished is not among them once the answer is read (DV-17)
	halves int                  // the calls that were not finished
	stop   dialect.StopReason
	fault  error // why the answer counts as failed; nothing of it is kept then

	counted  dialect.Usage   // what the provider said inside the stream
	usage    port.Usage      // the count of record
	recorded bool            // journal write 1 is done
	have     map[uint16]bool // the calls that got their result before the run was resumed, by number
	begun    bool            // the events know the message
	gone     bool            // it was withdrawn
	left     []string        // the settings that the request of the step went without (Event.LeftOut)
	sent     sent            // where the request of the step went
	host     uint32          // not zero: no model gave the answer; the number of the host's move
	bytes    int
	at       []int  // the place in parts of each call, by the index the reader gave it
	closed   []bool // by the same index: the call was finished
}

func (a *answer) failed() bool { return a.fault != nil }

// cut reports whether a limit ended the answer. Its calls may be wrong and do not run (GR670).
func (a *answer) cut() bool {
	return a.stop == dialect.StopMaxOutput || a.stop == dialect.StopTimeLimit
}

func (a *answer) block() *dialect.Block {
	return &dialect.Block{Kind: dialect.BlockAnswer, Parts: a.parts, Author: a.author}
}

// callIDs returns the provider's ids of the calls, in order.
func (a *answer) callIDs() []string {
	ids := []string{}
	for _, p := range a.parts {
		if p.Kind == dialect.AnswerToolCall {
			ids = append(ids, p.CallID)
		}
	}
	return ids
}

// settle says what the provider's reason to stop makes of a whole answer (GR645). After its own end and its calls the
// calls run; after a limit they are skipped; after any other reason none is handed on, because the provider says that it
// did not mean them.
func (a *answer) settle() (dialect.StopReason, error) {
	switch a.stop {
	case dialect.StopEnd, dialect.StopToolCalls, dialect.StopMaxOutput, dialect.StopTimeLimit:
	case dialect.StopRefused, dialect.StopOther:
		text := a.parts[:0:0]
		for _, p := range a.parts {
			if p.Kind != dialect.AnswerToolCall {
				text = append(text, p)
			}
		}
		a.parts, a.halves = text, 0
	case dialect.StopWindow:
		return a.stop, port.ErrTooLong{Started: true}
	default:
		return dialect.StopFailed, errors.New("engine: the provider took its answer back")
	}
	return a.stop, nil
}

// read reads the stream to its end: the count comes behind the reason to stop. Whatever goes wrong is in a.fault.
func (l *loop) read(a *answer, r reply) {
	defer r.stream.Close()
	buffer := make([]byte, readBuffer)
	stop := dialect.StopReason(0)
	take := func(e dialect.Event) {
		if e.Kind == dialect.EventStop {
			stop = e.Stop
		}
		l.take(a, e)
	}
	for a.fault == nil {
		n, err := r.stream.Read(buffer)
		if n > 0 {
			if fault := r.reader.Feed(buffer[:n], take); fault != nil {
				a.fault = fault
				break
			}
		}
		switch {
		case a.bytes > journal.MaxEntryBytes-answerRoom:
			a.fault = errAnswerSize
		case err == nil:
			continue
		case isA[port.ErrCut](err): // an end by a limit, whatever the provider had said up to then
			a.stop = dialect.StopTimeLimit
			a.count(r.stream)
			a.leaveHalves()
			return
		case errors.Is(err, context.Canceled):
			a.stop, a.fault = dialect.StopCancelled, err // by the other side; a stop of the run is looked at later
		case errors.Is(err, io.EOF) && r.reader.Complete():
			a.stop = stop
			a.count(r.stream)
			a.leaveHalves()
			return
		case errors.Is(err, io.EOF):
			a.fault = errBrokenStream
		default:
			a.fault = err
		}
	}
	if a.stop != dialect.StopCancelled {
		a.stop = dialect.StopFailed
	}
	a.leaveHalves()
}

// count takes the count of record from the end of the stream, or what the provider said inside it when there is none.
func (a *answer) count(s port.StepStream) {
	usage, ok := s.Usage()
	if !ok {
		usage = port.Usage{
			Input: a.counted.Input, CachedInput: a.counted.CachedInput, CacheWrite: a.counted.CacheWrite,
			Output: a.counted.Output, Estimated: true,
		}
	}
	a.usage = usage
}

// take adds one event of the stream to the answer. The bytes of the event are valid only here.
func (l *loop) take(a *answer, e dialect.Event) {
	a.bytes += len(e.Text) + len(e.Opaque)
	at := -1
	switch e.Kind {
	case dialect.EventTextDelta:
		if at = len(a.parts) - 1; at < 0 || a.parts[at].Kind != dialect.AnswerText {
			at = a.part(dialect.AnswerPart{Kind: dialect.AnswerText})
		}
		a.parts[at].Text = append(a.parts[at].Text, e.Text...)
	case dialect.EventReasoning:
		at = a.reasoning(e)
	case dialect.EventToolCallStart:
		at = a.part(dialect.AnswerPart{
			Kind: dialect.AnswerToolCall, CallID: string(e.CallID), Tool: string(e.Tool), Namespace: string(e.Namespace),
		})
		for len(a.at) <= e.Index {
			a.at, a.closed = append(a.at, -1), append(a.closed, false)
		}
		a.at[e.Index] = at
	case dialect.EventToolCallArgs:
		if at = a.call(e.Index); at >= 0 {
			a.parts[at].Arguments = append(a.parts[at].Arguments, e.Text...)
		}
	case dialect.EventToolCallEnd:
		if a.call(e.Index) >= 0 {
			a.closed[e.Index] = true
		}
	case dialect.EventUsage:
		a.counted = e.Usage
	}
	if at < 0 || len(e.Text) == 0 && e.Kind != dialect.EventToolCallStart {
		return
	}
	l.begun(a)
	l.emit(Event{
		Kind: EventMessageUpdate, Message: a.id, Part: at, PartKind: a.parts[at].Kind, Text: e.Text, Call: a.parts[at].CallID,
	})
}

func (a *answer) part(p dialect.AnswerPart) int {
	a.parts = append(a.parts, p)
	return len(a.parts) - 1
}

func (a *answer) call(index int) int {
	if index < 0 || index >= len(a.at) {
		return -1
	}
	return a.at[index]
}

// reasoning adds a piece of reasoning. What a provider wants back can come right behind the text it belongs to, or at the
// end of the whole answer; it then belongs to the first reasoning that has none.
func (a *answer) reasoning(e dialect.Event) int {
	last := len(a.parts) - 1
	open := last >= 0 && a.parts[last].Kind == dialect.AnswerReasoning && !a.parts[last].Redacted && len(a.parts[last].Opaque) == 0
	at := last
	switch {
	case e.Redacted || !open && len(e.Text) > 0:
		at = a.part(dialect.AnswerPart{Kind: dialect.AnswerReasoning, Redacted: e.Redacted})
	case !open:
		at = -1
		for i, p := range a.parts {
			if p.Kind == dialect.AnswerReasoning && !p.Redacted && len(p.Opaque) == 0 {
				at = i
				break
			}
		}
		if at < 0 {
			at = a.part(dialect.AnswerPart{Kind: dialect.AnswerReasoning})
		}
	}
	a.parts[at].Text = append(a.parts[at].Text, e.Text...)
	a.parts[at].Opaque = append(a.parts[at].Opaque, e.Opaque...)
	return at
}

// leaveHalves drops the calls that the answer did not finish. The reader never ends such a call (DV-17).
func (a *answer) leaveHalves() {
	open := map[int]bool{}
	for index, at := range a.at {
		if at >= 0 && !a.closed[index] {
			open[at] = true
		}
	}
	if len(open) == 0 {
		return
	}
	whole := make([]dialect.AnswerPart, 0, len(a.parts)-len(open))
	for i, p := range a.parts {
		if !open[i] {
			whole = append(whole, p)
		}
	}
	a.parts, a.halves = whole, len(open)
}
