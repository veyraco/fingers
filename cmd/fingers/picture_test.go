package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/veyraco/fingers/rpc"
)

// pictureOf encodes an empty picture of this size.
func pictureOf(t *testing.T, kind string, width, height int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, width, height))
	var b bytes.Buffer
	var err error
	switch kind {
	case "png":
		err = png.Encode(&b, img)
	case "jpeg":
		err = jpeg.Encode(&b, img, nil)
	case "gif":
		err = gif.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// webpOf is the start of a WebP file of 5 x 7 pixels with this first chunk.
func webpOf(chunk string) []byte {
	b := make([]byte, 40)
	copy(b, "RIFF\x20\x00\x00\x00WEBP"+chunk)
	switch chunk {
	case "VP8 ":
		copy(b[23:], "\x9d\x01\x2a\x05\x00\x07\x00")
	case "VP8L":
		b[20] = 0x2f
		binary.LittleEndian.PutUint32(b[21:], 4|6<<14)
	case "VP8X":
		b[24], b[27] = 4, 6
	}
	return b
}

func fileOf(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	write(t, path, string(data))
	return path
}

// TestPictureKinds: the kind comes from the first bytes, whatever the name says.
func TestPictureKinds(t *testing.T) {
	for kind, data := range map[string][]byte{
		"image/png": pictureOf(t, "png", 5, 7), "image/jpeg": pictureOf(t, "jpeg", 5, 7), "image/gif": pictureOf(t, "gif", 5, 7),
		"image/webp": webpOf("VP8 "),
	} {
		got, err := readPicture(fileOf(t, "notes.txt", data))
		if err != nil || got.Type != kind || got.Data != base64.StdEncoding.EncodeToString(data) {
			t.Errorf("%s: %q, %v", kind, got.Type, err)
		}
	}
	for _, chunk := range []string{"VP8 ", "VP8L", "VP8X"} {
		if w, h := webpSize(webpOf(chunk)); w != 5 || h != 7 {
			t.Errorf("%q: %d x %d, want 5 x 7", chunk, w, h)
		}
	}
}

// TestPictureRefused: what is no picture, too large or no ordinary file is refused, and nothing waits for it.
func TestPictureRefused(t *testing.T) {
	good := pictureOf(t, "png", 5, 7)
	folder := t.TempDir()
	pipe := filepath.Join(folder, "pipe.png")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(folder, "link.png")
	if err := os.Symlink(fileOf(t, "real.png", good), link); err != nil {
		t.Fatal(err)
	}
	// An animation: its chunk stands before the first picture data, right behind the header of 33 bytes.
	animation := append(append(append([]byte{}, good[:33]...), "\x00\x00\x00\x00acTL\x00\x00\x00\x00"...), good[33:]...)
	for _, c := range []struct{ name, path, want string }{
		{"a text with the name of a picture", fileOf(t, "x.png", []byte("hello")), "not a picture"},
		{"an empty file", fileOf(t, "x.png", nil), "not a picture"},
		{"an animation", fileOf(t, "x.png", animation), "not a picture"},
		{"too many bytes", fileOf(t, "x.png", append(good, make([]byte, maxPictureBytes)...)), "larger than 3750000 bytes"},
		{"too many pixels", fileOf(t, "x.png", pictureOf(t, "png", maxPictureSide+1, 1)), "8001 x 1 pixels"},
		{"a cut file", fileOf(t, "x.png", good[:12]), "cannot be read"},
		{"a pipe", pipe, "is a pipe"},
		{"a link", link, "symbolic link"},
		{"a folder", folder, "is a folder"},
		{"a device", os.DevNull, "is a device"},
		{"no file", filepath.Join(folder, "gone.png"), "no such file"},
	} {
		if _, err := readPicture(c.path); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// The bounds themselves pass.
	whole := append(good, make([]byte, maxPictureBytes-len(good))...)
	for _, data := range [][]byte{whole, pictureOf(t, "png", maxPictureSide, 1)} {
		if _, err := readPicture(fileOf(t, "x.png", data)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
	}
}

// TestPictureFlag: -picture can be repeated, the file of the settings does not double it, and a model without pictures is
// refused before anything starts.
func TestPictureFlag(t *testing.T) {
	t.Setenv("A_KEY", "")
	settings := fileOf(t, "settings.json", []byte(goodSettings))
	withImages := fileOf(t, "settings.json", []byte(strings.Replace(goodSettings, `"window"`, `"images":true,"window"`, 1)))
	args := []string{"-picture", "a.png", "-picture", "b.png", "do it"}
	cfg, err := readConfig("run", append([]string{"-config", withImages}, args...), &syncText{})
	if err != nil || strings.Join(cfg.pictures, " ") != "a.png b.png" {
		t.Errorf("the pictures are %q, %v", cfg.pictures, err)
	}
	_, err = readConfig("run", append([]string{"-config", settings}, args...), &syncText{})
	if err == nil || !strings.Contains(err.Error(), "takes no pictures") || exitCode(err) != exitUsage {
		t.Errorf("a model without pictures: %v", err)
	}
}

// withPictures are the settings of a model that takes pictures.
func withPictures(folder string) *config {
	cfg := settingsOf(folder)
	cfg.Models[0].Images = true
	return cfg
}

// TestRunPicture: the picture of run goes to the model, and a session that is carried on still has it.
func TestRunPicture(t *testing.T) {
	data := pictureOf(t, "png", 5, 7)
	encoded := base64.StdEncoding.EncodeToString(data)
	bubble(t, "sent and kept", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		cfg := withPictures(w.folder)
		cfg.session = filepath.Join(w.folder, "session.jsonl")
		cfg.pictures = []string{fileOf(t, "shot", data)}
		for i, prompt := range []string{"What is this?", "And again?"} {
			p := &provider{answers: []said{{text: "A square."}}}
			if ran := task(t, cfg, p, w, prompt); ran.err != nil {
				t.Fatal(ran.err)
			}
			if n := strings.Count(p.sent[0], encoded); n != 1 || !strings.Contains(p.sent[0], "image/png") {
				t.Errorf("run %d sent the picture %d times", i+1, n)
			}
			cfg.pictures = nil // the second run has it from the file only
		}
	})
	bubble(t, "a refused file", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		cfg := withPictures(w.folder)
		cfg.pictures = []string{fileOf(t, "x.png", []byte("hello"))}
		p := &provider{answers: []said{{text: "No."}}}
		if ran := task(t, cfg, p, w, "Look."); ran.err == nil || len(p.requests()) != 0 {
			t.Errorf("it ran with %d requests, %v", len(p.requests()), ran.err)
		}
	})
}

// TestChatPicture: /picture adds to the next message. During a run it does not steer and answers no question.
func TestChatPicture(t *testing.T) {
	data := pictureOf(t, "jpeg", 5, 7)
	encoded := base64.StdEncoding.EncodeToString(data)
	bubble(t, "the next message", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "Done."}}}
		errs := &syncText{}
		typeLine, end := atKeyboard(t, withPictures(w.folder), p, w, errs)
		typeLine("/picture '" + fileOf(t, "my shot.png", data) + "'")
		if len(p.requests()) != 0 {
			t.Fatal("the command was sent as a message")
		}
		typeLine("What is this?")
		typeLine("And now?")
		if err := end(); err != nil {
			t.Fatal(err)
		}
		sent := p.requests()
		if len(sent) != 2 || strings.Count(sent[0], encoded) != 1 || strings.Count(sent[1], encoded) != 1 {
			t.Errorf("want the picture once in the first message and in what is kept of it, got %d requests", len(sent))
		}
	})
	bubble(t, "during a run", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		w.does = func(string, string, json.RawMessage) (string, bool) {
			time.Sleep(10 * time.Second)
			return "text", false
		}
		p := &provider{answers: []said{{calls: []saidCall{{"toolu_1", "read", `{"path":"a"}`}}}, {text: "Done."}}}
		errs := &syncText{}
		typeLine, end := atKeyboard(t, withPictures(w.folder), p, w, errs)
		typeLine("Work.")
		typeLine("/picture " + fileOf(t, "shot", data))
		typeLine("Look at this.")
		time.Sleep(time.Minute)
		if err := end(); err != nil {
			t.Fatal(err)
		}
		sent := p.requests()
		if len(sent) != 3 || strings.Contains(sent[1], "Look at this.") || strings.Contains(sent[1], encoded) ||
			!strings.Contains(sent[2], "Look at this.") || !strings.Contains(sent[2], encoded) ||
			!strings.Contains(errs.String(), "does not steer") {
			t.Errorf("the message with the picture is one of its own, after the run: %d requests, %s", len(sent), errs)
		}
	})
	bubble(t, "a model without pictures, and a picture without a message", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "Done."}}}
		errs := &syncText{}
		typeLine, end := atKeyboard(t, settingsOf(w.folder), p, w, errs)
		typeLine("/picture " + fileOf(t, "shot", data))
		typeLine("Hello.")
		if err := end(); err != nil {
			t.Fatal(err)
		}
		if sent := p.requests(); len(sent) != 1 || strings.Contains(sent[0], encoded) || !strings.Contains(errs.String(), "takes no pictures") {
			t.Errorf("a model without pictures: %s", errs)
		}
		typeLine, end = atKeyboard(t, withPictures(w.folder), p, w, errs)
		typeLine("/picture " + fileOf(t, "shot", data))
		if err := end(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(errs.String(), "not sent: 1 picture") {
			t.Errorf("the held picture was dropped in silence: %s", errs)
		}
	})
}

// TestPictureLeftOut: the managed mode refuses no picture for a model that takes none, and says that the model did not get it.
func TestPictureLeftOut(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString(pictureOf(t, "png", 5, 7))
	bubble(t, "told", func(t *testing.T) {
		p := &provider{answers: []said{{text: "I see a note."}}}
		talk := openTest(t, otherDoor{key: "own"}, rpc.Configure{}, p, newWorkshop(t.TempDir()), nil)
		err := talk.Send(t.Context(), rpc.Message{
			Mode: rpc.Prompt, Text: "Look.", Images: []rpc.Image{{Type: "image/png", Data: encoded}},
			Accepted: func(rpc.Disposition, *rpc.Memory) *rpc.Memory { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		<-talk.settled()
		door, ok := talk.link.(otherDoor)
		if !ok {
			t.Fatal("another door")
		}
		told, ok := door.errs.(*syncText)
		if !ok || !strings.Contains(told.String(), "takes no pictures: it gets a note") {
			t.Errorf("nothing was told about the picture: %v", door.errs)
		}
		if sent := p.requests(); len(sent) != 1 || strings.Contains(sent[0], encoded) || !strings.Contains(sent[0], "image omitted") {
			t.Errorf("want the note in place of the picture: %q", sent)
		}
	})
}
