package session

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

// typeLabel is the entry that gives another one a name for people. The model does not see it.
const typeLabel = "label"

// carriedBytes is the size of a body, before it is sealed, after which Carry begins another one. It leaves
// room below journal.MaxEntryBytes for a text that does not get smaller when it is sealed, so only an
// entry with a body of its own can be too large.
const carriedBytes = journal.MaxEntryBytes / 2

// Carry returns the conversation that ends at the entry leaf as bodies of the journal kind
// journal.KindSession, for a run that goes on with it. An empty leaf means the active one, as for
// Project. The entries keep their bytes and their order, and the leaf is the last one, so that
// what the run writes follows it.
//
// A context_edit or a label names another entry by its id. The entry it names is carried too, with
// its old id and before the one that names it (GR658), also when it stands on another branch; then
// the way to it comes along, so that the branch stays one. The other branches and the damaged lines
// stay in the old file, which nobody changes.
//
// No entry is split or shortened. One that is too large for the journal makes the whole call fail with an
// error that names it and wraps journal.ErrTooLarge. Pictures stay in their lines; CarryObjects takes
// the large ones out.
//
// The model does not get these entries: the engine passes over them without a word when it builds a request. A host hands the
// conversation over as blocks (Project) in front of the run.
//
// The error wraps ErrBadSession when the entries cannot be a conversation.
func Carry(es []Entry, leaf string) ([]*journalv1.SessionEntries, error) {
	return CarryObjects(context.Background(), es, leaf, nil)
}

// CarryObjects is Carry for a host that keeps objects. A picture of more than 64 KiB leaves its line and
// goes to put, and the body names it with its place, its size and its SHA-256. An Exporter whose object
// function finds it puts it back, and the line is the same byte for byte. With a nil put it is Carry.
//
// locator is the SHA-256 of data in 64 lower-case hexadecimal digits. A picture that comes more than once is
// put once. put does not keep or change data after it returns.
//
// Nothing is put before every body is known to fit into the journal, so an import that is refused leaves
// nothing behind. As with Carry, a host hands the conversation to the model as blocks. An error of put ends the call; what was put before it stays with the host, and no entry
// names it.
func CarryObjects(ctx context.Context, es []Entry, leaf string,
	put func(ctx context.Context, locator string, data []byte) error) ([]*journalv1.SessionEntries, error) {
	way, err := pathTo(es, leaf)
	if err != nil {
		return nil, err
	}
	c := carrier{es: es, place: make(map[string]int, len(es)), taken: make(map[string]bool), takeOut: put != nil}
	for i := range es {
		if es[i].inTree() {
			c.place[es[i].ID] = i
		}
	}
	onWay := make(map[string]bool, len(way))
	for _, e := range way {
		onWay[e.ID] = true
	}
	for _, e := range way {
		if err := c.take(e, onWay); err != nil {
			return nil, err
		}
	}
	if err := c.fits(); err != nil {
		return nil, err
	}

	done := make(map[string]bool, len(c.pictures))
	for _, p := range c.pictures {
		locator := hex.EncodeToString(p.hash[:])
		if done[locator] {
			continue
		}
		done[locator] = true
		// It is decoded a second time, so that the pictures of a long session are never in memory together.
		data, err := pictureText.AppendDecode(nil, p.text)
		if err != nil {
			return nil, err
		}
		if err := put(ctx, locator, data); err != nil {
			return nil, fmt.Errorf("session: keep a picture of a carried entry: %w", err)
		}
	}
	return c.out, nil
}

// carrier gathers the entries of Carry.
type carrier struct {
	es    []Entry
	place map[string]int  // where the entry of an id stands in es
	taken map[string]bool // the ids in out, and those about to go there

	out  []*journalv1.SessionEntries
	size int // of the last body, before it is sealed

	takeOut  bool      // whether large pictures leave their lines
	pictures []picture // those that did, in the order of their places
}

// take puts an entry into the bodies, after the one it names when that would not come otherwise.
func (c *carrier) take(e *Entry, onWay map[string]bool) error {
	if c.taken[e.ID] {
		return nil
	}
	if e.ID == "" || !json.Valid(e.Raw) || !isObject(e.Raw) || bytes.IndexByte(e.Raw, '\n') >= 0 {
		return fmt.Errorf("%w: entry %q has no id or is not one line of JSON", ErrBadSession, e.ID)
	}
	c.taken[e.ID] = true
	if e.Type == typeContextEdit || e.Type == typeLabel {
		named := string(unquote(member(e.Raw, "targetId")))
		// An entry can name only one that is older. This also keeps a circle of names from
		// going round.
		if at, there := c.place[named]; there && at < c.place[e.ID] && !onWay[named] {
			branch, err := pathTo(c.es, named)
			if err != nil {
				return err
			}
			for _, b := range branch {
				if err := c.take(b, onWay); err != nil {
					return err
				}
			}
		}
	}

	raw := e.Raw
	var out []picture
	if c.takeOut {
		out = largePictures(raw)
		raw = withoutTexts(raw, out)
	}
	entry := &journalv1.SessionEntry{
		Type:     strings.ToValidUTF8(e.Type, "\uFFFD"), // Raw has the bytes
		Id:       strings.ToValidUTF8(e.ID, "\uFFFD"),
		ParentId: strings.ToValidUTF8(e.ParentID, "\uFFFD"),
		Raw:      raw,
	}
	if !e.At.IsZero() {
		entry.At = timestamppb.New(e.At)
	}
	size := fieldSize(entry)
	refs := make([]*journalv1.SessionPicture, len(out))
	gone := 0 // the bytes of the texts before this one
	for i, p := range out {
		refs[i] = &journalv1.SessionPicture{Offset: uint64(p.start - gone), Image: &journalv1.ImageRef{
			MediaType: strings.ToValidUTF8(p.mediaType, "\uFFFD"), Size: uint64(p.size), Hash: p.hash[:],
		}}
		gone += len(p.text)
		size += fieldSize(refs[i]) + entryNumberBytes
	}

	if len(c.out) == 0 || c.size+size > carriedBytes {
		c.out, c.size = append(c.out, new(journalv1.SessionEntries)), 0
	}
	last := c.out[len(c.out)-1]
	for _, r := range refs {
		r.Entry = uint32(len(last.Entries))
	}
	last.Entries = append(last.Entries, entry)
	last.Pictures = append(last.Pictures, refs...)
	c.size += size
	c.pictures = append(c.pictures, out...)
	return nil
}

// entryNumberBytes is the most that the number of an entry adds to a picture in a body. It is known only
// after the body was chosen.
const entryNumberBytes = 1 + 5

// fieldSize is the size of a message in a body, with the bytes that say where it ends.
func fieldSize(m proto.Message) int { return 1 + protowire.SizeBytes(proto.Size(m)) }

// fits asks the sealer of the journal itself whether every body can become an entry. The answer does not
// depend on the key or on the place of the entry, so both are made up here.
func (c *carrier) fits() error {
	var sealer *journal.BodySealer
	for _, b := range c.out {
		if proto.Size(b) <= carriedBytes {
			continue
		}
		plain, err := proto.Marshal(b)
		if err != nil {
			return err
		}
		if sealer == nil {
			sealer = journal.NewSealer(core.NewRuntime(), measuringKey{})
		}
		if _, err := sealer.Seal(core.OrgID{}, journal.Ref{}, journal.Pos{}, journal.KindSession, plain); err != nil {
			return fmt.Errorf("session: the entry %q cannot be carried: %w", b.GetEntries()[0].GetId(), err)
		}
	}
	return nil
}

// measuringKey is a key ring with one key, which seals nothing that stays.
type measuringKey struct{}

// DataKey returns the one key.
func (measuringKey) DataKey(context.Context, core.OrgID) (version uint32, key []byte, err error) {
	return 1, make([]byte, 32), nil
}

// DataKeyVersion returns the one key.
func (measuringKey) DataKeyVersion(context.Context, core.OrgID, uint32) ([]byte, error) {
	return make([]byte, 32), nil
}
