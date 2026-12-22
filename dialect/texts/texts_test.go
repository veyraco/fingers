package texts

import (
	"io/fs"
	"os"
	"slices"
	"testing"
)

// source is the folder whose files the files here are copies of.
const source = "../../conformance/texts/dialect"

func TestTheFilesEqualTheirSource(t *testing.T) {
	names := func(fsys fs.FS) []string {
		files, err := fs.ReadDir(fsys, ".")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range files {
			out = append(out, f.Name())
		}
		return out
	}
	want := names(os.DirFS(source))
	if len(want) == 0 {
		t.Fatal("the source folder is empty")
	}
	if got := names(folder); !slices.Equal(got, want) {
		t.Fatalf("the files are %q, the source has %q", got, want)
	}
	for _, name := range want {
		text, err := os.ReadFile(source + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if got := Get(name); got != string(text) {
			t.Errorf("%s holds %q, the source %q", name, got, text)
		}
	}
}

func TestGetPanicsForAnUnknownName(t *testing.T) {
	for _, name := range []string{"", ".", "absent.txt", "texts.go", "dialect/no_result.txt"} {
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
