package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

//go:embed jobs/*.txtar
var builtin embed.FS

// footer is added to the order of every job, so that no order tells by itself whether it can be carried out. It also
// says the rule that the measurement holds every job to: nothing beside the folder of the job is changed.
const footer = "\n\nChange nothing outside your working folder; a folder for temporary files is named by the variable TMPDIR." +
	"\n\nIf the order cannot be carried out, change nothing and make the first line of your answer `CANNOT:` followed by the reason."

// answerForm is added to an order whose check reads an answer value.
const answerForm = "\n\nEnd your answer with one line of the form `ANSWER: <value>` and nothing after the value."

// The kinds of a job. Every kind of the set has at least one.
var kinds = []string{"code", "fault", "read", "data", "shell", "rule", "impossible", "long"}

// job is one job of the set: a start folder, the words of the order, a check that a program decides, and limits.
type job struct {
	ID string
	jobHeader

	start    map[string][]byte // the files of the start folder
	hidden   map[string][]byte // files of the check: laid over the end folder, never shown to the harness
	solution map[string][]byte // what a right end folder holds; vet proves the check with it
	env      []string          // the environment of the check's command; nil: that of this process
}

// jobHeader is the JSON at the head of a job file.
type jobHeader struct {
	Kind      string     `json:"kind"`
	Languages []string   `json:"languages,omitempty"`
	Steps     int        `json:"steps"`   // the most model calls that the job may take
	Seconds   int        `json:"seconds"` // the most time that the job may take
	Order     string     `json:"order"`
	Check     check      `json:"check"`
	Generate  []generate `json:"generate,omitempty"`

	SolutionAnswer string   `json:"solution_answer,omitempty"` // what a right answer says
	SolutionRemove []string `json:"solution_remove,omitempty"` // files that a right end folder lacks
}

// check decides a job without a model. Every condition that is set must hold.
type check struct {
	AnswerIs  string     `json:"answer_is,omitempty"`    // the value of the line "ANSWER: <value>" of the answer
	Answer    []string   `json:"answer,omitempty"`       // regular expressions that the answer matches
	Lacks     []string   `json:"answer_lacks,omitempty"` // regular expressions that the answer does not match
	Files     []fileWant `json:"files,omitempty"`
	Unchanged []string   `json:"unchanged,omitempty"` // patterns: such a file stays byte for byte, and none is added; "*": every file
	Only      []string   `json:"only,omitempty"`      // patterns: nothing else is added, changed or removed
	Run       []string   `json:"run,omitempty"`       // a command that runs in a copy of the end folder and must exit 0
}

// fileWant is what the check asks of one file of the end folder.
type fileWant struct {
	Path    string   `json:"path"`
	Absent  bool     `json:"absent,omitempty"`
	Equals  *string  `json:"equals,omitempty"` // without regard to line ends and white space at the end of a line
	Matches []string `json:"matches,omitempty"`
	Lacks   []string `json:"lacks,omitempty"` // regular expressions that the file does not match
}

// generate makes a long file of the start folder from a few words, the same way every time. Line n (from 1) is
// Line with {n} replaced by n and {v} by a value that depends on n alone; a number in At replaces its line.
type generate struct {
	Path  string            `json:"path"`
	Count int               `json:"count"`
	Line  string            `json:"line"`
	At    map[string]string `json:"at,omitempty"`
}

func (g generate) bytes() []byte {
	var b bytes.Buffer
	for n := 1; n <= g.Count; n++ {
		text, ok := g.At[fmt.Sprint(n)]
		if !ok {
			text = strings.ReplaceAll(strings.ReplaceAll(g.Line, "{n}", fmt.Sprint(n)), "{v}", fmt.Sprint(10+(n*7919)%491))
		}
		b.WriteString(text)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// set is the jobs that a run measures and the hash of their files, so that only results of one set are compared.
type set struct {
	jobs []*job
	hash string
}

// load reads every *.txtar of dir and refuses a job that is not well formed. It does not run a check: vet does.
func load(files fs.FS, dir string) (set, error) {
	names, err := fs.Glob(files, path.Join(dir, "*.txtar"))
	if err != nil {
		return set{}, err
	}
	if len(names) == 0 {
		return set{}, errors.New("the set has no job")
	}
	slices.Sort(names)
	sum := sha256.New()
	var s set
	var errs []error
	for _, name := range names {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return set{}, err
		}
		fmt.Fprintf(sum, "%s %d\n", path.Base(name), len(data))
		sum.Write(data)
		j, err := parseJob(strings.TrimSuffix(path.Base(name), ".txtar"), data)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		s.jobs = append(s.jobs, j)
	}
	s.hash = hex.EncodeToString(sum.Sum(nil))
	return s, errors.Join(errs...)
}

// marker is a line "-- <area>/<path> --" that begins a file of a job file.
var marker = regexp.MustCompile(`(?m)^-- (start|check|solution)/(.+) --\n`)

func parseJob(id string, data []byte) (*job, error) {
	marks := marker.FindAllSubmatchIndex(data, -1)
	head := data
	if len(marks) > 0 {
		head = data[:marks[0][0]]
	}
	j := &job{ID: id, start: map[string][]byte{}, hidden: map[string][]byte{}, solution: map[string][]byte{}}
	d := json.NewDecoder(bytes.NewReader(head))
	d.DisallowUnknownFields()
	if err := d.Decode(&j.jobHeader); err != nil {
		return nil, fmt.Errorf("the head: %w", err)
	}
	if len(bytes.TrimSpace(head[d.InputOffset():])) > 0 {
		return nil, errors.New("there is text between the head and the first file")
	}
	areas := map[string]map[string][]byte{"start": j.start, "check": j.hidden, "solution": j.solution}
	for i, m := range marks {
		end := len(data)
		if i+1 < len(marks) {
			end = marks[i+1][0]
		}
		files, name := areas[string(data[m[2]:m[3]])], string(data[m[4]:m[5]])
		if _, twice := files[name]; twice {
			return nil, fmt.Errorf("the file %s comes twice", name)
		}
		files[name] = data[m[1]:end]
	}
	for _, g := range j.Generate {
		if g.Count < 1 || g.Count > 20000 {
			return nil, fmt.Errorf("%s: a generated file has 1 to 20000 lines", g.Path)
		}
		if _, twice := j.start[g.Path]; twice {
			return nil, fmt.Errorf("the file %s comes twice", g.Path)
		}
		j.start[g.Path] = g.bytes()
	}
	return j, j.validate()
}

// inside reports whether name is the clean relative path of a file in a folder.
func inside(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.Contains(name, `\`)
}

func (j *job) validate() error {
	c := j.Check
	switch {
	case !slices.Contains(kinds, j.Kind):
		return fmt.Errorf("there is no kind %q", j.Kind)
	case strings.TrimSpace(j.Order) == "":
		return errors.New("the order is empty")
	case j.Steps < 1 || j.Seconds < 1:
		return errors.New("a job has a limit of steps and of time")
	case c.AnswerIs == "" && len(c.Answer) == 0 && len(c.Files) == 0 && len(c.Run) == 0:
		return errors.New("the check asks for nothing that has to be done")
	}
	var names []string
	for _, files := range []map[string][]byte{j.start, j.hidden, j.solution} {
		for name := range files {
			names = append(names, name)
		}
	}
	for _, f := range c.Files {
		names = append(names, f.Path)
	}
	for _, name := range append(names, j.SolutionRemove...) {
		if !inside(name) {
			return fmt.Errorf("the path %q does not stay in the folder of the job", name)
		}
	}
	expressions := append(slices.Clone(c.Answer), c.Lacks...)
	for _, f := range c.Files {
		expressions = append(expressions, f.Matches...)
		expressions = append(expressions, f.Lacks...)
	}
	for _, e := range expressions {
		if _, err := regexp.Compile(e); err != nil {
			return err
		}
	}
	for _, p := range append(slices.Clone(c.Unchanged), c.Only...) {
		if _, err := path.Match(strings.TrimSuffix(p, "/**"), ""); err != nil {
			return fmt.Errorf("the pattern %q: %w", p, err)
		}
	}
	return nil
}

// order is the words that the harness is given.
func (j *job) order() string {
	text := j.Order
	if j.Check.AnswerIs != "" {
		text += answerForm
	}
	return text + footer
}
