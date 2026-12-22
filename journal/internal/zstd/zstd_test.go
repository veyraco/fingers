package zstd

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// samples are inputs around every border of the format, and the kinds of content a journal
// holds. A seed gives the same bytes each time.
func samples() map[string][]byte {
	rng := rand.New(rand.NewPCG(1, 2))
	random := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}
	// text repeats words, as program text and tool results do.
	words := strings.Fields("func return error the report of a run {\"path\": \"docs/a.md\"} çalışma \n\t if err != nil")
	text := func(n int) []byte {
		var b []byte
		for len(b) < n {
			b = append(append(b, words[rng.IntN(len(words))]...), ' ')
		}
		return b[:n]
	}
	out := map[string][]byte{
		"one byte":           {7},
		"no repetition":      []byte("abcdefghijklmnopqrstuvwxyz"),
		"one byte repeated":  bytes.Repeat([]byte{0}, 1000),
		"longest repetition": bytes.Repeat([]byte("ab"), 3*maxBlock/2),
		"literals, long":     append(random(70_000), bytes.Repeat([]byte("journal "), 100)...),
		"far repetition":     append(append(text(3000), random(400_000)...), text(3000)...),
	}
	// The borders of the header forms, of the literal forms and of a block.
	for _, n := range []int{31, 32, 255, 256, 257, 4095, 4096, 6000, 65_791, 65_792, maxBlock - 1, maxBlock, maxBlock + 1, 3 * maxBlock} {
		out[fmt.Sprintf("text of %d", n)] = text(n)
		out[fmt.Sprintf("random %d", n)] = random(n)
	}
	// Many short sequences: more than the one byte form can count.
	var short []byte
	for i := range 20_000 {
		short = append(short, "abcde"...)
		short = append(short, byte(i), byte(i>>8))
	}
	out["short sequences"] = short
	return out
}

func encode(t *testing.T, src []byte) []byte {
	t.Helper()
	frame, err := new(Encoder).AppendFrame(nil, src)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func TestFrameGivesTheInputBack(t *testing.T) {
	inputs := samples()
	inputs["empty"] = nil
	for name, src := range inputs {
		frame := encode(t, src)
		if most := len(src) + 9 + 3*(1+len(src)/maxBlock); len(frame) > most {
			t.Errorf("%s: frame of %d bytes, at most %d allowed", name, len(frame), most)
		}
		got, err := Decode(frame, len(src))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !bytes.Equal(got, src) {
			t.Errorf("%s: other bytes came back", name)
		}
		if _, err := Decode(frame, len(src)-1); !errors.Is(err, ErrFrame) {
			t.Errorf("%s: a content over the limit gave %v", name, err)
		}
	}
}

// The frames must be zstd, not only something this package reads. The standard library has
// a decoder of the whole format; debug/elf reads compressed sections with it.
func TestFrameIsReadByTheStandardLibrary(t *testing.T) {
	for name, src := range samples() {
		got, err := standardDecode(encode(t, src), len(src))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !bytes.Equal(got, src) {
			t.Errorf("%s: other bytes came back", name)
		}
	}
}

// standardDecode puts the frame into a minimal object file as a compressed section.
func standardDecode(frame []byte, size int) ([]byte, error) {
	const headerSize, sectionSize = 64, 64
	names := []byte("\x00.debug_x\x00")
	var section bytes.Buffer
	put := func(b *bytes.Buffer, v any) {
		if err := binary.Write(b, binary.LittleEndian, v); err != nil {
			panic(err)
		}
	}
	put(&section, elf.Chdr64{Type: uint32(elf.COMPRESS_ZSTD), Size: uint64(size), Addralign: 1})
	section.Write(frame)

	header := elf.Header64{
		Type: uint16(elf.ET_REL), Machine: uint16(elf.EM_X86_64), Version: uint32(elf.EV_CURRENT),
		Shoff: headerSize, Ehsize: headerSize, Shentsize: sectionSize, Shnum: 3, Shstrndx: 2,
	}
	copy(header.Ident[:], elf.ELFMAG)
	header.Ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	header.Ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	header.Ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	const content = headerSize + 3*sectionSize
	var file bytes.Buffer
	put(&file, header)
	put(&file, elf.Section64{})
	put(&file, elf.Section64{
		Name: 1, Type: uint32(elf.SHT_PROGBITS), Flags: uint64(elf.SHF_COMPRESSED),
		Off: content, Size: uint64(section.Len()), Addralign: 1,
	})
	put(&file, elf.Section64{
		Type: uint32(elf.SHT_STRTAB), Off: uint64(content + section.Len()), Size: uint64(len(names)), Addralign: 1,
	})
	file.Write(section.Bytes())
	file.Write(names)

	f, err := elf.NewFile(bytes.NewReader(file.Bytes()))
	if err != nil {
		return nil, err
	}
	return f.Section(".debug_x").Data()
}

func TestRepetitionsAreCompressed(t *testing.T) {
	for name, most := range map[string]int{
		"one byte repeated":  40,
		"longest repetition": 100,
		"text of 6000":       4000,
	} {
		if n := len(encode(t, samples()[name])); n > most {
			t.Errorf("%s: frame of %d bytes, want at most %d", name, n, most)
		}
	}
}

// What an encoder writes must not depend on what it wrote before: the lengths of entries
// would otherwise differ between two runs of one schedule.
func TestFrameDependsOnTheInputAlone(t *testing.T) {
	var used Encoder
	for _, name := range []string{"text of 65792", "random 4096", "text of 6000", "short sequences", "text of 6000"} {
		src := samples()[name]
		got, err := used.AppendFrame(nil, src)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, encode(t, src)) {
			t.Errorf("%s: a used encoder wrote another frame", name)
		}
	}
}

func TestDamagedFrameIsRefusedOrDiffers(t *testing.T) {
	src := samples()["text of 6000"]
	frame := encode(t, src)
	for n := range frame {
		if _, err := Decode(frame[:n], len(src)); !errors.Is(err, ErrFrame) {
			t.Fatalf("the first %d bytes gave %v", n, err)
		}
	}
	if _, err := Decode(append(bytes.Clone(frame), 0), len(src)); !errors.Is(err, ErrFrame) {
		t.Errorf("a byte after the frame gave %v", err)
	}
	// There is no checksum, so a changed byte may give other content. It must never give a
	// longer one or a panic.
	rng := rand.New(rand.NewPCG(3, 4))
	for range 20_000 {
		damaged := bytes.Clone(frame)
		for range 1 + rng.IntN(3) {
			damaged[rng.IntN(len(damaged))] = byte(rng.Uint32())
		}
		if got, err := Decode(damaged, len(src)); err == nil && len(got) > len(src) {
			t.Fatalf("a damaged frame gave %d bytes", len(got))
		}
	}
}

// encode of a table must undo decode for every symbol and every following state.
func TestTablesAreInverse(t *testing.T) {
	for name, table := range map[string]*table{"literals": &tables.literals, "offsets": &tables.offsets, "matches": &tables.matches} {
		for s := range table.symbols {
			for next := range 1 << table.log {
				from := table.decode[table.encode[s][next]]
				if int(from.symbol) != s || next < int(from.base) || next >= int(from.base)+1<<from.bits {
					t.Fatalf("%s: symbol %d does not lead to state %d", name, s, next)
				}
			}
			if got := table.symbol(table.base[s]); int(got) != s {
				t.Errorf("%s: value %d has symbol %d, want %d", name, table.base[s], got, s)
			}
			if last := table.base[s] + 1<<table.extra[s] - 1; int(table.symbol(last)) != s {
				t.Errorf("%s: value %d is not in symbol %d", name, last, s)
			}
		}
	}
}

func BenchmarkFrame6KB(b *testing.B) {
	src := samples()["text of 6000"]
	var e Encoder
	var dst []byte
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		dst, _ = e.AppendFrame(dst[:0], src)
	}
}
