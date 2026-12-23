package rpc

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func stateOf(text string) fileState {
	return fileState{exists: true, counted: true, text: text, size: int64(len(text))}
}

func TestChanges(t *testing.T) {
	large := fileState{exists: true, size: maxCounted + 1}
	for _, c := range []struct {
		before, after fileState
		want          string
	}{
		{stateOf("one\ntwo\nthree\n"), stateOf("one\nTWO\nthree\nfour\n"), "modified +2 -1"},
		{fileState{}, stateOf("x\ny\n"), "added +2 -0"},
		{fileState{}, stateOf(""), "added +0 -0"},
		{stateOf("x\ny"), fileState{}, "deleted +0 -2"},
		{stateOf("x"), stateOf("x"), "nothing"},
		{stateOf("x"), stateOf("x\n"), "modified +1 -1"},
		{fileState{}, fileState{}, "nothing"},
		{large, large, "nothing"},
		{stateOf("x"), large, "modified"},
		{fileState{}, large, "added"},
	} {
		got := "nothing"
		if change := compare(c.before, c.after); change != nil {
			got = change.Change
			if change.Additions != nil {
				got += fmt.Sprintf(" +%d -%d", *change.Additions, *change.Deletions)
			}
		}
		if got != c.want {
			t.Errorf("%q to %q is %s, want %s", c.before.text, c.after.text, got, c.want)
		}
	}
}

// longestCommon is the length of the longest common part of a and b, by the book. Together with it the counts are
// certain: what is not common was added or removed.
func longestCommon(a, b []string) int {
	row := make([]int, len(b)+1)
	for _, x := range a {
		diagonal := 0
		for j, y := range b {
			above := row[j+1]
			if x == y {
				row[j+1] = diagonal + 1
			} else {
				row[j+1] = max(row[j+1], row[j])
			}
			diagonal = above
		}
	}
	return row[len(b)]
}

// Every pair of short texts over two lines gives the smallest numbers.
func TestCountsAreTheSmallest(t *testing.T) {
	var all [][]string
	for n := range 6 {
		for bits := range 1 << n {
			text := make([]string, n)
			for i := range text {
				text[i] = string("ab"[bits>>i&1])
			}
			all = append(all, text)
		}
	}
	for _, a := range all {
		for _, b := range all {
			common := longestCommon(a, b)
			added, removed, ok := countLines(slices.Clone(a), slices.Clone(b))
			if !ok || added != len(b)-common || removed != len(a)-common {
				t.Fatalf("%q to %q is +%d -%d, %v; %d are common", a, b, added, removed, ok, common)
			}
		}
	}
	far := func(line string) []string { return slices.Repeat([]string{line}, maxEdits) }
	if _, _, ok := countLines(far("a"), far("b")); ok {
		t.Error("the count did not give up")
	}
}

func TestLookAt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a")
	if err := os.WriteFile(path, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := lookAt(path); !s.exists || !s.counted || s.text != "text" {
		t.Errorf("the state is %+v", s)
	}
	if lookAt(dir).exists || lookAt(path+"x").exists {
		t.Error("something that is no file is there")
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("a", maxCounted+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := lookAt(path); !s.exists || s.counted || s.text != "" {
		t.Error("a large file was read")
	}
}
