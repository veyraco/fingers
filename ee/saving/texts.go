// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

package saving

import (
	_ "embed" // for the texts
	"strconv"
	"strings"
	"unicode/utf8"
)

// The notes a model reads. All but the one of a superseded result are byte for byte as the old code wrote them. A {{name}} is filled once.
var (
	//go:embed texts/pruned_result.txt
	textPrunedResult string
	//go:embed texts/superseded_result.txt
	textSupersededResult string
	//go:embed texts/repeated_read.txt
	textRepeatedRead string
	//go:embed texts/trimmed_lines.txt
	textTrimmedLines string
	//go:embed texts/more_error_lines.txt
	textMoreErrorLines string
	//go:embed texts/trimmed_bytes.txt
	textTrimmedBytes string
	//go:embed texts/gap.txt
	textGap string
)

// fill fills the placeholders of a text: pairs is name, value, name, value. A value is never
// read again, so one that holds "{{" stays as it is.
func fill(text string, pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		pairs[i] = "{{" + pairs[i] + "}}"
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// plural returns "1 line" or "2 lines".
func plural(n int, unit string) string {
	return strconv.Itoa(n) + " " + unitOf(n, unit)
}

func unitOf(n int, unit string) string {
	if n == 1 {
		return unit
	}
	return unit + "s"
}

// displayPath returns a path as a note shows it: without the working directory in front.
func displayPath(path, workDir string) string {
	if workDir == "" {
		return path
	}
	if inside, ok := strings.CutPrefix(path, strings.TrimSuffix(workDir, "/")+"/"); ok {
		return inside
	}
	return path
}

// shorten puts a text on one line of at most limit characters.
func shorten(text string, limit int) string {
	line := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(line) <= limit {
		return line
	}
	return string([]rune(line)[:limit-1]) + "…"
}
