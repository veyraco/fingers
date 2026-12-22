// Package texts gives Go code the texts of this folder: what Fingers shows a model, byte for byte. Every package of
// the root module reads them here and nowhere else, so that each text has one source (GR631). The folder's README.md
// says how a text is written and how a placeholder is filled.
package texts

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"strconv"
	"sync"
)

// The whole folder, so that a new group of texts needs no change here.
//
//go:embed *
var folder embed.FS

// all holds every text of the index by its path. It is read once, on first use, and never written again.
var all = sync.OnceValue(func() map[string]string {
	texts, err := read(folder)
	if err != nil {
		panic(fmt.Sprintf("conformance/texts: %v", err))
	}
	return texts
})

// Get returns the text that index.json lists under name, a path below this folder such as "prompt/preamble.txt".
// Placeholders are not filled. A name that the index does not hold is a mistake in the calling code, so Get panics;
// the other files of the folder (the index itself, for one) are not texts and panic too. Get is safe for concurrent
// use and copies nothing.
func Get(name string) string {
	text, ok := all()[name]
	if !ok {
		panic("conformance/texts: the index holds no text " + strconv.Quote(name))
	}
	return text
}

// read returns every text that the index of the folder lists.
func read(fsys fs.FS) (map[string]string, error) {
	data, err := fs.ReadFile(fsys, "index.json")
	if err != nil {
		return nil, err
	}
	var index struct {
		Texts []struct {
			File string `json:"file"`
		} `json:"texts"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("index.json: %w", err)
	}
	texts := make(map[string]string, len(index.Texts))
	for _, entry := range index.Texts {
		text, err := fs.ReadFile(fsys, entry.File)
		if err != nil {
			return nil, err
		}
		texts[entry.File] = string(text)
	}
	return texts, nil
}
