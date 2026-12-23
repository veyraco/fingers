package external

import (
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
)

// PROOF: this file is a throwaway. It takes parts of the kit out, so that the tests are seen failing.
var (
	proof   string // mute: nothing is noted; stay: no loop is stopped; lax: subjects are not looked at; strict: the kit asks for too much
	firesMu sync.Mutex
	fired   = map[string]bool{}
)

// fires notes which check found something.
func fires() {
	_, file, line, _ := runtime.Caller(2)
	firesMu.Lock()
	defer firesMu.Unlock()
	fired[filepath.Base(file)+":"+strconv.Itoa(line)] = true
}

func (p *probe) Wrong(format string, args ...any) {
	fires()
	if proof == "mute" {
		return
	}
	p.Notes.Wrong(format, args...)
}
