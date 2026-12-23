package rpc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The memory of one organization must never reach a model that works for another one, and a checkpoint can come from
// anywhere.
func TestForeignMemory(t *testing.T) {
	const own, foreign = "hands-run:run_1", "hands-run:run_2"
	entry := func(id, key, text string) string {
		return entryLine("custom", id, "", `,"customType":"`+MemoryEntry+`","data":`+toJSON(t, Memory{Key: key, Text: text}))
	}
	section := func(text string) string {
		return `"memory":` + toJSON(t, "<memory>\nWhat the memory remembers from earlier tasks.\n\n"+text+"\n</memory>") + `,`
	}
	system := func(memory string) string {
		return entryLine("message", "s", "", `,"message":{"role":"system","sections":{"preamble":"Be short.",`+memory+`"rules":"None."}}`)
	}
	compaction := func(memory string) string {
		return entryLine("compaction", "c", "s", `,"summary":"short","systemMessage":{"role":"system","sections":{`+memory+
			`"rules":"None."}}`)
	}
	result := func(tool, content, details, failed string) string {
		return entryLine("message", "r", "s", `,"message":{"role":"toolResult","toolCallId":"t1","toolName":"`+tool+
			`","content":`+content+`,"details":`+details+`,"isError":`+failed+`}`)
	}
	edit := func(target, replacement string) string {
		return entryLine("context_edit", "e", "r", `,"targetId":"`+target+`","replacement":`+replacement)
	}
	const (
		found   = `[{"type":"text","text":"Use make."}]`
		removed = `[{"type":"text","text":"[Removed: this memory result belongs to another organization's or session's memory.]"}]`
		ofOther = `{"owner":"` + foreign + `","items":1}`
	)
	for _, c := range []struct{ name, in, want string }{
		{"a section of another run", entry("m", foreign, "Use make.") + system(section("Use make.")),
			entry("m", foreign, "Use make.") + system("")},
		{"a section of nobody", system(section("Use make.")), system("")},
		{"a section with another text", entry("m", own, "Use make.") + system(section("Use make.\n\nAnd more.")),
			entry("m", own, "Use make.") + system("")},
		{"a section of another form", entry("m", own, "Use make.") + system(`"memory":"Use make.",`),
			entry("m", own, "Use make.") + system("")},
		{"an own section", entry("m", own, " Use make.\n\nAnd more.\n") + system(section("Use make.\n\nAnd more.")), ""},
		{"a section that is taken away", system(`"memory":null,`), ""},
		{"no section", system(""), ""},
		{"a section that a compaction saved", system("") + compaction(section("Use make.")), system("") + compaction("")},
		{"a result of another run", result("memory_recall", found, ofOther, "false"),
			result("memory_recall", removed, "{}", "false")},
		{"an error of another run", result("memory_remember", found, ofOther, "true"),
			result("memory_remember", removed, "{}", "true")},
		{"a result of nobody", result("memory_remember", found, `{"items":1}`, "false"),
			result("memory_remember", removed, "{}", "false")},
		{"an error of nobody", result("memory_recall", found, `{}`, "true"), ""},
		{"an own result", result("memory_recall", found, `{"owner":"`+own+`"}`, "false"), ""},
		{"a result of another tool", result("read", found, ofOther, "false"), ""},
		{"an edit of a foreign result", result("memory_recall", found, ofOther, "false") + edit("r", `{"content":"Use make."}`),
			result("memory_recall", removed, "{}", "false") + edit("r", `{"content":`+removed+`}`)},
		{"an edit that takes a foreign result away", result("memory_recall", found, ofOther, "false") + edit("r", "null"),
			result("memory_recall", removed, "{}", "false") + edit("r", "null")},
		{"an edit of something else", system("") + edit("s", `{"content":"Be long."}`), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, es := readEntries(t, header+c.in)
			out, changed, err := withoutForeignMemory(es, own)
			if err != nil {
				t.Fatal(err)
			}
			var got, before strings.Builder
			for i, e := range out {
				got.WriteString(string(e.Raw) + "\n")
				before.WriteString(string(es[i].Raw) + "\n")
			}
			if c.want == "" {
				c.want = c.in
			}
			if got.String() != c.want || changed > 0 != (c.want != c.in) {
				t.Errorf("%d entries changed:\n%swant\n%s", changed, got.String(), c.want)
			}
			if before.String() != c.in {
				t.Error("the entries that came in were changed")
			}
		})
	}

	for _, mode := range []string{"resume", "fork"} {
		bubble(t, mode, func(t *testing.T) {
			c := begin(t, &script{})
			c.configure(nil)
			text := header + system(section("Use make.")) + result("memory_recall", found, ofOther, "false")
			path := filepath.Join(c.checkpoints(), "a.jsonl")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			load := object{"type": "checkpoint_import", "id": "1", "path": path, "sha256": hashOf([]byte(text)), "mode": mode}
			if mode == "fork" {
				load["entry_id"] = "r"
			}
			c.send(load)
			c.send(c.prompt("2", "Go."))
			c.result("completed", "completed")
			sent := toJSON(t, c.host.session.calls[0])
			if strings.Contains(sent, "Use make.") || !strings.Contains(sent, removed) || !strings.Contains(sent, "Be short.") {
				t.Errorf("the model reads %s", sent)
			}
			if line, _ := c.logged("memory of another run removed from a checkpoint"); line["entries"] != 2.0 {
				t.Errorf("the line of the log is %v", line)
			}
			if key := c.host.session.link.MemoryKey(); key != own {
				t.Errorf("the memory is that of %s", key)
			}
			c.end()
		})
	}
}
