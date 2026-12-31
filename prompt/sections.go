package prompt

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
)

// Profile is a part list: the parts that Fingers writes into a system prompt for one kind of host (DV-07, TS7). Both
// lists use the same texts in the same order; they differ in two parts that only an installed command line can mean.
type Profile uint8

// The two part lists.
const (
	// Server has no documentation pointers and no rule about environment variables: a sandbox has neither.
	Server Profile = 1
	// CommandLine has the documentation pointers when all three paths are known (GR620), and the rule about environment
	// variables when they are set.
	CommandLine Profile = 2
)

// Input is what a system prompt is made of (DV-07). The order of every list is kept.
type Input struct {
	Exact   string    // the whole prompt; nothing else counts then
	Custom  string    // stands in place of the preamble, the tools, the rules and the documentation
	Tools   []Tool    // the selected tools
	Rules   []string  // more rules, behind those of the tools
	Added   string    // text of the settings
	Project []File    // instructions found in the project
	Skills  []Skill   // named only when a tool can read their files
	Folder  string    // the working directory
	Extra   []Section // more sections, or other text for one of the above

	Docs        DocPaths // CommandLine only
	Environment bool     // CommandLine only: the shell has the variables that the rule of the shell tool names
}

// Tool is what a system prompt says about a tool (TS7).
type Tool struct {
	Name    string
	Snippet string   // its line in the list; without one it is not listed
	Rules   []string // its rules
	// Hidden says that the model reaches the tool only through another one. The prompt then does not name it.
	Hidden bool
}

// File is a file with instructions (TS7).
type File struct{ Path, Text string }

// Skill is a skill in the index of the prompt (TS7).
type Skill struct {
	Name, Description, Path string
	Hidden                  bool // only a person starts it; the model is not told
}

// Section is a named section before its tag is put around it (TS7).
type Section struct{ Name, Text string }

// DocPaths are the places of the installed documentation (DV-07, GR620). There are no default paths.
type DocPaths struct{ Readme, Docs, Examples string }

// The sections with a fixed name. The names are part of the prompt.
const (
	sectionPreamble = "preamble" // the only one without a tag
	sectionTools    = "tools"
	sectionRules    = "rules"
	sectionDocs     = "docs"
	sectionAdded    = "addendum"
	sectionProject  = "project_context"
	sectionSkills   = "skills"
	sectionFolder   = "cwd"
)

// BuiltinTool returns what the prompt says about one of the seven file and shell tools; ok is false for another name.
func BuiltinTool(name string) (t Tool, ok bool) {
	var rules []string
	switch name {
	case "read", "write":
		rules = []string{"guideline"}
	case "bash":
		rules = []string{"guideline_environment"}
	case "edit":
		rules = []string{"guideline_batch", "guideline_unique"}
	case "grep", "find", "ls":
	default:
		return Tool{}, false
	}
	t = Tool{Name: name, Snippet: texts.Get("tools/" + name + "/snippet.txt")}
	for _, rule := range rules {
		t.Rules = append(t.Rules, texts.Get("tools/"+name+"/"+rule+".txt"))
	}
	return t, true
}

// Sections returns the sections of the system prompt in their order, each with its tag. Every one can be replaced alone
// later (see Changes). An exact prompt is one section without a name.
func (p Profile) Sections(in Input) ([]dialect.PromptSection, error) {
	if in.Exact != "" {
		return []dialect.PromptSection{{Text: []byte(in.Exact)}}, nil
	}
	for _, s := range in.Extra {
		if !validName(s.Name) {
			return nil, fmt.Errorf("prompt: Invalid system prompt section name: %s", s.Name)
		}
	}

	var out []Section
	add := func(name, text string) { out = append(out, Section{name, text}) }
	if in.Custom != "" {
		add(sectionPreamble, in.Custom)
	} else {
		add(sectionPreamble, texts.Get("prompt/preamble.txt"))
		add(sectionTools, toolList(in.Tools))
		add(sectionRules, p.rules(in))
		if d := in.Docs; p == CommandLine && d.Readme != "" && d.Docs != "" && d.Examples != "" {
			add(sectionDocs, fill("prompt/docs_section.txt", "readme_path", d.Readme, "docs_path", d.Docs, "examples_path", d.Examples))
		}
	}
	if in.Added != "" {
		add(sectionAdded, in.Added)
	}
	if len(in.Project) > 0 {
		all := []string{texts.Get("prompt/project_context_header.txt")}
		for _, f := range in.Project {
			all = append(all, fill("prompt/project_instructions.txt", "path", f.Path, "content", f.Text))
		}
		add(sectionProject, strings.Join(all, "\n\n"))
	}
	if index := skillIndex(in.Skills, in.Tools); index != "" {
		add(sectionSkills, index)
	}
	add(sectionFolder, strings.ReplaceAll(in.Folder, `\`, "/"))
	for _, s := range in.Extra {
		if s.Text == "" {
			continue
		}
		if i := slices.IndexFunc(out, func(o Section) bool { return o.Name == s.Name }); i >= 0 {
			out[i] = s
		} else {
			out = append(out, s)
		}
	}

	sections := make([]dialect.PromptSection, len(out))
	for i, s := range out {
		if s.Name != sectionPreamble {
			s.Text = fill("prompt/section_wrapper.txt", "name", s.Name, "content", s.Text)
		}
		sections[i] = dialect.PromptSection{Name: s.Name, Text: []byte(s.Text)}
	}
	return sections, nil
}

// validName reports whether a caller may name a section so: a lower-case letter, then letters, digits, _ and -. The
// preamble has no tag and cannot be replaced this way.
func validName(name string) bool {
	for i, r := range name {
		if letter := r >= 'a' && r <= 'z'; !letter && (i == 0 || !strings.ContainsRune("0123456789_-", r)) {
			return false
		}
	}
	return name != "" && name != sectionPreamble
}

// toolList returns one line for each tool that has a snippet.
func toolList(tools []Tool) string {
	var lines []string
	for _, t := range tools {
		if !t.Hidden && t.Snippet != "" {
			lines = append(lines, fill("prompt/tool_line.txt", "name", t.Name, "snippet", t.Snippet))
		}
	}
	list := strings.Join(lines, "\n")
	if list == "" {
		list = texts.Get("prompt/tools_none.txt")
	}
	return fill("prompt/tools_section.txt", "tools", list)
}

// rules returns the list of rules: trimmed, and each one once.
func (p Profile) rules(in Input) string {
	var rules []string
	add := func(rule string) {
		if rule = trim(rule); rule != "" && !slices.Contains(rules, rule) {
			rules = append(rules, rule)
		}
	}
	if shown(in.Tools, "bash") && !shown(in.Tools, "grep") && !shown(in.Tools, "find") && !shown(in.Tools, "ls") {
		add(texts.Get("prompt/rule_bash_file_ops.txt"))
	}
	environment := texts.Get("tools/bash/guideline_environment.txt")
	for _, t := range in.Tools {
		if t.Hidden {
			continue
		}
		for _, rule := range t.Rules {
			if rule != environment || p == CommandLine && in.Environment {
				add(rule)
			}
		}
	}
	for _, rule := range in.Rules {
		add(rule)
	}
	add(texts.Get("prompt/rule_concise.txt"))
	add(texts.Get("prompt/rule_paths.txt"))
	for i, rule := range rules {
		rules[i] = fill("prompt/rule_line.txt", "rule", rule)
	}
	return strings.Join(rules, "\n")
}

// shown reports whether a tool is selected and the prompt may name it.
func shown(tools []Tool, name string) bool {
	return slices.ContainsFunc(tools, func(t Tool) bool { return t.Name == name && !t.Hidden })
}

// skillIndex returns the list of skills, or nothing when there is none to show or no tool that could read one.
func skillIndex(skills []Skill, tools []Tool) string {
	var use string
	switch {
	case shown(tools, "read"):
		use = "prompt/skills_use_read.txt"
	case shown(tools, "bash"):
		use = "prompt/skills_use_bash.txt"
	case slices.ContainsFunc(tools, func(t Tool) bool { return t.Name == "read" || t.Name == "bash" }):
		use = "prompt/skills_use_indirect.txt" // the reader is there, but hidden: name no tool
	default:
		return ""
	}
	xml := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	var items []string
	for _, s := range skills {
		if !s.Hidden {
			items = append(items, fill("prompt/skill_item.txt", "skill_name_xml", xml.Replace(s.Name),
				"skill_description_xml", xml.Replace(s.Description), "skill_path_xml", xml.Replace(s.Path)))
		}
	}
	if len(items) == 0 {
		return ""
	}
	lines := slices.Concat(
		[]string{texts.Get("prompt/skills_intro.txt"), texts.Get(use), texts.Get("prompt/skills_resolve.txt"), "", texts.Get("prompt/skills_open.txt")},
		items, []string{texts.Get("prompt/skills_close.txt")})
	return trim(strings.Join(lines, "\n"))
}

// Parts makes stable parts of sections, for a host whose definition reader builds its prompt from them (FG17). shared is
// the number of leading sections that are the same for every organization. The order stays as it is: each section takes
// the place in the order of FG17 that its content is nearest to, and none stands before the section in front of it.
func Parts(sections []dialect.PromptSection, shared int) dialect.StableParts {
	out := dialect.StableParts{Parts: make([]dialect.StablePart, len(sections)), Shared: shared}
	last := dialect.StableRules
	for i, s := range sections {
		last = max(last, kindOf(s.Name))
		out.Parts[i] = dialect.StablePart{Kind: last, Text: s.Text, Hash: sha256.Sum256(s.Text)}
	}
	out.Hash = hashOf(out.Parts)
	return out
}

// kindOf returns the stable kind of a section. The text of the settings stands for the persona and the instructions of
// the project for the job: that is what a person's folder has in their place, and it keeps the recorded order.
func kindOf(name string) dialect.StableKind {
	switch name {
	case "", sectionPreamble, sectionTools, sectionRules, sectionDocs:
		return dialect.StableRules
	case sectionAdded:
		return dialect.StablePersona
	case sectionProject:
		return dialect.StableJob
	case sectionSkills:
		return dialect.StableSkillIndex
	case sectionFolder:
		return dialect.StableWorkspace
	}
	return dialect.StableAgent
}

// Changes returns the block that tells the model what changed between two system prompts: the new and changed sections in
// their order, then the removed ones. changed is false when there is nothing to tell; another order is no change. The
// block goes to the end of the transcript (FG18): the prompt that was sent stays as it is.
//
// An exact prompt has no sections that a message could name. So there is nothing to tell when either side is one.
func Changes(previous, current []dialect.PromptSection) (b dialect.Block, changed bool) {
	exact := func(s dialect.PromptSection) bool { return s.Name == "" }
	if slices.ContainsFunc(previous, exact) || slices.ContainsFunc(current, exact) {
		return dialect.Block{}, false
	}
	find := func(in []dialect.PromptSection, name string) (dialect.PromptSection, bool) {
		i := slices.IndexFunc(in, func(s dialect.PromptSection) bool { return s.Name == name && !s.Removed })
		if i < 0 {
			return dialect.PromptSection{}, false
		}
		return in[i], true
	}
	var changes []dialect.PromptSection
	for _, s := range current {
		if old, ok := find(previous, s.Name); !s.Removed && (!ok || string(old.Text) != string(s.Text)) {
			changes = append(changes, s)
		}
	}
	for _, s := range previous {
		if _, ok := find(current, s.Name); !s.Removed && !ok {
			changes = append(changes, dialect.PromptSection{Name: s.Name, Removed: true})
		}
	}
	return dialect.Block{Kind: dialect.BlockSystem, System: dialect.SystemChange{Sections: changes}}, len(changes) > 0
}

// Text returns the system prompt that sections make: those with a text, with an empty line between them.
func Text(sections []dialect.PromptSection) string {
	all := make([]string, len(sections))
	for i, s := range sections {
		all[i] = string(s.Text)
	}
	return joinTexts(all...)
}

// updateText returns changed sections as the model reads them in the middle of a conversation.
func updateText(sections []dialect.PromptSection) string {
	all := make([]string, len(sections))
	for i, s := range sections {
		if s.Removed {
			all[i] = fill("prompt/section_removed.txt", "name", s.Name)
		} else {
			all[i] = fill("prompt/section_updated.txt", "name", s.Name, "content", string(s.Text))
		}
	}
	return joinTexts(all...)
}

func joinTexts(all ...string) string {
	return strings.Join(slices.DeleteFunc(all, func(s string) bool { return s == "" }), "\n\n")
}

// Limit names a limit of a run as the notice about it does (DV-03, FG45).
type Limit string

// The limits that a run is told about.
const (
	TurnLimit   Limit = "turn"
	TimeLimit   Limit = "time"
	TokenLimit  Limit = "token"
	BudgetLimit Limit = "budget"
)

// LimitNotice returns the block that tells the model that the run came near a limit (FG45, WI43). percent is the share
// at which the notice is sent, not the use that was measured, so the text of a limit is always the same.
func LimitNotice(limit Limit, percent int) dialect.Block {
	return dialect.Block{
		Kind: dialect.BlockNotice,
		Text: []byte(fill("engine/limit_notice.txt", "percent", fmt.Sprint(percent), "limit", string(limit))),
	}
}

// MemoryLate returns the block for a run that started without its memory core, because it did not arrive in time (FG25).
func MemoryLate() dialect.Block { return notice("engine/memory_late.txt") }

// SandboxReplaced returns the block for a run whose sandbox was replaced by a new one (GR649).
func SandboxReplaced() dialect.Block { return notice("engine/sandbox_replaced.txt") }

// SandboxCommandsLost returns the block that names the commands that were not run again after their sandbox was lost, one
// per line.
func SandboxCommandsLost(commands string) dialect.Block {
	return dialect.Block{Kind: dialect.BlockNotice, Text: []byte(fill("engine/sandbox_repeat_stopped.txt", "commands", commands))}
}

// SandboxOutputChanged returns the block for a command that ended the same way when it was run again and wrote other output.
func SandboxOutputChanged() dialect.Block { return notice("engine/sandbox_output_changed.txt") }

// FinishSmaller returns the block for a run whose person keeps the approved size (RC80). bound is the size in the words of
// the host, for example "5 files".
func FinishSmaller(bound string) dialect.Block {
	return dialect.Block{Kind: dialect.BlockNotice, Text: []byte(fill("engine/finish_smaller.txt", "bound", bound))}
}

func notice(text string) dialect.Block {
	return dialect.Block{Kind: dialect.BlockNotice, Text: []byte(texts.Get(text))}
}

// fill returns a text of conformance/texts with its placeholders filled, given as name and value in turn. A value is not
// read again: one that holds {{name}} stays as it is.
func fill(text string, values ...string) string {
	for i := 0; i < len(values); i += 2 {
		values[i] = "{{" + values[i] + "}}"
	}
	return strings.NewReplacer(values...).Replace(texts.Get(text))
}

// trim removes the white space around a text, as the legacy code does. JavaScript counts U+FEFF and not U+0085.
func trim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r == '\uFEFF' || r != '\u0085' && unicode.IsSpace(r) })
}
