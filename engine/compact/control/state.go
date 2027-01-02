package control

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"
	"weak"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/policy"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/toolcall"
)

// lookAgain is the part of the threshold by which the context has to grow before it is looked at again.
const lookAgain = 20

// state is what Control remembers about one run on one model. The task of the run alone uses it.
type state struct {
	conn      port.ConnectionRef
	model     dialect.ModelRecord
	threshold int // 0: never compact
	levers    Levers
	saver     compact.Saver
	counter   *learned
	name      string        // of the model, for the counter
	used      time.Duration // when the use of the counter was last noted

	from int // from this size on there may be something to do
	next int // the size at which the conversation is looked at again

	notes   map[engine.CallName]string // what stands in the place of old results
	refused bool                       // the cheaper model needs a person, so it is not asked again for this run
	calls   []*journalv1.ModelCall     // of the compaction that is being tried, for its entry
	looked  core.Turn                  // the turn of the last BeforeStep, on whatever model
	omitted int                        // the older pictures that the request leaves out, see leftOut

	// left is what failed in passing of the models that a compaction of the turn leftTurn has left behind.
	left     *engine.SummaryPassed
	leftTurn core.Turn

	// The last request: its pieces, their size in bytes, and its turn. The pointer is a weak one, so that a run that waits
	// can give its conversation up (FG55).
	pieces                 weak.Pointer[prompt.Pieces]
	bytes                  int
	pictures, pictureBytes int // of the pieces, and what of bytes is theirs
	turn                   core.Turn
	stale                  port.Usage // what was reported last before these pieces were made: it counts another request
	// The request before that and what it counted, for learn. It has the same pieces, or tokens is 0.
	oldBytes, oldTokens int
}

func promptTokens(u port.Usage) int {
	const most = 1 << 40 // far above any window
	return int(min(u.Input, most) + min(u.CachedInput, most) + min(u.CacheWrite, most))
}

// has reports whether the run still has the pieces of the last request.
func (s *state) has(r engine.ContextRun) bool {
	return r.Pieces() != nil && s.pieces == weak.Make(r.Pieces())
}

// reported returns the usage of the last request when it was made from the pieces the run still has.
func (s *state) reported(r engine.ContextRun) (port.Usage, bool) {
	u := r.LastUsage()
	return u, s.has(r) && s.turn < r.Turn() && u != s.stale && !u.Estimated && promptTokens(u) > 0
}

// sent notes the request that is about to be made.
func (s *state) sent(r engine.ContextRun) {
	if !s.has(r) {
		s.oldTokens, s.stale = 0, r.LastUsage()
	}
	s.pieces, s.turn, s.bytes, s.pictures, s.pictureBytes = weak.Make(r.Pieces()), r.Turn(), 0, 0, 0
	if r.Pieces() != nil {
		s.bytes = r.Pieces().Bytes()
		s.pictures, _, s.pictureBytes = r.Pieces().Pictures()
	}
}

// atMost returns a size that the context does not pass, by all that is known without reading it: the last reported usage
// and what is new, in which the last answer counts twice. Without a usage it is the estimate of the whole request. A picture
// counts as policy.ImageTokens, never by the length of its bytes.
func (s *state) atMost(r engine.ContextRun) int {
	pictures, _, pictureBytes := r.Pieces().Pictures()
	text := r.Pieces().Bytes() - pictureBytes
	if u, ok := s.reported(r); ok {
		return promptTokens(u) + int(min(u.Output, 1<<40)) + s.tokens(max(text-(s.bytes-s.pictureBytes), 0)) +
			max(pictures-s.pictures, 0)*policy.ImageTokens
	}
	return s.tokens(text) + pictures*policy.ImageTokens
}

// tokens estimates the tokens of so many bytes. The counter wants a text, so it is asked about a short one.
func (s *state) tokens(n int) int {
	const sample = 4096
	return int(int64(n) * int64(s.counter.Count(s.name, make([]byte, sample))) / sample)
}

// learn tells the counter what the provider counted (FG21): the first request of the pieces as a whole, and after that what
// each one added. A request that holds a picture teaches nothing: neither its bytes nor its tokens are those of a text.
func (s *state) learn(r engine.ContextRun) {
	u, ok := s.reported(r)
	if !ok || !s.levers.Learn || s.pictures > 0 {
		return
	}
	size, count := s.bytes, promptTokens(u)
	if s.oldTokens > 0 {
		size, count = s.bytes-s.oldBytes, count-s.oldTokens
	}
	s.oldBytes, s.oldTokens = s.bytes, promptTokens(u)
	if count > 0 && size >= count && size <= 8*count {
		s.counter.Learn(s.name, size, count)
	}
}

// infos describes the blocks to the policy.
func (s *state) infos(h engine.History) []compact.PieceInfo {
	calls := map[engine.CallName]*dialect.AnswerPart{}
	results := map[engine.CallName]int{}
	for i := range h.Blocks {
		for j := range h.Blocks[i].Parts {
			if p := &h.Blocks[i].Parts[j]; p.Kind == dialect.AnswerToolCall {
				calls[engine.CallName{Turn: h.Turns[i], ID: p.CallID}] = p
			}
		}
		for _, r := range h.Blocks[i].Results {
			results[engine.CallName{Turn: h.Turns[i], ID: r.CallID}]++
		}
	}
	superseded, newest := supersededBy(h)
	out := make([]compact.PieceInfo, len(h.Blocks))
	for i := range h.Blocks {
		b := &h.Blocks[i]
		out[i] = compact.PieceInfo{Index: i, Kind: b.Kind, Tokens: policy.EstimateBlock(s.counter, s.name, b, policy.ImageTokens)}
		if b.Kind != dialect.BlockResults {
			continue
		}
		out[i].ToolResult, out[i].Results = true, make([]compact.ResultInfo, len(b.Results))
		for j := range b.Results {
			r := &b.Results[j]
			one := dialect.Block{Kind: dialect.BlockResults, Results: b.Results[j : j+1]}
			name := engine.CallName{Turn: h.Turns[i], ID: r.CallID}
			_, noted := s.notes[name]
			info := compact.ResultInfo{
				Tool: r.Tool, Tokens: policy.EstimateBlock(s.counter, s.name, &one, policy.ImageTokens), Failed: r.Failed,
				Lines: lines(r.Body), Superseded: superseded[name],
				// The newest result of a key stays whole. The note of an older one asks for no new call, so it may also
				// stand for the result of a call that changed something.
				Keep: noted || results[name] > 1 || newest[name] || h.Changing[name] && !superseded[name],
			}
			for _, part := range r.Content {
				if part.Kind == dialect.ContentImage {
					info.Images++
				}
				info.Lines += lines(part.Text)
			}
			if call := calls[name]; call != nil {
				a := readArguments(call.Arguments)
				switch {
				case a.Command != "":
					info.Command = a.Command
				case a.Pattern != "":
					info.Pattern = a.Pattern
				default:
					info.Path = a.Path
				}
			} else if !info.Superseded {
				info.Keep = true // a note would ask to repeat a call that nobody sees
			}
			out[i].Results[j] = info
		}
	}
	return out
}

// supersededBy sorts the results that name a key (port.ToolResult.Replaces): the newest of each key, and those that a newer
// result of the same key has replaced. It reads the journal's account of the run alone, so every copy sorts alike.
func supersededBy(h engine.History) (superseded, newest map[engine.CallName]bool) {
	superseded, newest = map[engine.CallName]bool{}, map[engine.CallName]bool{}
	seen := map[string]bool{}
	for i := len(h.Blocks) - 1; i >= 0; i-- {
		results := h.Blocks[i].Results
		for j := len(results) - 1; j >= 0; j-- {
			name := engine.CallName{Turn: h.Turns[i], ID: results[j].CallID}
			switch key := h.Replaces[name]; {
			case key == "":
			case seen[key]:
				superseded[name] = true
			default:
				newest[name], seen[key] = true, true
			}
		}
	}
	return superseded, newest
}

func lines(text []byte) int {
	if len(text) == 0 {
		return 0
	}
	return bytes.Count(bytes.TrimSuffix(text, []byte("\n")), []byte("\n")) + 1
}

// size returns the size of the context in tokens (FG21): the last report and the estimates of what came after it, or the
// estimate of everything.
func (s *state) size(r engine.ContextRun, h engine.History, infos []compact.PieceInfo) int {
	if u, ok := s.reported(r); ok && !h.Fresh {
		for i := len(infos) - 1; i >= 0; i-- {
			if infos[i].Kind == dialect.BlockAnswer {
				return policy.ContextTokens(infos, []policy.Report{{Piece: i, Usage: u}})
			}
		}
	}
	return s.tokens(h.Fixed) + policy.ContextTokens(infos, nil)
}

// apply changes the blocks of the journal to what the request has in their place: older pictures of tool results beyond the
// limit of omitPictures, then the notes in the place of old results, of which it forgets those of turns that are gone. It
// reports whether there was a note, and how many pictures it left out. Every call keeps one result, or the provider refuses the
// request.
func (s *state) apply(h engine.History) (found bool, omitted int) {
	omitted = omitPictures(s.model, h.Blocks) // by the journal alone, so before the notes, which are not in it
	seen := map[engine.CallName]bool{}
	for i := range h.Blocks {
		for j := range h.Blocks[i].Results {
			r := &h.Blocks[i].Results[j]
			name := engine.CallName{Turn: h.Turns[i], ID: r.CallID}
			if note, ok := s.notes[name]; ok {
				r.Body, r.Content, found, seen[name] = []byte(note), nil, true, true
			}
		}
	}
	for name := range s.notes {
		if !seen[name] {
			delete(s.notes, name)
		}
	}
	return found, omitted
}

// prune asks the saver which results may become notes, and returns the tokens that this frees.
func (s *state) prune(h engine.History, infos []compact.PieceInfo, used int) (freed int) {
	if !s.levers.Prune {
		return 0
	}
	for _, edit := range s.saver.PlanPrune(infos, used, int(s.model.Window)) {
		if edit.Index < 0 || edit.Index >= len(infos) || len(edit.References) != len(infos[edit.Index].Results) {
			continue
		}
		for j, note := range edit.References {
			info := &infos[edit.Index].Results[j]
			if note == "" || info.Keep {
				continue
			}
			s.notes[engine.CallName{Turn: h.Turns[edit.Index], ID: h.Blocks[edit.Index].Results[j].CallID}] = note
			saved := info.Tokens - s.counter.Count(s.name, []byte(note))
			info.Keep, info.Tokens = true, info.Tokens-saved
			infos[edit.Index].Tokens -= saved
			freed += saved
		}
	}
	return freed
}

// shorten is the work on one result before it is recorded. opens says that the run can open a file: without that the saver
// learns no place of the whole text, and cuts nothing (GR659).
func (s *state) shorten(p toolcall.Planned, result port.ToolResult, opens bool) []byte {
	body, tool := result.Body, p.Plan.Tool
	files := slices.Contains([]string{"read", "bash", "edit", "write", "grep", "find", "ls"}, tool)
	if s.levers.CompactJSON && !files && !p.Plan.Sandbox {
		body = compactJSON(body)
	}
	if !s.levers.Results {
		return body
	}
	info := compact.ToolCallInfo{Tool: tool, Target: p.Plan.Target, Digest: p.Plan.Digest, Bytes: len(result.Body)}
	full := ""
	if files {
		if a := readArguments(p.Plan.Canonical); a.Path != "" {
			info.Target = a.Path // of a read the plan names no target
		}
		var d struct {
			ContentHash string `json:"contentHash"`
			Full        string `json:"full"`
		}
		// Details that cannot be read say nothing: then nothing is cut and no read is remembered.
		if json.Unmarshal(result.Details, &d) == nil {
			if opens {
				full = d.Full
			}
			ok := result.Status == port.ToolOK || result.Status == port.ToolReplayed
			if hash, err := hex.DecodeString(d.ContentHash); ok && err == nil && len(hash) == len(info.ContentHash) {
				copy(info.ContentHash[:], hash)
			}
		}
	}
	if short, changed := s.saver.ToolResult(info, body, full); changed {
		return short
	}
	return body
}

// compactJSON takes the white space between the values out of a JSON object or array. Any other text stays as it is.
func compactJSON(body []byte) []byte {
	text := bytes.TrimSpace(body)
	if len(text) == 0 || text[0] != '{' && text[0] != '[' {
		return body
	}
	var out bytes.Buffer
	if json.Compact(&out, text) != nil || out.Len() >= len(body) {
		return body
	}
	return out.Bytes()
}

// arguments are those of a call that say what it was about.
type arguments struct{ Path, Command, Pattern string }

func readArguments(raw []byte) (a arguments) {
	var all map[string]json.RawMessage
	if json.Unmarshal(raw, &all) != nil {
		return a
	}
	for name, to := range map[string]*string{"path": &a.Path, "command": &a.Command, "pattern": &a.Pattern} {
		if v, ok := all[name]; ok && json.Unmarshal(v, to) != nil {
			*to = ""
		}
	}
	return a
}
