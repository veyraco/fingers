package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/protobuf/types/known/timestamppb"

	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

// typeLabel is the entry that gives another one a name for people. The model does not see it.
const typeLabel = "label"

// carriedBytes is the size of the lines after which Carry begins another body. It leaves room
// below journal.MaxEntryBytes for a text that does not get smaller when it is sealed.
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
// No entry is split or shortened. One that is too large for the journal, for example a message with
// a large picture, is a body of its own, and the journal refuses it (journal.ErrTooLarge).
//
// The error wraps ErrBadSession when the entries cannot be a conversation.
func Carry(es []Entry, leaf string) ([]*journalv1.SessionEntries, error) {
	way, err := pathTo(es, leaf)
	if err != nil {
		return nil, err
	}
	c := carrier{es: es, place: make(map[string]int, len(es)), taken: make(map[string]bool)}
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
	return c.out, nil
}

// carrier gathers the entries of Carry.
type carrier struct {
	es    []Entry
	place map[string]int  // where the entry of an id stands in es
	taken map[string]bool // the ids in out, and those about to go there

	out  []*journalv1.SessionEntries
	size int // of the lines in the last body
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

	if len(c.out) == 0 || c.size+len(e.Raw) > carriedBytes {
		c.out, c.size = append(c.out, new(journalv1.SessionEntries)), 0
	}
	entry := &journalv1.SessionEntry{
		Type:     strings.ToValidUTF8(e.Type, "\uFFFD"), // Raw has the bytes
		Id:       strings.ToValidUTF8(e.ID, "\uFFFD"),
		ParentId: strings.ToValidUTF8(e.ParentID, "\uFFFD"),
		Raw:      e.Raw,
	}
	if !e.At.IsZero() {
		entry.At = timestamppb.New(e.At)
	}
	last := c.out[len(c.out)-1]
	last.Entries = append(last.Entries, entry)
	c.size += len(e.Raw)
	return nil
}
