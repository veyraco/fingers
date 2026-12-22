package texts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

// Every file of the index is reachable, with the bytes the index records.
func TestGetReturnsEveryTextOfTheIndex(t *testing.T) {
	data, err := os.ReadFile("index.json")
	if err != nil {
		t.Fatal(err)
	}
	var index struct {
		Texts []struct {
			File   string `json:"file"`
			SHA256 string `json:"sha256"`
		} `json:"texts"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Texts) == 0 {
		t.Fatal("the index lists no text")
	}
	for _, entry := range index.Texts {
		sum := sha256.Sum256([]byte(Get(entry.File)))
		if got := hex.EncodeToString(sum[:]); got != entry.SHA256 {
			t.Errorf("Get(%q) has SHA-256 %s, the index says %s", entry.File, got, entry.SHA256)
		}
	}
}

// Files that are embedded but are no texts count as unknown names.
func TestGetPanicsOutsideTheIndex(t *testing.T) {
	for _, name := range []string{
		"", "prompt", "prompt/absent.txt", "./prompt/preamble.txt", "/prompt/preamble.txt",
		"index.json", "README.md", "extract.py", "texts.go",
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Get(%q) did not panic", name)
				}
			}()
			Get(name)
		}()
	}
}
