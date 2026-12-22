// Package texts holds the texts that the request families put into a request, byte for byte.
//
// The files are copies of conformance/texts/dialect/ in the root module: an embedded file cannot lie outside its
// module, and the module dialect stands alone (GR631). A text is changed there, never here; the test of this package
// fails while the two folders differ. The README of conformance/texts says how a placeholder is filled.
package texts

import (
	"embed"
	"strconv"
)

//go:embed *.txt
var folder embed.FS

// Get returns the text in the file name of this folder, such as "no_result.txt". Placeholders are not filled. A name
// that the folder does not hold is a mistake in the calling code, so Get panics. Get is safe for concurrent use.
func Get(name string) string {
	text, err := folder.ReadFile(name)
	if err != nil {
		panic("dialect/texts: there is no text " + strconv.Quote(name))
	}
	return string(text)
}
