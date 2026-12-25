package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

// noise returns n bytes that do not compress, others for every seed.
func noise(n int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 31))
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(rng.Uint32())
	}
	return out
}

// pictureJSON is a picture as a session file holds it.
func pictureJSON(data []byte) string {
	return `{"type":"image","data":"` + base64.StdEncoding.EncodeToString(data) + `","mimeType":"image/png"}`
}

// put keeps an object, as the put of CarryObjects.
func (h host) put(_ context.Context, locator string, data []byte) error {
	h[locator] = bytes.Clone(data)
	return nil
}

// chained makes a session of lines whose parent is the line before. Each text is the tail of a line, behind its id
// and its parent.
func chained(t *testing.T, tails ...string) []Entry {
	t.Helper()
	var es []Entry
	parent := "null"
	for i, tail := range tails {
		id := fmt.Sprintf(`"e%d"`, i)
		raw := `{ "id":` + id + `, "parentId":` + parent + `,` + tail + `}`
		if !json.Valid([]byte(raw)) {
			t.Fatalf("line %d is not JSON", i)
		}
		es = append(es, parseEntry([]byte(raw)))
		parent = id
	}
	return es
}

// sessionBodies are the bodies as a journal holds them.
func sessionBodies(in []*journalv1.SessionEntries) []body {
	var out []body
	for _, b := range in {
		out = append(out, body{journal.KindSession, b})
	}
	return out
}

// TestCarriedPicturesComeBack: a session with large pictures goes through the journal, with the sealer of the engine, and
// through the packed record, and every line comes back byte for byte. A picture of 64 KiB stays in its line, a larger
// one is an object, and the same picture is one object.
func TestCarriedPicturesComeBack(t *testing.T) {
	limit, over, photo := noise(64<<10, 1), noise(64<<10+1, 2), noise(900_000, 3)
	es := chained(t,
		`"type":"message","message":{"role":"user","content":[{"type":"text","text":"look"},`+pictureJSON(limit)+`,`+pictureJSON(over)+`, `+pictureJSON(photo)+`]}`,
		`"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"yes"}]}`,
		`"type":"custom_message","customType":"x","content":[`+pictureJSON(photo)+`],"details":{"deep":[[{"shot":`+pictureJSON(over)+`}]]}`,
		`"type":"context_edit","targetId":"e0","replacement":{"content":[`+pictureJSON(photo)+`]}`,
	)
	objects, puts := host{}, 0
	bodies, err := CarryObjects(t.Context(), es, "", func(ctx context.Context, locator string, data []byte) error {
		puts++
		return objects.put(ctx, locator, data)
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 2 || puts != 2 {
		t.Errorf("%d objects in %d calls, want 2 in 2", len(objects), puts)
	}
	for name, data := range map[string][]byte{"the picture of one byte more": over, "the photo": photo} {
		sum := sha256.Sum256(data)
		if !bytes.Equal(objects[hex.EncodeToString(sum[:])], data) {
			t.Errorf("%s is not under its hash", name)
		}
	}
	pictures := 0
	for _, b := range bodies {
		pictures += len(b.GetPictures())
		for _, e := range b.GetEntries() {
			for name, data := range map[string][]byte{"the picture of one byte more": over, "the photo": photo} {
				if bytes.Contains(e.GetRaw(), []byte(base64.StdEncoding.EncodeToString(data))) {
					t.Errorf("%s is still in the line of %s", name, e.GetId())
				}
			}
		}
	}
	if pictures != 5 {
		t.Errorf("%d pictures left their lines, want 5", pictures)
	}
	if !bytes.Contains(bodies[0].GetEntries()[0].GetRaw(), []byte(base64.StdEncoding.EncodeToString(limit))) {
		t.Error("the picture of 64 KiB left its line")
	}

	sealer := journal.NewSealer(core.NewRuntime(), measuringKey{})
	start := body{journal.KindOpen, &journalv1.Open{Reason: journalv1.OpenReason_OPEN_REASON_START}}
	_, record := packedWith(t, sealer, append([]body{start}, sessionBodies(bodies)...)...)
	_, out, err := FromRunRecord(t.Context(), bytes.NewReader(record), sealer, objects.object)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(es) {
		t.Fatalf("%d entries came back, want %d", len(out), len(es))
	}
	for i := range es {
		if !bytes.Equal(out[i].Raw, es[i].Raw) {
			t.Errorf("line %d came back with other bytes: %d, want %d", i, len(out[i].Raw), len(es[i].Raw))
		}
	}
}

// TestWhichPicturesLeaveTheirLine: only a picture that can be written again byte for byte becomes an object, and of a
// member that comes twice the last one counts.
func TestWhichPicturesLeaveTheirLine(t *testing.T) {
	const over = 64<<10 + 1
	zeros := base64.StdEncoding.EncodeToString(make([]byte, over)) // it ends with AAA=
	slashes := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xFF}, over))
	member := func(data string) string { return `{"type":"image","mimeType":"image/png","data":"` + data + `"}` }
	for name, c := range map[string]struct {
		value string
		want  int
	}{
		"64 KiB":                    {member(base64.StdEncoding.EncodeToString(make([]byte, 64<<10))), 0},
		"one byte more":             {member(zeros), 1},
		"two bytes more":            {member(base64.StdEncoding.EncodeToString(make([]byte, over+1))), 1},
		"three bytes more":          {member(base64.StdEncoding.EncodeToString(make([]byte, over+2))), 1},
		"with slashes":              {member(slashes), 1},
		"with escaped slashes":      {member(strings.ReplaceAll(slashes, "/", `\/`)), 0},
		"in the alphabet of links":  {member(strings.ReplaceAll(slashes, "/", "_")), 0},
		"without padding":           {member(strings.TrimSuffix(zeros, "=")), 0},
		"with loose bits":           {member(strings.TrimSuffix(zeros, "A=") + "B="), 0},
		"with a space at the end":   {member(zeros + " "), 0},
		"no picture":                {`{"type":"file","mimeType":"image/png","data":"` + zeros + `"}`, 0},
		"no media type":             {`{"type":"image","data":"` + zeros + `"}`, 0},
		"a name with an escape":     {`{"type":"image","mimeType":"image/png","\u0064ata":"` + zeros + `"}`, 1},
		"a name in capitals":        {`{"type":"image","mimeType":"image/png","Data":"` + zeros + `"}`, 0},
		"no picture in the end":     {`{"type":"image","mimeType":"a/b","data":"` + zeros + `","type":"text"}`, 0},
		"a picture in the end":      {`{"type":"text","mimeType":"a/b","data":"` + zeros + `","type":"image"}`, 1},
		"small in the end":          {`{"type":"image","mimeType":"a/b","data":"` + zeros + `","data":"AA=="}`, 0},
		"no text in the end":        {`{"type":"image","mimeType":"a/b","data":"` + zeros + `","data":["x"]}`, 0},
		"large in the end":          {`{"type":"image","mimeType":"a/b","data":"AA==","data":"` + zeros + `"}`, 1},
		"a picture inside of one":   {`{"type":"image","more":` + member(slashes) + `,"mimeType":"a/b","data":"` + zeros + `"}`, 2},
		"a picture behind the text": {`{"type":"image","mimeType":"a/b","data":"` + zeros + `","more":` + member(slashes) + `}`, 2},
		"far inside":                {strings.Repeat(`{"a":[`, 4000) + member(zeros) + strings.Repeat(`]}`, 4000), 1},
	} {
		t.Run(name, func(t *testing.T) {
			es := chained(t, `"type":"custom","value":`+c.value)
			objects := host{}
			bodies, err := CarryObjects(t.Context(), es, "", objects.put)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(bodies[0].GetPictures()); got != c.want {
				t.Errorf("%d pictures left the line, want %d", got, c.want)
			}
			out, err := exportedWith(t, objects.object, bodies...)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out[0].Raw, es[0].Raw) {
				t.Error("the line came back with other bytes")
			}
		})
	}
}

// exportedWith gives the bodies to an Exporter as one journal, each in the form of its entry.
func exportedWith(t *testing.T, object func(context.Context, string) ([]byte, error), bodies ...*journalv1.SessionEntries) ([]Entry, error) {
	t.Helper()
	x := NewExporter(testRef, object)
	var out []Entry
	for i, b := range bodies {
		plain, err := proto.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		es, err := x.Add(t.Context(), journal.Entry{
			Pos: journal.Pos{Epoch: 1, Number: core.Number(i + 1)}, Kind: journal.KindSession,
			At: time.UnixMilli(1767225600000), Body: plain,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, es...)
	}
	return out, nil
}

// TestCarryObjectsNeedsLessRoom: a message with twenty pictures is too large for the journal, and fits without them.
func TestCarryObjectsNeedsLessRoom(t *testing.T) {
	var pictures []string
	for i := range uint64(20) {
		pictures = append(pictures, pictureJSON(noise(64<<10+1, i)))
	}
	es := chained(t, `"type":"message","message":{"role":"user","content":[`+strings.Join(pictures, ",")+`]}`)
	if bodies, err := Carry(es, ""); !errors.Is(err, journal.ErrTooLarge) || bodies != nil {
		t.Errorf("Carry gives %d bodies and %v, want ErrTooLarge", len(bodies), err)
	}
	objects := host{}
	bodies, err := CarryObjects(t.Context(), es, "", objects.put)
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 20 || len(bodies) != 1 || len(bodies[0].GetPictures()) != 20 {
		t.Errorf("%d objects and %d bodies", len(objects), len(bodies))
	}
	out, err := exportedWith(t, objects.object, bodies...)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out[0].Raw, es[0].Raw) {
		t.Error("the message came back with other bytes")
	}
}

// TestCarryRefusesAsAWhole: one line that stays too large ends the import. The error names it, and nothing was put for
// the lines before it.
func TestCarryRefusesAsAWhole(t *testing.T) {
	es := chained(t,
		`"type":"custom_message","content":[`+pictureJSON(noise(100_000, 1))+`]`,
		`"type":"custom","value":"`+base64.StdEncoding.EncodeToString(noise(2*journal.MaxEntryBytes, 2))+`"`,
		`"type":"custom","value":"small"`,
	)
	puts := 0
	bodies, err := CarryObjects(t.Context(), es, "", func(context.Context, string, []byte) error { puts++; return nil })
	if !errors.Is(err, journal.ErrTooLarge) || bodies != nil {
		t.Fatalf("got %d bodies and %v, want ErrTooLarge", len(bodies), err)
	}
	if !strings.Contains(err.Error(), `"e1"`) {
		t.Errorf("the error does not name the entry: %v", err)
	}
	if puts != 0 {
		t.Errorf("%d pictures were put for an import that was refused", puts)
	}
}

// TestCarryEndsWithTheErrorOfTheHost: an object that cannot be kept ends the import.
func TestCarryEndsWithTheErrorOfTheHost(t *testing.T) {
	es := chained(t, `"type":"custom","value":[`+pictureJSON(noise(100_000, 1))+`,`+pictureJSON(noise(100_000, 2))+`]`)
	full, puts := errors.New("the disk is full"), 0
	bodies, err := CarryObjects(t.Context(), es, "", func(context.Context, string, []byte) error { puts++; return full })
	if !errors.Is(err, full) || bodies != nil || puts != 1 {
		t.Errorf("got %d bodies after %d calls and %v", len(bodies), puts, err)
	}
}

// TestExportRefusesOtherPictures: a carried line comes back whole or not at all. What the journal says wrongly is a fault
// of the journal; an object that is gone or another one is not.
func TestExportRefusesOtherPictures(t *testing.T) {
	es := chained(t,
		`"type":"custom","value":[`+pictureJSON(noise(100_000, 1))+`,`+pictureJSON(noise(100_000, 2))+`]`,
		`"type":"custom","value":`+pictureJSON(noise(100_000, 3)),
	)
	objects := host{}
	bodies, err := CarryObjects(t.Context(), es, "", objects.put)
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || len(bodies[0].GetPictures()) != 3 {
		t.Fatalf("%d bodies", len(bodies))
	}
	if _, err := exportedWith(t, objects.object, bodies...); err != nil {
		t.Fatal(err)
	}

	for name, change := range map[string]func(b *journalv1.SessionEntries){
		"a place beside the quotes": func(b *journalv1.SessionEntries) { b.Pictures[0].Offset++ },
		"a place inside a text": func(b *journalv1.SessionEntries) {
			b.Pictures[0].Offset = uint64(bytes.Index(b.Entries[0].Raw, []byte("custom"))) + 1
		},
		"the place 0":                func(b *journalv1.SessionEntries) { b.Pictures[0].Offset = 0 },
		"a place behind the line":    func(b *journalv1.SessionEntries) { b.Pictures[2].Offset = 1 << 63 },
		"a place twice":              func(b *journalv1.SessionEntries) { b.Pictures[1].Offset = b.Pictures[0].Offset },
		"places in another order":    func(b *journalv1.SessionEntries) { slices.Reverse(b.Pictures[:2]) },
		"entries in another order":   func(b *journalv1.SessionEntries) { slices.Reverse(b.Pictures) },
		"an entry that is not there": func(b *journalv1.SessionEntries) { b.Pictures[2].Entry = 2 },
		"a hash cut off":             func(b *journalv1.SessionEntries) { b.Pictures[1].Image.Hash = b.Pictures[1].Image.Hash[:8] },
	} {
		b := proto.Clone(bodies[0]).(*journalv1.SessionEntries)
		change(b)
		if out, err := exportedWith(t, objects.object, b); !errors.Is(err, ErrBadJournal) {
			t.Errorf("%s: got %d entries and %v, want ErrBadJournal", name, len(out), err)
		}
	}

	last := hex.EncodeToString(bodies[0].GetPictures()[2].GetImage().GetHash())
	with := func(data []byte) func(context.Context, string) ([]byte, error) {
		return func(ctx context.Context, locator string) ([]byte, error) {
			if locator == last {
				return data, nil
			}
			return objects.object(ctx, locator)
		}
	}
	longer := append(bytes.Clone(objects[last]), 0)
	for name, object := range map[string]func(context.Context, string) ([]byte, error){
		"another size": with(longer), "another picture": with(noise(100_000, 4)), "no bytes": with(nil),
	} {
		if out, err := exportedWith(t, object, bodies...); err == nil || errors.Is(err, ErrBadJournal) || errors.Is(err, ErrNoObject) {
			t.Errorf("%s: got %d entries and %v", name, len(out), err)
		}
	}
	sized := proto.Clone(bodies[0]).(*journalv1.SessionEntries)
	sized.Pictures[0].Image.Size++
	if _, err := exportedWith(t, objects.object, sized); err == nil {
		t.Error("a size that is not the one of the journal was not noticed")
	}

	gone := host{}
	for locator, data := range objects {
		if locator != last {
			gone[locator] = data
		}
	}
	for name, object := range map[string]func(context.Context, string) ([]byte, error){"gone": gone.object, "no function": nil} {
		if out, err := exportedWith(t, object, bodies...); !errors.Is(err, ErrNoObject) || errors.Is(err, ErrBadJournal) {
			t.Errorf("%s: got %d entries and %v, want ErrNoObject", name, len(out), err)
		}
	}
}

// randomPictures returns the text of an object whose members say in many ways whether it is a picture, with more of its
// kind inside.
func randomPictures(rng *rand.Rand, texts []string, depth int) string {
	var members []string
	for range rng.IntN(12) {
		name := []string{"type", "type", "mimeType", "data", "data", "more"}[rng.IntN(6)]
		var value string
		switch rng.IntN(6) {
		case 0:
			value = randomJSON(rng, 2)
		case 1:
			if depth > 0 {
				value = "[" + randomPictures(rng, texts, depth-1) + randomSpace(rng) + "," + randomPictures(rng, texts, depth-1) + "]"
				break
			}
			fallthrough
		default:
			value = map[string]string{"type": `"image"`, "mimeType": `"image/png"`, "data": texts[rng.IntN(len(texts))], "more": "1"}[name]
		}
		members = append(members, randomSpace(rng)+`"`+name+`"`+randomSpace(rng)+":"+randomSpace(rng)+value+randomSpace(rng))
	}
	return "{" + strings.Join(members, ",") + "}"
}

// TestPicturesAgreeWithTheWalk: the one pass over a line finds the pictures that a walk from object to object finds.
func TestPicturesAgreeWithTheWalk(t *testing.T) {
	var texts []string
	for i := range uint64(3) {
		texts = append(texts, `"`+base64.StdEncoding.EncodeToString(noise(64<<10+int(i), i))+`"`) // the first one stays
	}
	var walk func(raw []byte) []string
	walk = func(raw []byte) (out []string) {
		for value := range elements(raw) {
			out = append(out, walk(value)...)
		}
		for f := range fields(raw) {
			out = append(out, walk(f.value)...)
		}
		data := member(raw, "data")
		if string(unquote(member(raw, "type"))) == "image" && isString(member(raw, "mimeType")) &&
			(string(data) == texts[1] || string(data) == texts[2]) {
			out = append(out, string(data[1:len(data)-1]))
		}
		return out
	}
	total := 0
	for seed := range uint64(150) {
		raw := []byte(randomPictures(rand.New(rand.NewPCG(seed, 13)), texts, 3))
		if !json.Valid(raw) {
			t.Fatalf("the test made text that is not JSON, seed %d", seed)
		}
		var got []string
		end := 0
		found := largePictures(raw)
		for _, p := range found {
			if p.start < end || !bytes.Equal(raw[p.start:p.start+len(p.text)], p.text) {
				t.Fatalf("seed %d: a picture is not at its place %d", seed, p.start)
			}
			end = p.start + len(p.text)
			got = append(got, string(p.text))
		}
		want := walk(raw)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d: %d pictures, want %d", seed, len(got), len(want))
		}
		total += len(got)
	}
	if total < 50 {
		t.Errorf("only %d pictures in all lines, so the test shows little", total)
	}
}
