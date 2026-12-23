package rpc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	s := &secrets{}
	s.add("abc") // too short to be told from other text
	s.add("inner")
	s.add("outer-inner-outer")
	s.addHeaders(map[string]Secret{
		"X-Api-Key": "value-of-the-key", "Cookie": "id=12345", "X-Version": "2024-01-01", "X-Token": "short",
	})
	for text, want := range map[string]string{
		"abc 2024-01-01 short":           "abc 2024-01-01 short",
		"outer-inner-outer":              redacted, // no piece of the longer one stays
		"inner outer value-of-the-key.":  redacted + " outer " + redacted + ".",
		"Cookie: id=12345; id=123":       "Cookie: " + redacted + "; id=123",
		"value-of-the-keyvalue-of-the-k": redacted + "value-of-the-k",
	} {
		if got := s.redact(text); got != want {
			t.Errorf("%q becomes %q, want %q", text, got, want)
		}
	}
}

// The end of a text that goes on waits while it may be the beginning of a secret, and only then.
func TestCut(t *testing.T) {
	s := &secrets{}
	s.add("inner-one")
	s.add("inner-one-and-more")
	s.add("aab-aab-c")
	for _, c := range []struct{ text, clean, end string }{
		{"", "", ""},
		{"nothing here", "nothing here", ""},
		{"it is in", "it is ", "in"},
		{"it is inn, no", "it is inn, no", ""},
		{"inner-one", "", "inner-one"}, // the longer one can still come
		{"inner-one.", redacted + ".", ""},
		{"inner-one-and-more, i", redacted + ", ", "i"},
		{"inner-one-and-less", redacted + "-and-less", ""},
		{"aab-aab-aab-", "aab-", "aab-aab-"}, // it begins again inside of what looked like it
		{"aab-aab-aab-c", "aab-" + redacted, ""},
	} {
		if clean, end := s.cut(c.text); clean != c.clean || end != c.end {
			t.Errorf("%q gives %q and %q, want %q and %q", c.text, clean, end, c.clean, c.end)
		}
	}
	// However the text is cut into pieces, the secret does not leave, and nothing else is lost.
	const text = "ainner-one-and-more b inner-one c inner- aab-aab-aab-c"
	const want = "a" + redacted + " b " + redacted + " c inner- aab-" + redacted
	for size := 1; size <= len(text); size++ {
		out, end := "", ""
		for at := 0; at < len(text); at += size {
			var clean string
			clean, end = s.cut(end + text[at:min(at+size, len(text))])
			out += clean
		}
		if out += s.redact(end); out != want {
			t.Errorf("in pieces of %d it is %q, want %q", size, out, want)
		}
	}
}

// However a secret is escaped, it goes, and what is left is the same JSON.
func TestRedactJSON(t *testing.T) {
	const secret = `a"b/cé` + "\n"
	s := &secrets{}
	s.add(secret)
	for text, want := range map[string]string{
		`{"k":"a\"b/cé\n"}`:                              `{"k":"` + redacted + `"}`,
		`{"k":"x\u0061\u0022b\/c\u00e9\u000ay","n":1.0}`: `{"k":"x` + redacted + `y","n":1.0}`,
		`{"a\"b/cé\n":1}`:                                `{"` + redacted + `":1}`,
		`{"k":"a","b":"\u0061\/"}`:                       `{"k":"a","b":"\u0061\/"}`, // untouched to the byte
		// A tool printed a file of JSON: the secret stands escaped inside a text.
		`{"out":"{\"k\":\"a\\\"b/cé\\n\"}"}`: `{"out":"{\"k\":\"` + redacted + `\"}"}`,
	} {
		clean, found := s.redactJSON([]byte(text))
		if string(clean) != want || found != (text != want) || !json.Valid(clean) {
			t.Errorf("%s becomes %s, %v, want %s", text, clean, found, want)
		}
	}
	// A secret that looks like JSON does not take the structure with it.
	s.add(`","b":"`)
	if clean, found := s.redactJSON([]byte(`{"a":"1","b":"2"}`)); found || string(clean) != `{"a":"1","b":"2"}` {
		t.Errorf("the text became %s", clean)
	}
}

func TestSecretsDoNotPrint(t *testing.T) {
	c := Credentials{Provider: "p", Secret: testKey, Headers: map[string]Secret{"X": testKey}}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		string(raw), fmt.Sprint(c), fmt.Sprintf("%+v", &c), fmt.Sprintf("%#v", c), fmt.Sprintf("%q", c.Secret),
	} {
		if strings.Contains(text, testKey) || !strings.Contains(text, redacted) {
			t.Errorf("it prints %s", text)
		}
	}
}

func TestLog(t *testing.T) {
	out := &buffer{}
	s := &secrets{}
	s.add(testKey)
	l := newLogger(About{Version: "1.2.3", Log: out}, s)
	l.setRun("run_1", "")
	l.setTrace(trace{id: traceID, span: callerID})
	l.info("one", fields{
		"run_id": "another", "url": "https://example.com/" + testKey, "Authorization": "x", "n": 3, "err": errors.New("no"),
		"list": []any{map[string]any{"token": "x", "ok": true}}, "struct": struct{ Password, Name string }{"x", "y"},
		"broken": func() {},
	})
	l.write("debug", "two", nil)
	var got object
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatalf("%v in %s", err, out)
	}
	delete(got, "time")
	if text, want := toJSON(t, got), `{"Authorization":"[redacted]","broken":"[not readable]","env":"local","err":"no",`+
		`"level":"info","list":[{"ok":true,"token":"[redacted]"}],"msg":"one","n":3,"run_id":"run_1","service":"fingers",`+
		`"span_id":"`+callerID+`","struct":{"Name":"y","Password":"[redacted]"},"trace_id":"`+traceID+`",`+
		`"url":"https://example.com/[redacted]","version":"1.2.3"}`; text != want {
		t.Errorf("the line is\n%s\nwant\n%s", text, want)
	}
	newLogger(About{}, s).info("nobody reads it", nil)
	newLogger(About{Log: writer(func([]byte) (int, error) { return 0, io.ErrShortWrite })}, s).info("lost", nil)
}
