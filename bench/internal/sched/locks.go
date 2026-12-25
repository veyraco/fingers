package sched

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Lock is a place at which a lock was let go for which others had waited.
type Lock struct {
	Name    string        // the function that let it go and the one of the engine that called it, with files
	Runtime bool          // the lock is one of the runtime itself, and not one of package sync
	Waited  time.Duration // how long the others waited, added up
	Times   int64
}

// ReadLocks reads the text of the mutex profile of the runtime (debug=1). The place with the longest waits comes first. A wait
// belongs to the place at which the lock is let go, so it names the one that held the lock and not the one that waited.
func ReadLocks(text io.Reader) ([]Lock, error) {
	found, perSecond := map[Lock]Lock{}, 0.0
	var now Lock // the record that is being read
	var cycles float64
	inner := false // the next function is the innermost one of the record
	add := func() {
		if now.Times == 0 {
			return
		}
		key := Lock{Name: named(now.Name), Runtime: now.Runtime}
		sum := found[key]
		sum.Name, sum.Runtime = key.Name, key.Runtime
		sum.Times += now.Times
		sum.Waited += time.Duration(cycles * float64(time.Second) / perSecond)
		found[key] = sum
	}
	in := bufio.NewScanner(text)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		line := in.Text()
		if value, ok := strings.CutPrefix(line, "cycles/second="); ok {
			perSecond, _ = strconv.ParseFloat(value, 64)
			continue
		}
		if stack, ok := strings.CutPrefix(line, "#"); ok {
			// The address, the function with an offset, and the file with the line. More than one tab may stand between them.
			words := strings.FieldsFunc(stack, func(r rune) bool { return r == '\t' })
			if len(words) < 3 {
				continue
			}
			function := words[1]
			if at := strings.LastIndex(function, "+0x"); at >= 0 {
				function = function[:at]
			}
			if inner {
				inner, now.Runtime = false, strings.HasPrefix(function, "runtime.")
			}
			if now.Name == "" && letsGo(function) {
				continue
			}
			now.Name = frame(now.Name, function, words[2], true)
			continue
		}
		if record, _, ok := strings.Cut(line, " @"); ok {
			add()
			now, inner = Lock{}, true
			if n, _ := fmt.Sscan(record, &cycles, &now.Times); n != 2 {
				return nil, fmt.Errorf("%q is no record of a lock", line)
			}
			if perSecond <= 0 {
				return nil, errors.New("the profile does not say how long a cycle is")
			}
		}
	}
	if err := in.Err(); err != nil {
		return nil, err
	}
	if perSecond <= 0 {
		return nil, errors.New("the text is no profile of the locks")
	}
	add()
	return slices.SortedFunc(maps.Values(found), func(a, b Lock) int {
		return cmp.Or(cmp.Compare(b.Waited, a.Waited), cmp.Compare(a.Name, b.Name))
	}), nil
}

// letsGo reports whether a function only lets a lock go. The one that calls it is the one that held the lock.
func letsGo(function string) bool {
	for _, of := range []string{"runtime.", "sync.", "internal/sync."} {
		if name, ok := strings.CutPrefix(function, of); ok {
			return strings.Contains(strings.ToLower(name), "unlock")
		}
	}
	return false
}
