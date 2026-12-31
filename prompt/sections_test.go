package prompt

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
)

// entries is a JSON object in the order it is written in.
type entries []entry

type entry struct {
	name string
	text *string
}

func (e *entries) UnmarshalJSON(raw []byte) error {
	*e = entries{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return err
	}
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return err
		}
		next := entry{name: name.(string)}
		if err := dec.Decode(&next.text); err != nil {
			return err
		}
		*e = append(*e, next)
	}
	return nil
}

func (e entries) sections() (out []dialect.PromptSection) {
	for _, s := range e {
		if s.text == nil {
			out = append(out, dialect.PromptSection{Name: s.name, Removed: true})
		} else {
			out = append(out, dialect.PromptSection{Name: s.name, Text: []byte(*s.text)})
		}
	}
	return out
}

// options are the inputs of the legacy function, as the vectors record them.
type options struct {
	Cwd                string              `json:"cwd"`
	SelectedTools      *[]string           `json:"selectedTools"`
	HiddenTools        []string            `json:"hiddenTools"`
	ToolSnippets       map[string]string   `json:"toolSnippets"`
	ToolGuidelines     map[string][]string `json:"toolGuidelines"`
	PromptGuidelines   []string            `json:"promptGuidelines"`
	AppendSystemPrompt string              `json:"appendSystemPrompt"`
	CustomPrompt       string              `json:"customPrompt"`
	ForceSystemPrompt  string              `json:"forceSystemPrompt"`
	Sections           entries             `json:"sections"`
	BuiltinTools       bool                `json:"builtin_tools"`
	ContextFiles       []struct {
		Path, Content string
	} `json:"contextFiles"`
	Skills []struct {
		Name, Description, FilePath string
		DisableModelInvocation      bool
	} `json:"skills"`

	SectionsOnly *entries `json:"sections_only"`
}

func (o options) input(t *testing.T) Input {
	in := Input{
		Exact: o.ForceSystemPrompt, Custom: o.CustomPrompt, Rules: o.PromptGuidelines, Added: o.AppendSystemPrompt, Folder: o.Cwd,
		Docs:        DocPaths{Readme: "/opt/fingers/README.md", Docs: "/opt/fingers/docs", Examples: "/opt/fingers/examples"},
		Environment: true,
	}
	names := []string{"read", "bash", "edit", "write"}
	if o.SelectedTools != nil {
		names = *o.SelectedTools
	}
	for _, name := range names {
		tool := Tool{Name: name, Snippet: o.ToolSnippets[name], Rules: o.ToolGuidelines[name]}
		if o.BuiltinTools {
			var ok bool
			if tool, ok = BuiltinTool(name); !ok {
				t.Fatalf("%s is no built-in tool", name)
			}
		}
		tool.Hidden = slices.Contains(o.HiddenTools, name)
		in.Tools = append(in.Tools, tool)
	}
	for _, f := range o.ContextFiles {
		in.Project = append(in.Project, File{f.Path, f.Content})
	}
	for _, s := range o.Skills {
		in.Skills = append(in.Skills, Skill{s.Name, s.Description, s.FilePath, s.DisableModelInvocation})
	}
	for _, s := range o.Sections {
		in.Extra = append(in.Extra, Section{s.name, *s.text})
	}
	return in
}

func (o options) build(t *testing.T) []dialect.PromptSection {
	if o.SectionsOnly != nil {
		return o.SectionsOnly.sections()
	}
	out, err := CommandLine.Sections(o.input(t))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func read(t *testing.T, file string, into any) {
	t.Helper()
	raw, err := os.ReadFile("../conformance/prompt/" + file)
	if err == nil {
		err = json.Unmarshal(raw, into)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func same(a, b []dialect.PromptSection) bool {
	return slices.EqualFunc(a, b, func(x, y dialect.PromptSection) bool {
		return x.Name == y.Name && x.Removed == y.Removed && string(x.Text) == string(y.Text)
	})
}

// The recorded prompts, byte for byte. The server's list is the same one without its two parts (DV-07).
func TestRecordedPrompts(t *testing.T) {
	var file struct {
		Vectors []struct {
			ID      string
			Options options
			Expect  struct {
				Content, Text, Error string
				Sections             entries
			}
		}
	}
	read(t, "system-prompt.json", &file)
	if len(file.Vectors) == 0 {
		t.Fatal("there are no vectors")
	}
	environment := "- " + texts.Get("tools/bash/guideline_environment.txt") + "\n"
	for _, v := range file.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			if v.Options.SelectedTools != nil && slices.Contains(*v.Options.SelectedTools, "powershell") {
				t.Skip("PowerShell is not part of the port")
			}
			in := v.Options.input(t)
			got, err := CommandLine.Sections(in)
			if v.Expect.Error != "" {
				if err == nil || !strings.HasSuffix(err.Error(), v.Expect.Error) {
					t.Errorf("the error is %v, want %s", err, v.Expect.Error)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := v.Expect.Sections.sections()
			if v.Expect.Content != "" {
				want = []dialect.PromptSection{{Text: []byte(v.Expect.Content)}}
			}
			if !same(got, want) || Text(got) != v.Expect.Text {
				t.Errorf("the prompt is\n%s\nwant\n%s", Text(got), v.Expect.Text)
			}

			server, err := Server.Sections(in)
			if err != nil {
				t.Fatal(err)
			}
			want = slices.DeleteFunc(want, func(s dialect.PromptSection) bool { return s.Name == sectionDocs })
			for i := range want {
				if want[i].Name == sectionRules {
					want[i].Text = []byte(strings.Replace(string(want[i].Text), environment, "", 1))
				}
			}
			if !same(server, want) {
				t.Errorf("the prompt of a server is\n%s\nwant\n%s", Text(server), Text(want))
			}

			parts := Parts(got, 1)
			if err := checkOrder(parts); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestDocumentationNeedsAllItsPaths(t *testing.T) {
	out, err := CommandLine.Sections(Input{Docs: DocPaths{Readme: "/r", Docs: "/d"}, Tools: []Tool{{Name: "bash"}}})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(out, func(s dialect.PromptSection) bool { return s.Name == sectionDocs }) {
		t.Error("the prompt points to documentation without its examples")
	}
}

func TestRecordedChanges(t *testing.T) {
	var file struct {
		Vectors []struct {
			ID                string
			Previous, Current options
			Expect            *struct {
				Sections        entries
				Update, Leading string
			}
		}
	}
	read(t, "patches.json", &file)
	if len(file.Vectors) == 0 {
		t.Fatal("there are no vectors")
	}
	for _, v := range file.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			b, changed := Changes(v.Previous.build(t), v.Current.build(t))
			if changed != (v.Expect != nil) {
				t.Fatalf("changed is %t", changed)
			}
			if !changed {
				return
			}
			if !same(b.System.Sections, v.Expect.Sections.sections()) || b.Kind != dialect.BlockSystem {
				t.Errorf("the change is %+v", b)
			}
			if got := string(systemBlock(b, dialect.Switches{}).Text); got != v.Expect.Update {
				t.Errorf("the message is\n%s\nwant\n%s", got, v.Expect.Update)
			}
			if got := Text(b.System.Sections); got != v.Expect.Leading {
				t.Errorf("the leading text is\n%s\nwant\n%s", got, v.Expect.Leading)
			}
		})
	}
}

// An exact prompt has no sections to name, so no message tells the model about it.
func TestExactPromptsHaveNoChanges(t *testing.T) {
	sections := func(in Input) []dialect.PromptSection {
		out, err := Server.Sections(in)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	exact, other, structured := sections(Input{Exact: "One."}), sections(Input{Exact: "Two."}), sections(Input{Custom: "Base."})
	for name, c := range map[string]struct{ previous, current []dialect.PromptSection }{
		"exact to exact":      {exact, other},
		"structured to exact": {structured, exact},
		"exact to structured": {exact, structured},
	} {
		if b, changed := Changes(c.previous, c.current); changed || len(b.System.Sections) != 0 {
			t.Errorf("%s: the change is %+v", name, b)
		}
	}
}

func TestRecordedTools(t *testing.T) {
	var file struct {
		Vectors []struct {
			Tool   string
			Expect struct {
				Snippet    string
				Guidelines []string
			}
		}
	}
	read(t, "tools.json", &file)
	if len(file.Vectors) != 7 {
		t.Fatalf("there are %d vectors", len(file.Vectors))
	}
	for _, v := range file.Vectors {
		got, ok := BuiltinTool(v.Tool)
		if !ok || got.Name != v.Tool || got.Snippet != v.Expect.Snippet || !slices.Equal(got.Rules, v.Expect.Guidelines) {
			t.Errorf("%s is %+v, want %+v", v.Tool, got, v.Expect)
		}
	}
}

// A value that looks like a placeholder is text of a person and stays as it is.
func TestValuesAreNotReadAgain(t *testing.T) {
	out, err := Server.Sections(Input{Custom: "Base.", Project: []File{{Path: "{{content}}", Text: "{{path}}"}}})
	if err != nil {
		t.Fatal(err)
	}
	if text := Text(out); !strings.Contains(text, "path=\"{{content}}\">\n{{path}}\n") {
		t.Errorf("the prompt is\n%s", text)
	}
}

func TestLimitNotice(t *testing.T) {
	b := LimitNotice(TokenLimit, 80)
	if text := string(b.Text); b.Kind != dialect.BlockNotice || !strings.HasPrefix(text, "Notice: this run has used 80% of its token limit.") {
		t.Errorf("the notice is %+v", b)
	}
}

func TestNoticesAreTheirFiles(t *testing.T) {
	for file, b := range map[string]dialect.Block{
		"memory_late.txt":            MemoryLate(),
		"sandbox_replaced.txt":       SandboxReplaced(),
		"sandbox_output_changed.txt": SandboxOutputChanged(),
	} {
		want, err := os.ReadFile("../conformance/texts/engine/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if b.Kind != dialect.BlockNotice || !bytes.Equal(b.Text, want) {
			t.Errorf("%s: the notice is %+v", file, b)
		}
	}
}

func TestReplayGivesTheStateNow(t *testing.T) {
	section := func(name, text string) dialect.PromptSection {
		return dialect.PromptSection{Name: name, Text: []byte(text), Removed: text == ""}
	}
	system := func(text string, added []dialect.ToolDef, removed []string, sections ...dialect.PromptSection) dialect.Block {
		return dialect.Block{Kind: dialect.BlockSystem, Text: []byte(text), System: dialect.SystemChange{
			Sections: sections, ToolsAdded: added, ToolsRemoved: removed,
		}}
	}
	state := Replay([]dialect.Block{
		system("Base.", tools("read", "bash"), nil, section("a", "1"), section("b", "2")),
		say(dialect.BlockUser, "hello"),
		system("", tools("edit"), []string{"read"}, section("a", ""), section("b", "3"), section("c", "4")),
		system("More.", nil, nil, section("a", "5")),
	})
	if string(state.Text) != "Base.\n\nMore." {
		t.Errorf("the text is %q", state.Text)
	}
	if want := []dialect.PromptSection{section("b", "3"), section("c", "4"), section("a", "5")}; !same(state.System.Sections, want) {
		t.Errorf("the sections are %+v", state.System.Sections)
	}
	if now := state.System.ToolsAdded; len(now) != 2 || now[0].Name != "bash" || now[1].Name != "edit" {
		t.Errorf("the tools are %+v", now)
	}
}

func TestToolChanges(t *testing.T) {
	before, after := tools("read", "bash", "edit"), tools("edit", "read", "grep")
	after[1].Description = "another text"
	added, removed := ToolChanges(before, after)
	if len(added) != 2 || added[0].Name != "read" || added[1].Name != "grep" || !slices.Equal(removed, []string{"read", "bash"}) {
		t.Errorf("added %+v, removed %v", added, removed)
	}
	if added, removed = ToolChanges(before, before); len(added)+len(removed) != 0 {
		t.Error("equal tools are a change")
	}
}

// The line for a person who keeps the approved size names the bound of the host (RC80).
func TestFinishSmaller(t *testing.T) {
	b := FinishSmaller("5 files")
	if want := "Notice: the approved size stays. Bring the result to at most 5 files, or hand in what is complete at that size."; b.Kind != dialect.BlockNotice || string(b.Text) != want {
		t.Errorf("the block is %v %q", b.Kind, b.Text)
	}
}
