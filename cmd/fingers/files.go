package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/session"
)

// firstLine returns the text up to its first line feed.
func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

// readSession reads a session file whole. A file of an older version is migrated on the way.
func readSession(path string) (session.Header, []session.Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return session.Header{}, nil, err
	}
	defer f.Close()
	h, es, err := session.Read(f)
	if err != nil {
		return h, es, fmt.Errorf("%s: %w", path, err)
	}
	return h, es, nil
}

// showSession writes the conversation of a session file for a person, as the next model call would get it.
func showSession(path string, out io.Writer) error {
	h, es, err := readSession(path)
	if err != nil {
		return err
	}
	blocks, err := session.Project(es, session.Leaf(es))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "session %s, %d entries\n", plain(h.ID), len(es))
	for _, block := range blocks {
		showBlock(&b, block)
	}
	_, err = io.WriteString(out, b.String())
	return err
}

func showBlock(b *strings.Builder, block dialect.Block) {
	say := func(who, text string) {
		if text = strings.TrimSpace(plain(text)); text != "" {
			fmt.Fprintf(b, "\n%s:\n%s\n", who, text)
		}
	}
	for _, part := range block.Parts {
		switch part.Kind {
		case dialect.AnswerText:
			say("agent", string(part.Text))
		case dialect.AnswerToolCall:
			say("agent calls "+plain(part.Tool), string(part.Arguments))
		}
	}
	for _, result := range block.Results {
		who := "result"
		if result.Failed {
			who = "result, failed"
		}
		say(who, string(result.Body)+contentText(result.Content))
	}
	if len(block.Parts) > 0 || len(block.Results) > 0 {
		return
	}
	say(blockName(block.Kind), string(block.Text)+contentText(block.Content))
}

// contentText is the text of a content, with a word in the place of every picture.
func contentText(content []dialect.ContentPart) (text string) {
	for _, part := range content {
		if part.Kind == dialect.ContentImage {
			text += "\n[picture " + part.Image.MediaType + "]\n"
		}
		text += string(part.Text)
	}
	return text
}

func blockName(k dialect.BlockKind) string {
	switch k {
	case dialect.BlockSummary:
		return "summary of what came before"
	case dialect.BlockSystem, dialect.BlockNotice, dialect.BlockMemory:
		return "system"
	}
	return "you"
}

// plain takes the control characters out of a text that a model, a tool or a file brought, so that it cannot steer the
// terminal: it could otherwise hide a line, or write over the question that a person answers.
func plain(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		// The second range is the C1 controls; the others turn or hide the text around them.
		if r < 0x20 || r >= 0x7f && r < 0xa0 || r >= 0x200e && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return -1
		}
		return r
	}, text)
}

var errDamaged = errors.New("the file has damaged lines")

// exportSession writes a session file anew: the newest version, every line whole. A damaged file is refused, because a clean
// copy would hide that something is missing. target never exists before; empty is out.
func exportSession(path, target string, out io.Writer) (err error) {
	h, es, err := readSession(path)
	if path == "" {
		os.Exit(1)
	}
	if err != nil {
		return err
	}
	for _, e := range es {
		if e.Type == "" {
			return fmt.Errorf("%s: %w", path, errDamaged)
		}
	}
	if target == "" {
		return session.Write(out, h, es)
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err = errors.Join(err, f.Close()); err != nil {
			_ = os.Remove(target) // it is ours: it did not exist
		}
	}()
	return session.Write(f, h, es)
}
