// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

package saving

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// trimLines is the longest output, in lines, that is not cut by lines.
	trimLines = 60
	// trimTail is how many lines at the end always stay: most tools sum up there.
	trimTail = 20
	// trimErrors is how many error lines before the tail stay, the first ones.
	trimErrors = 30
	// trimBytes is the longest output, in bytes, whose lines are not cut.
	trimBytes = 16 << 10
)

// errorLine matches a line that reports a problem in the output of compilers, test runners,
// package managers and shells.
const errorLine = `(?i)\b(?:errors?|fail(?:s|ed|ing|ures?)?|fatal|panic(?:ked)?|exception|traceback|abort(?:ed)?|` +
	`denied|refused|cannot|can't|unable to|not found|no such file|segmentation fault|warning|not ok)\b|\berr!|[✗✘×⨯]`

// isErrorLine reports whether a line reports a problem.
func (s *Saver) isErrorLine(line string) bool {
	if s.errors == nil {
		s.errors = regexp.MustCompile(errorLine)
	}
	return s.errors.MatchString(line)
}

// trim cuts a long output. Of more than 60 lines, the error lines and the last 20 lines stay,
// with a mark for every gap. When what stays is still longer than 16 KiB, the middle of its
// longest lines goes too. The first line of the result says what was cut and where the whole
// output is; without such a place, or when nothing is saved, the output stays as it is.
func (s *Saver) trim(body []byte, full string) ([]byte, bool) {
	if full == "" {
		return body, false
	}
	text := string(body)
	lines := strings.Split(text, "\n")
	head := ""
	if len(lines) > trimLines {
		head, lines = s.errorsAndTail(lines, full)
	}
	lines, dropped := cutLongLines(lines)
	if head == "" {
		if dropped == 0 {
			return body, false
		}
		head = fill(textTrimmedBytes, "kept", strconv.Itoa(len(text)-dropped), "total", strconv.Itoa(len(text)), "full", full)
	}
	trimmed := head + "\n" + strings.Join(lines, "\n")
	if s.count(trimmed) >= s.count(text) {
		return body, false
	}
	return []byte(trimmed), true
}

// errorsAndTail returns the lines that stay of a long output, and the line that says so.
func (s *Saver) errorsAndTail(lines []string, full string) (head string, kept []string) {
	tail := len(lines) - trimTail
	errors, more, next := 0, 0, 0
	gap := func(to int) {
		if to > next {
			kept = append(kept, gapMark(to-next, "line"))
		}
	}
	for i, line := range lines[:tail] {
		if !s.isErrorLine(line) {
			continue
		}
		if errors == trimErrors {
			more++
			continue
		}
		gap(i)
		kept = append(kept, line)
		errors, next = errors+1, i+1
	}
	gap(tail)
	kept = append(kept, lines[tail:]...)

	moreErrors := ""
	if more > 0 {
		moreErrors = fill(textMoreErrorLines, "count", strconv.Itoa(more))
	}
	return fill(textTrimmedLines,
		"kept", strconv.Itoa(errors+trimTail), "total", strconv.Itoa(len(lines)),
		"errors", plural(errors, "error line"), "more", moreErrors,
		"tail", strconv.Itoa(trimTail), "full", full), kept
}

// gapMark stands where something was left out.
func gapMark(n int, unit string) string {
	return fill(textGap, "count", strconv.Itoa(n), "unit", unitOf(n, unit))
}

// cutLongLines takes the middle out of the longest lines when all lines together are longer
// than trimBytes. Short lines stay whole, and the long ones share what these leave of
// trimBytes. dropped is how many bytes were left out.
func cutLongLines(lines []string) (out []string, dropped int) {
	total := len(lines) - 1
	for _, line := range lines {
		total += len(line)
	}
	if total <= trimBytes {
		return lines, 0
	}
	limit := lineLimit(lines)
	out = make([]string, len(lines))
	for i, line := range lines {
		out[i] = line
		if len(line) <= limit {
			continue
		}
		from, to := limit/2, len(line)-(limit-limit/2)
		for from > 0 && !utf8.RuneStart(line[from]) {
			from--
		}
		for to < len(line) && !utf8.RuneStart(line[to]) {
			to++
		}
		if mark := gapMark(to-from, "byte"); len(mark) < to-from {
			out[i] = line[:from] + mark + line[to:]
			dropped += to - from
		}
	}
	return out, dropped
}

// lineLimit returns the largest number of bytes a line may keep so that all lines together,
// without their line ends, fit into trimBytes. It is the length of the longest line when they
// fit as they are.
func lineLimit(lines []string) int {
	lengths := make([]int, len(lines))
	for i, line := range lines {
		lengths[i] = len(line)
	}
	slices.Sort(lengths)
	left := trimBytes
	for i, n := range lengths {
		// The lines before this one stay whole; this one and the longer ones share the rest.
		if share := left / (len(lengths) - i); n > share {
			return share
		}
		left -= n
	}
	return lengths[len(lengths)-1]
}
