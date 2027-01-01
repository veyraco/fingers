package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // DecodeConfig reads the size of these three
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"github.com/veyraco/fingers/rpc"
)

// Pictures that a person gives to run (-picture) and chat (/picture).
//
// The rules:
//
//   - Only a path that the person typed, as a flag or as a line, is read here, with the rights of this program. No path that
//     a model or a tool names comes this way.
//   - Only an ordinary file is opened. A link, a folder, a pipe, a socket and a device are refused, and nothing waits for one.
//   - The kind comes from the first bytes of the file and never from its name.
//   - The kinds and the bounds are those of the tool read (tools/PROTOCOL.md). A picture stays in the conversation, so one that
//     a provider refuses would fail every later request too.
//   - A model whose settings do not say that it takes pictures gets none: the refusal comes before anything is sent.
//   - A picture goes to the session as the Images of an rpc.Message, the same way as in the managed mode. There is no second way.

const (
	maxPictureBytes = 3_750_000 // before base64
	maxPictureSide  = 8_000     // pixels
	maxPictures     = 20        // of one message, as in the managed mode
)

// pictureCommand is the word that begins the line of chat which adds a picture to the next message.
const pictureCommand = "/picture"

// takesPictures is the refusal for a model that gets no pictures.
func takesPictures(m model) error {
	if m.Images {
		return nil
	}
	return fmt.Errorf("the model %s takes no pictures: the settings do not say \"images\": true for it. Nothing was sent", m.alias())
}

// readPicture reads the file of a picture. Every refusal says in plain words what is wrong with it.
func readPicture(path string) (rpc.Image, error) {
	data, err := readOrdinary(path, maxPictureBytes)
	if err != nil {
		return rpc.Image{}, err
	}
	kind, err := checkPicture(data)
	if err != nil {
		return rpc.Image{}, fmt.Errorf("%s: %w", path, err)
	}
	return rpc.Image{Type: kind, Data: base64.StdEncoding.EncodeToString(data)}, nil
}

// readOrdinary returns the content of an ordinary file of at most most bytes.
func readOrdinary(path string, most int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if err := ordinary(path, info.Mode()); err != nil {
		return nil, err // before it is opened: opening a device can do something
	}
	// The file can be changed between the two calls. So a link is not followed, an open never waits for the other end of a
	// pipe, and what was opened is looked at again.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil {
		return nil, err
	}
	if err := ordinary(path, info.Mode()); err != nil {
		return nil, err
	}
	// One byte more than allowed tells a file that is too large, also one that grows or states no size.
	data, err := io.ReadAll(io.LimitReader(f, most+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > most {
		return nil, fmt.Errorf("%s is larger than %d bytes, the largest picture that is sent", path, most)
	}
	return data, nil
}

func ordinary(path string, mode fs.FileMode) error {
	var what string
	switch {
	case mode.IsRegular():
		return nil
	case mode&fs.ModeSymlink != 0:
		what = "a symbolic link; name the file itself"
	case mode.IsDir():
		what = "a folder"
	case mode&fs.ModeNamedPipe != 0:
		what = "a pipe"
	case mode&fs.ModeSocket != 0:
		what = "a socket"
	case mode&fs.ModeDevice != 0:
		what = "a device"
	default:
		what = "no ordinary file"
	}
	return fmt.Errorf("%s is %s, and a picture is read from an ordinary file only", path, what)
}

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

// checkPicture returns the type of a picture that can be sent to a model, or why it cannot. A file of the person and a
// result of a tool server go this one way.
func checkPicture(data []byte) (string, error) {
	kind := pictureKind(data)
	if kind == "" {
		return "", errors.New("it is not a picture that a model can look at: PNG, JPEG, GIF or WebP, told by the content " +
			"and not by the name")
	}
	width, height := pictureSize(kind, data)
	switch {
	case len(data) > maxPictureBytes:
		return "", fmt.Errorf("it is larger than %d bytes, the largest picture that is sent", maxPictureBytes)
	case width <= 0 || height <= 0:
		return "", errors.New("the size of the picture cannot be read; it may be damaged")
	case width > maxPictureSide || height > maxPictureSide:
		return "", fmt.Errorf("it is %d x %d pixels; the longest side that is sent is %d", width, height, maxPictureSide)
	}
	return kind, nil
}

// pictureKind returns the media type that the first bytes show, or nothing.
func pictureKind(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")) && len(data) > 3 && data[3] != 0xf7: // 0xf7: lossless JPEG
		return "image/jpeg"
	case bytes.HasPrefix(data, pngSignature) && !animated(data):
		return "image/png"
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

// animated reports whether a PNG announces an animation before its first picture data.
func animated(data []byte) bool {
	// A chunk is its length, its type, the data and four bytes of a check.
	for at := len(pngSignature); at+8 <= len(data); {
		switch string(data[at+4 : at+8]) {
		case "acTL":
			return true
		case "IDAT":
			return false
		}
		at += 12 + int(binary.BigEndian.Uint32(data[at:]))
	}
	return false
}

// pictureSize reads the width and the height out of the header. It decodes no picture. Zeros: they cannot be read.
func pictureSize(kind string, data []byte) (width, height int) {
	if kind == "image/webp" {
		return webpSize(data)
	}
	c, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0
	}
	return c.Width, c.Height
}

// webpSize reads the first chunk of a WebP file, which the standard library does not know.
func webpSize(data []byte) (width, height int) {
	if len(data) < 30 {
		return 0, 0
	}
	little := func(b []byte) (n int) {
		for i := len(b) - 1; i >= 0; i-- {
			n = n<<8 | int(b[i])
		}
		return n
	}
	switch string(data[12:16]) {
	case "VP8 ": // lossy: after the tag of the frame and its start code, 14 bits each
		if string(data[23:26]) == "\x9d\x01\x2a" {
			return little(data[26:28]) & 0x3fff, little(data[28:30]) & 0x3fff
		}
	case "VP8L": // lossless: after its signature, 14 bits each, one less than the side
		if data[20] == 0x2f {
			bits := little(data[21:25])
			return bits&0x3fff + 1, bits>>14&0x3fff + 1
		}
	case "VP8X": // extended: the canvas, 24 bits each, one less than the side
		return little(data[24:27]) + 1, little(data[27:30]) + 1
	}
	return 0, 0
}

// readPictures reads the files of the flag -picture.
func readPictures(paths []string) (out []rpc.Image, err error) {
	for _, path := range paths {
		picture, err := readPicture(path)
		if err != nil {
			return nil, wrong("%v", err)
		}
		out = append(out, picture)
	}
	return out, nil
}

// chatMessage is a message of chat that has not gone out yet.
type chatMessage struct {
	text   string
	images []rpc.Image
}

// attachments are the pictures that chat holds for the next message.
type attachments struct {
	model  model
	link   *terminal
	images []rpc.Image
}

// isPictureLine reports whether a typed line is the command and not a message.
func isPictureLine(line string) bool {
	word, _, _ := strings.Cut(strings.TrimSpace(line), " ")
	return word == pictureCommand
}

// take reads the picture of a command line and holds it. It returns false when the line is not the command: then nothing
// happened. The file is read now, so it is the one that was there when the person typed the line.
func (a *attachments) take(line string) bool {
	if !isPictureLine(line) {
		return false
	}
	_, path, _ := strings.Cut(strings.TrimSpace(line), " ")
	path = unquoted(strings.TrimSpace(path))
	err := takesPictures(a.model)
	switch {
	case err != nil:
	case path == "":
		err = fmt.Errorf("name a file: %s <file>", pictureCommand)
	case len(a.images) >= maxPictures:
		err = fmt.Errorf("one message takes at most %d pictures", maxPictures)
	default:
		var picture rpc.Image
		if picture, err = readPicture(path); err == nil {
			a.images = append(a.images, picture)
			a.link.say("[picture added: it goes with your next message]\n")
		}
	}
	if err != nil {
		a.link.say("fingers: %s\n", visible(err.Error()))
	}
	return true
}

// unquoted takes one pair of quotes around a path away, as a shell would.
func unquoted(path string) string {
	if n := len(path); n > 1 && path[0] == path[n-1] && (path[0] == '\'' || path[0] == '"') {
		return path[1 : n-1]
	}
	return path
}

// message gives the held pictures to this text.
func (a *attachments) message(text string) chatMessage {
	m := chatMessage{text, a.images}
	a.images = nil
	return m
}

// unsent tells that pictures were held and no message took them.
func (a *attachments) unsent() {
	if len(a.images) > 0 {
		a.link.say("fingers: not sent: %d picture(s) without a message\n", len(a.images))
	}
}
