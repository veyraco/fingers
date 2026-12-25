package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/prompt"
)

// maxInstructions bounds one file of instructions. It goes out with every model call.
const maxInstructions = 64 << 10

// instructions is what the folder of a run says to the model.
type instructions struct {
	files  []prompt.File
	skills []prompt.Skill
}

var builtinTools = []string{"read", "bash", "edit", "write", "grep", "find", "ls"}

// systemText returns the system text of the command line. only are the tools of the run; nil means all seven. memory says that
// the model has the two tools of the memory too, which only does not name.
func systemText(only []string, memory bool, folder string, found instructions) (string, error) {
	in := prompt.Input{Folder: folder, Project: found.files, Skills: found.skills}
	for _, name := range builtinTools {
		if tool, ok := prompt.BuiltinTool(name); ok && (only == nil || slices.Contains(only, name)) {
			in.Tools = append(in.Tools, tool)
		}
	}
	if memory && folder == "" {
		for _, name := range []string{toolRecall, toolRemember} {
			file := "tools/memory/" + strings.TrimPrefix(name, "memory_")
			in.Tools = append(in.Tools, prompt.Tool{
				Name: name, Snippet: texts.Get(file + "_snippet.txt"),
				Rules: []string{strings.ReplaceAll(texts.Get(file+"_guideline.txt"), "{{tool}}", name)},
			})
		}
	}
	sections, err := prompt.CommandLine.Sections(in)
	return prompt.Text(sections), err
}

// readInstructions reads AGENTS.md of the working folder and of the folders above it up to the root of its repository, the
// outermost first, and the skills of <folder>/.agents/skills/<name>/SKILL.md.
//
// They are texts for the model and nothing else: no line of them is a setting, and nothing in them runs. A link that leads out
// of the repository is not followed: a repository of somebody else could otherwise send a file of this person to the provider.
func readInstructions(folder string) (instructions, error) {
	var out instructions
	top := repositoryOf(folder)
	root, err := os.OpenRoot(top)
	if err != nil {
		return out, err
	}
	defer root.Close()
	inside, err := filepath.Rel(top, folder)
	if err != nil {
		return out, err
	}
	inside = filepath.ToSlash(inside)

	folders := []string{"."}
	if inside != "." {
		at := ""
		for step := range strings.SplitSeq(inside, "/") {
			at = path.Join(at, step)
			folders = append(folders, at)
		}
	}
	for _, at := range folders {
		if err := out.addFile(root, top, path.Join(at, "AGENTS.md")); err != nil {
			return out, err
		}
	}

	skills := path.Join(inside, ".agents/skills")
	list, err := fs.ReadDir(root.FS(), skills)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return out, err
	}
	for _, entry := range list {
		if entry.Type().IsRegular() { // a file beside the skills
			continue
		}
		if err := out.addSkill(root, top, path.Join(skills, entry.Name(), "SKILL.md"), entry.Name()); err != nil {
			return out, err
		}
	}
	return out, nil
}

// repositoryOf returns the nearest folder, from folder upwards, that holds .git. Without one it is folder itself: what lies
// above belongs to somebody else.
func repositoryOf(folder string) string {
	for at := folder; ; at = filepath.Dir(at) {
		if _, err := os.Lstat(filepath.Join(at, ".git")); err == nil {
			return at
		}
		if at == filepath.Dir(at) {
			return folder
		}
	}
}

// readText reads a file of the root. ok is false when there is none.
func readText(root *os.Root, name string) (text string, ok bool, err error) {
	info, err := os.Stat(filepath.Join(root.Name(), name))
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() { // opening a pipe would wait for ever
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("instructions: %w", err)
	}
	f, err := os.Open(filepath.Join(root.Name(), name))
	if err != nil {
		return "", false, fmt.Errorf("instructions: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxInstructions+1))
	if err != nil {
		return "", false, fmt.Errorf("instructions: %w", err)
	}
	if len(raw) > maxInstructions {
		return "", false, fmt.Errorf("instructions: %s is longer than %d bytes", name, maxInstructions)
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD"), true, nil
}

func (in *instructions) addFile(root *os.Root, top, name string) error {
	text, ok, err := readText(root, name)
	if ok {
		in.files = append(in.files, prompt.File{Path: filepath.Join(top, filepath.FromSlash(name)), Text: text})
	}
	return err
}

// addSkill adds a skill to the index of the prompt. The model reads the file itself when it needs the skill. A skill without a
// description is left out: nothing would tell the model when to read it.
func (in *instructions) addSkill(root *os.Root, top, name, folder string) error {
	text, ok, err := readText(root, name)
	if !ok {
		return err
	}
	head := frontMatter(text)
	if head["description"] == "" {
		return nil
	}
	if head["name"] == "" {
		head["name"] = folder
	}
	in.skills = append(in.skills, prompt.Skill{
		Name: head["name"], Description: head["description"], Path: filepath.Join(top, filepath.FromSlash(name)),
		Hidden: head["disable-model-invocation"] == "true",
	})
	return nil
}

// frontMatter reads the lines "name: value" between the two lines "---" at the start of a text. Indented lines carry a value
// on, joined by spaces. That is the part of YAML that skills use; other forms are left out.
func frontMatter(text string) map[string]string {
	out := map[string]string{}
	head, ok := strings.CutPrefix(strings.ReplaceAll(text, "\r\n", "\n"), "---\n")
	if !ok {
		return out
	}
	name := ""
	for line := range strings.SplitSeq(head, "\n") {
		if strings.TrimRight(line, " ") == "---" {
			return out
		}
		if line != strings.TrimLeft(line, " \t") {
			out[name] = strings.TrimSpace(out[name] + " " + strings.TrimSpace(line))
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(key)
		switch value = strings.TrimSpace(value); {
		case value == ">" || value == "|" || value == ">-" || value == "|-":
			value = "" // the text is on the next lines
		case len(value) > 1 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0]:
			value = value[1 : len(value)-1]
		}
		out[name] = value
	}
	return map[string]string{} // it never ended, so it was no head
}
