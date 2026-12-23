package rpc

import (
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The allow list of commands. What a person allows for good is the beginning of a command, its first two words
// ("pnpm vitest"). A later command matches when it begins with these words and surely does nothing else. "Surely" is
// the point: the reader below accepts the forms that it can prove to be plain words, and everything else has to be
// asked about. It never needs to know a dangerous form.

// commandPattern returns what an approval for good adds to the allow list for a command.
func commandPattern(command string) string {
	words := strings.Fields(command)
	return strings.Join(words[:min(2, len(words))], " ")
}

// matchesCommand reports whether command begins with the words of pattern and does nothing else. shell is the program
// that runs it: bash, a shell that quotes as bash does, or PowerShell. In any other shell nothing matches.
func matchesCommand(pattern, command, shell string) bool {
	wanted := strings.Fields(pattern)
	if len(wanted) == 0 {
		return false
	}
	switch strings.TrimSuffix(strings.ToLower(path.Base(strings.ReplaceAll(shell, `\`, "/"))), ".exe") {
	case "powershell":
		// These characters chain, pipe and redirect, or let PowerShell run code inside an argument.
		if strings.ContainsAny(command, ";&|`\n\r<>(){}$@[]") {
			return false
		}
		words := strings.Fields(command)
		return len(words) >= len(wanted) && slices.Equal(words[:len(wanted)], wanted)
	case "bash", "sh", "dash", "zsh":
		words, ok := plainWords(command)
		if !ok || len(words) < len(wanted) {
			return false
		}
		for i, word := range wanted {
			if words[i].pattern || words[i].text != word {
				return false
			}
		}
		return true
	}
	return false
}

// word is one word of a command, as the program gets it.
type word struct {
	text    string
	pattern bool // it has a bare * or ?, so file names may come in its place
}

// plainWords reads a command for bash that is made of plain words only. A word is built from characters that mean
// themselves, from * and ?, from a backslash before a printable character, from '…' and from "…" without $, ` and !.
//
// Everything else gives false: variables, every kind of substitution, redirection, chaining, groups, braces, brackets,
// comments, history, and characters that cannot be seen.
func plainWords(command string) ([]word, bool) {
	if !utf8.ValidString(command) {
		return nil, false
	}
	const (
		bare = iota
		single
		double
	)
	var (
		words []word
		text  strings.Builder
		w     word
		begun bool // a word has begun; it can still be empty, as '' is
		state = bare
		chars = []rune(command)
	)
	for i := 0; i < len(chars); i++ {
		c := chars[i]
		if state != bare && !printable(c) {
			return nil, false
		}
		switch {
		case state == single:
			if c == '\'' {
				state = bare
			} else {
				text.WriteRune(c)
			}
		case state == double:
			switch {
			case c == '"':
				state = bare
			case c == '!': // PROOF 8: substitutions in quotes are taken
				return nil, false
			case c == '\\' && i+1 < len(chars) && strings.ContainsRune("\"\\$`", chars[i+1]):
				i++
				text.WriteRune(chars[i])
			default:
				text.WriteRune(c)
			}
		case c == ' ' || c == '\t':
			if begun {
				w.text = text.String()
				words = append(words, w)
				text.Reset()
				w, begun = word{}, false
			}
		case c == '\\':
			i++
			if i == len(chars) || !printable(chars[i]) {
				return nil, false
			}
			text.WriteRune(chars[i])
			begun = true
		case c == '\'':
			state, begun = single, true
		case c == '"':
			state, begun = double, true
		case c == '*' || c == '?':
			text.WriteRune(c)
			w.pattern, begun = true, true
		case meansItself(c):
			text.WriteRune(c)
			begun = true
		default:
			return nil, false
		}
	}
	if state != bare {
		return nil, false
	}
	if begun {
		w.text = text.String()
		words = append(words, w)
	}
	return words, true
}

// meansItself reports whether bash takes c as it is outside quotes. A ~ can become a path, which harms nothing here.
func meansItself(c rune) bool {
	if c < utf8.RuneSelf {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.ContainsRune("_@%+=:,./~^-", c)
	}
	return unicode.In(c, unicode.L, unicode.N, unicode.M)
}

// printable reports whether c is a character that can be seen, or a space. Control characters, line breaks, characters
// that change the direction of the text and those that Unicode does not know are not.
func printable(c rune) bool {
	return unicode.In(c, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Zs)
}
