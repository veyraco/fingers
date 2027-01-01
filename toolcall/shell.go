package toolcall

import (
	"bytes"
	"encoding/json"
	"strconv"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/port"
)

// ShellDefinition makes the definition of bash tell a model the times that its host enforces: after defaultTimeout a
// command that names no time is ended, and maxTimeout is the most that a call may name. Both are whole seconds. The
// text is the same for every run of a host, so it breaks no cache of a prompt. It also says how a server is started and
// that the model does not wait for what lies outside.
//
// bash is the definition from conformance/texts/tools/bash, which says that there is no time limit; a host without one
// uses it as it is.
func ShellDefinition(bash port.ToolDef, defaultTimeout, maxTimeout time.Duration) port.ToolDef {
	seconds := func(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }
	bash.Description += " " + render("engine/bash_limits.txt",
		"default_seconds", seconds(defaultTimeout), "greatest_seconds", seconds(maxTimeout))
	var schema bytes.Buffer
	if err := json.Compact(&schema, []byte(texts.Get("engine/bash_schema.json"))); err != nil {
		panic(err) // the files are part of the program
	}
	bash.Schema = schema.Bytes()
	return bash
}
