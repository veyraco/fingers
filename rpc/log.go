package rpc

import (
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// logger writes the log: one JSON object per line, with the ids of the run and of the last command. A value under one
// of secretNames never gets into it, at any depth, and neither does a secret of the caller. A line that cannot be
// written is lost, because logging must not end a run.
type logger struct {
	out     io.Writer // nil: no log
	secrets *secrets
	debug   bool

	mu   sync.Mutex
	head []logField // what every line has after its time, level and message
	run  []logField
	at   trace
}

type logField struct {
	name  string
	value any
}

// fields are what a line says beyond its message.
type fields map[string]any

var secretNames = []string{
	"authorization", "cookie", "set-cookie", "password", "secret", "token", "access_token", "refresh_token", "api_key",
	"client_secret", "credential", "headers",
}

func newLogger(about About, s *secrets) *logger {
	env := about.Env
	if env == "" {
		env = "local"
	}
	return &logger{out: about.Log, secrets: s, debug: about.Debug, head: []logField{
		{"service", "fingers"}, {"version", about.Version}, {"env", env},
	}}
}

func (l *logger) setRun(run, request string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.run = nil
	if run != "" {
		l.run = append(l.run, logField{"run_id", run})
	}
	if request != "" {
		l.run = append(l.run, logField{"request_id", request})
	}
}

func (l *logger) setTrace(t trace) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.at = t
}

func (l *logger) info(msg string, more fields)  { l.write("info", msg, more) }
func (l *logger) warn(msg string, more fields)  { l.write("warn", msg, more) }
func (l *logger) error(msg string, more fields) { l.write("error", msg, more) }

func (l *logger) write(level, msg string, more fields) {
	if l.out == nil || level == "debug" && !l.debug {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	line := []logField{{"time", stamp(time.Now())}, {"level", level}, {"msg", msg}}
	line = append(append(line, l.head...), l.run...)
	if l.at.id != "" {
		line = append(line, logField{"trace_id", l.at.id}, logField{"span_id", l.at.span})
	}
	for _, name := range slices.Sorted(maps.Keys(more)) {
		// A later member with the same name would win, so the ids of the run stay what they are.
		if !slices.ContainsFunc(line, func(f logField) bool { return f.name == name }) {
			line = append(line, logField{name, withoutSecretNames(name, more[name])})
		}
	}
	text := []byte{'{'}
	for i, f := range line {
		name, err := encode(f.name)
		if err != nil {
			return
		}
		value, err := encode(f.value)
		if err != nil {
			value = []byte(`"[not readable]"`)
		}
		if i > 0 {
			text = append(text, ',')
		}
		text = append(append(append(text, name...), ':'), value...)
	}
	text, _ = l.secrets.redactJSON(append(text, '}'))
	_, _ = l.out.Write(append(text, '\n'))
}

// withoutSecretNames returns the value of a log field without what stands under a secret name in it.
func withoutSecretNames(name string, v any) any {
	if slices.Contains(secretNames, strings.ToLower(name)) && v == nil { // PROOF 36: names of secrets mean nothing
		return redacted
	}
	switch v := v.(type) {
	case nil, bool, string, int, int64, float64, []string:
		return v
	case error:
		return v.Error()
	case map[string]any:
		clean := make(map[string]any, len(v))
		for name, member := range v {
			clean[name] = withoutSecretNames(name, member)
		}
		return clean
	case []any:
		clean := make([]any, len(v))
		for i, item := range v {
			clean[i] = withoutSecretNames("", item)
		}
		return clean
	}
	// Any other type is looked at in the form it has in the line.
	raw, err := encode(v)
	if err != nil {
		return "[not readable]"
	}
	var plain any
	if json.Unmarshal(raw, &plain) != nil {
		return "[not readable]"
	}
	return withoutSecretNames(name, plain)
}
