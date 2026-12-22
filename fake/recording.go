package fake

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// RecordingFormat is the name of the file format of a stored stream; docs/built/FX-15.md describes it.
const RecordingFormat = "fingers.recording.v1"

// corpusFormat is the format of conformance/dialect/streams, which ParseRecording reads too.
const corpusFormat = "fingers.dialect.stream.v1"

// Recording is one stored answer of a provider: its bytes, cut as they came, and when each piece came (FG31,
// GR124). It never changes after it was read, so any number of steps may replay it at once.
type Recording struct {
	Name   string
	Family string
	tape   *tape
}

// Size returns the number of bytes and of pieces.
func (r *Recording) Size() (size, pieces int) { return len(r.tape.data), len(r.tape.pieces) }

// Duration returns the time from the request to the end of the stream.
func (r *Recording) Duration() time.Duration { return r.tape.endAt }

// recordingFile is the format RecordingFormat.
type recordingFile struct {
	Format string           `json:"format"`
	Name   string           `json:"name"`
	Family string           `json:"family"`
	About  string           `json:"about"`
	Pieces []recordingPiece `json:"pieces"`
	End    recordingEnd     `json:"end"`
	Usage  *recordingUsage  `json:"usage,omitempty"`
}

type recordingPiece struct {
	Micros int64  `json:"us"`
	Text   string `json:"text,omitempty"`
	Base64 string `json:"base64,omitempty"`
}

type recordingEnd struct {
	Micros int64  `json:"us"`
	How    string `json:"how"`
}

type recordingUsage struct {
	Input       uint64 `json:"input"`
	CachedInput uint64 `json:"cached_input"`
	CacheWrite  uint64 `json:"cache_write"`
	Output      uint64 `json:"output"`
	Estimated   bool   `json:"estimated,omitempty"`
}

// corpusFile is the part of a corpus stream that matters to a model.
type corpusFile struct {
	Name   string   `json:"name"`
	Family string   `json:"family"`
	End    string   `json:"end"`
	Broken bool     `json:"broken"`
	Stream []string `json:"stream"`
	Expect struct {
		Message struct {
			Usage struct {
				Input      uint64 `json:"input"`
				Output     uint64 `json:"output"`
				CacheRead  uint64 `json:"cacheRead"`
				CacheWrite uint64 `json:"cacheWrite"`
			} `json:"usage"`
		} `json:"message"`
	} `json:"expect"`
}

// The ways a stream ends.
const (
	endClosed = "closed" // the other side finished sending
	endReset  = "reset"  // the connection was lost
)

// ParseRecording reads a stored stream: a file of RecordingFormat, or a stream of the conformance corpus, whose
// pieces have no times and so all arrive at once.
func ParseRecording(data []byte) (*Recording, error) {
	var head struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("fake: recording: %w", err)
	}
	var r *Recording
	var err error
	switch head.Format {
	case RecordingFormat:
		r, err = parseRecording(data)
	case corpusFormat:
		r, err = parseCorpus(data)
	default:
		return nil, fmt.Errorf("fake: recording: the format %q is not known", head.Format)
	}
	if err != nil {
		return nil, fmt.Errorf("fake: recording: %w", err)
	}
	if r.Name == "" || r.Family == "" {
		return nil, errors.New("fake: recording: it has no name or no family")
	}
	return r, nil
}

// micros returns a time of the file. One that no time.Duration can hold is refused.
func micros(us int64) (time.Duration, error) {
	if us > math.MaxInt64/int64(time.Microsecond) {
		return 0, fmt.Errorf("the time of %d microseconds is too long", us)
	}
	return time.Duration(us) * time.Microsecond, nil
}

func parseRecording(data []byte) (*Recording, error) {
	var file recordingFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("there is text after its end")
	}
	t := &tape{}
	last := int64(0)
	for i, p := range file.Pieces {
		if p.Micros < last {
			return nil, fmt.Errorf("piece %d comes before the one in front of it", i+1)
		}
		last = p.Micros
		if (p.Text == "") == (p.Base64 == "") {
			return nil, fmt.Errorf("piece %d needs either text or base64", i+1)
		}
		content := []byte(p.Text)
		if p.Base64 != "" {
			var err error
			if content, err = base64.StdEncoding.DecodeString(p.Base64); err != nil {
				return nil, fmt.Errorf("piece %d: %w", i+1, err)
			}
		}
		at, err := micros(p.Micros)
		if err != nil {
			return nil, fmt.Errorf("piece %d: %w", i+1, err)
		}
		t.add(at, content)
	}
	if file.End.Micros < last {
		return nil, errors.New("it ends before its last piece")
	}
	end, err := micros(file.End.Micros)
	if err != nil {
		return nil, fmt.Errorf("the end: %w", err)
	}
	t.endAt = end
	if err := t.finish(file.End.How, file.Usage != nil); err != nil {
		return nil, err
	}
	if u := file.Usage; u != nil {
		t.usage = port.Usage{Input: u.Input, CachedInput: u.CachedInput, CacheWrite: u.CacheWrite, Output: u.Output, Estimated: u.Estimated}
	}
	return &Recording{Name: file.Name, Family: file.Family, tape: t}, nil
}

func parseCorpus(data []byte) (*Recording, error) {
	var file corpusFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	t := &tape{}
	for _, text := range file.Stream {
		t.add(0, []byte(text))
	}
	if err := t.finish(file.End, file.End == endClosed); err != nil {
		return nil, err
	}
	if file.End == endClosed {
		u := file.Expect.Message.Usage
		t.usage = port.Usage{Input: u.Input, CachedInput: u.CacheRead, CacheWrite: u.CacheWrite, Output: u.Output, Estimated: file.Broken}
	}
	return &Recording{Name: file.Name, Family: file.Family, tape: t}, nil
}

// finish sets how the tape ends. The last hop counts every stream that ends, and none that is lost.
func (t *tape) finish(how string, counted bool) error {
	if len(t.data) == 0 {
		return errors.New("it holds no byte")
	}
	switch {
	case how == endClosed && counted:
		return nil
	case how == endReset && !counted:
		t.fail = ErrStreamBroke
		return nil
	case how == endClosed || how == endReset:
		return errors.New("a closed stream has a usage and a reset one has none")
	}
	return fmt.Errorf("no stream ends as %q", how)
}

// Marshal returns the recording as a file of RecordingFormat. about says what it shows. Reading the file again gives
// the same stream.
func (r *Recording) Marshal(about string) ([]byte, error) {
	t := r.tape
	file := recordingFile{
		Format: RecordingFormat, Name: r.Name, Family: r.Family, About: about,
		End: recordingEnd{Micros: t.endAt.Microseconds(), How: endClosed},
	}
	begin := 0
	for _, p := range t.pieces {
		out := recordingPiece{Micros: p.at.Microseconds()}
		if content := t.data[begin:p.end]; utf8.Valid(content) {
			out.Text = string(content)
		} else {
			out.Base64 = base64.StdEncoding.EncodeToString(content)
		}
		file.Pieces = append(file.Pieces, out)
		begin = p.end
	}
	if t.fail != nil {
		file.End.How = endReset
	} else {
		u := t.usage
		file.Usage = &recordingUsage{Input: u.Input, CachedInput: u.CachedInput, CacheWrite: u.CacheWrite, Output: u.Output, Estimated: u.Estimated}
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(file); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Record makes a recording from a written answer, with the answer's own times to the microsecond. It holds only what the
// file format can hold: an answer that breaks has no usage, and one that breaks before its first byte is refused.
func Record(name, family string, a Answer) (*Recording, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	if a.Refuse != nil {
		return nil, errors.New("fake: a refused step has no stream to record")
	}
	t, err := render(a, family, "model-1")
	if err != nil {
		return nil, err
	}
	if t.fail != nil {
		if len(t.data) == 0 {
			return nil, errors.New("fake: an answer that breaks before its first byte has no stream to record")
		}
		t.fail, t.usage = ErrStreamBroke, port.Usage{}
	}
	for i := range t.pieces {
		t.pieces[i].at = t.pieces[i].at.Round(time.Microsecond)
	}
	t.endAt = t.endAt.Round(time.Microsecond)
	return &Recording{Name: name, Family: family, tape: t}, nil
}

// SampleTurns returns two recordings of one family: an answer that calls the tool "read" and an answer that ends the
// work. Their texts are invented and their times are those of a quick model.
func SampleTurns(family string) ([]*Recording, error) {
	call, err := Record("sample-call", family, Answer{
		Parts: []Part{
			Text("I look at the notes "), Text("before I answer."),
			Call("call_1", "read", `{"path":"notes.txt"}`),
		},
		Usage: port.Usage{Input: 180, CachedInput: 4096, Output: 42},
		Wait:  350 * time.Millisecond, Gap: 40 * time.Millisecond,
	})
	if err != nil {
		return nil, err
	}
	done := Answer{
		Stop:  dialect.StopEnd,
		Usage: port.Usage{Input: 220, CachedInput: 4352, Output: 64},
		Wait:  300 * time.Millisecond, Gap: 20 * time.Millisecond,
	}
	for _, word := range []string{"The notes ", "name three ", "open points. ", "All of them ", "wait for ", "the same ", "answer ", "from the ", "garden shop."} {
		done.Parts = append(done.Parts, Text(word))
	}
	end, err := Record("sample-end", family, done)
	if err != nil {
		return nil, err
	}
	return []*Recording{call, end}, nil
}
