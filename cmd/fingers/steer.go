package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/session"
)

// Steering in chat (FX-150): what a person types while a run is active goes into that run before its next model call.
//
// The rules:
//
//   - One task reads the lines, so a line is either the answer to the open question or a message, never both.
//   - A line answers a question only when it was read from the input after the question was shown. One typed earlier steers.
//   - A line that was taken and is not in the conversation when the run is over is told as not sent. None is lost in silence.
//   - The line that adds a picture is a command: it answers no question and does not steer. A run is steered with text only, so
//     the message that has the picture waits for the end of the run.

// question is an open question for a yes of a routed terminal.
type question struct {
	after  uint64      // the lines up to this one were there before the question
	answer chan string // closed when no answer can come any more
}

// askRouted shows a question and waits for the line that chat hands to it.
func (t *terminal) askRouted(ctx context.Context, shown string, args ...any) (yes bool, err error) {
	q := &question{answer: make(chan string, 1)}
	t.mu.Lock()
	if t.gone {
		t.mu.Unlock()
		return false, nil
	}
	fmt.Fprintf(t.errs, shown, args...)
	q.after, t.question = t.person.read.Load(), q
	t.mu.Unlock()
	select {
	case <-ctx.Done():
		t.mu.Lock()
		t.question = nil
		t.mu.Unlock()
		t.say("\n")
		return false, ctx.Err()
	case line, ok := <-q.answer:
		return ok && t.decide(line), nil
	}
}

// answer gives the line with this number to the open question, when there is one that was shown before the line was read.
func (t *terminal) answer(line string, number uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	q := t.question
	if q == nil || number <= q.after {
		return false
	}
	t.question = nil
	q.answer <- line
	return true
}

// noAnswer says that the input has ended: the open question and every later one is a no.
func (t *terminal) noAnswer() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gone = true
	if t.question != nil {
		close(t.question.answer)
		t.question = nil
	}
}

func (t *terminal) notSent(line string) {
	if strings.TrimSpace(line) != "" {
		t.say("fingers: not sent: %s\n", visible(line))
	}
}

// unread takes the lines that wait to be read, without waiting for more.
func unread(from *typed) (lines []string) {
	for {
		select {
		case line, ok := <-from.lines:
			if !ok {
				return lines
			}
			lines = append(lines, line)
		default:
			return lines
		}
	}
}

// converse gives the agent one message and reads what is typed until its run is over. It returns the messages that wait for the
// end of the run: they are the next ones. received counts the lines that chat has read, held keeps the pictures of the next.
func (t *terminal) converse(
	ctx context.Context, agent *talk, lines *typed, first chatMessage, received *uint64, held *attachments,
) (later []chatMessage, err error) {
	_, before := agent.Snapshot()
	err = agent.Send(ctx, rpc.Message{
		Mode: rpc.Prompt, Text: first.text, Images: first.images,
		Accepted: func(rpc.Disposition, *rpc.Memory) *rpc.Memory { return nil },
	})
	if err != nil {
		return nil, err
	}
	taken := []string{first.text}
	settled, input := agent.settled(), lines.lines
	for running := true; running; {
		select {
		case <-settled:
			running = false
		case <-ctx.Done():
			err, running = agent.Abort(context.Background()), false
		case line, ok := <-input:
			if !ok {
				input = nil // the end of the input; chat sees it after the run
				t.noAnswer()
				continue
			}
			*received++
			switch {
			case held.take(line):
			case t.answer(line, *received), strings.TrimSpace(line) == "":
			case len(later) == 0 && len(held.images) == 0 && agent.steerTyped(line):
				taken = append(taken, line)
				t.say("[taken: it goes to the agent before its next model call]\n")
			default:
				message := held.message(line)
				if len(message.images) > 0 {
					t.say("[a message with a picture does not steer: it goes as a message of its own after this run]\n")
				}
				later = append(later, message)
			}
		}
	}
	_, after := agent.Snapshot()
	there := userTexts(after[len(before):])
	for _, line := range taken {
		if i := slices.Index(there, line); i >= 0 {
			there = slices.Delete(there, i, i+1)
		} else {
			t.notSent(line)
		}
	}
	return later, err
}

// steerTyped gives a typed line to the active run. Without one it does nothing and returns false: the line is the next message.
func (t *talk) steerTyped(text string) bool {
	t.mu.Lock()
	run := t.run
	if run == nil {
		t.mu.Unlock()
		return false
	}
	t.queue.Steering = append(slices.Clip(t.queue.Steering), text)
	t.mu.Unlock()
	t.tellQueue()
	t.handOver(run)
	return true
}

// userTexts returns the texts of the messages of the person among these entries.
func userTexts(entries []session.Entry) (texts []string) {
	for _, e := range entries {
		var entry struct {
			Message struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(e.Raw, &entry) != nil || entry.Message.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(entry.Message.Content, &text) != nil {
			text = answerText(entry.Message.Content)
		}
		texts = append(texts, text)
	}
	return texts
}
