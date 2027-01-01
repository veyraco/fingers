package prompt

import (
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
)

// The gaps between two requests for which the long lifetime of the stable marks pays (WI36): below, the provider's
// default lasts; above, the long one is over as well.
const (
	longFrom = 5 * time.Minute
	longTo   = time.Hour
)

// ErrMemoryBlock means that a memory core came as a block. It is given to NewPieces, once.
var ErrMemoryBlock = errors.New("prompt: the memory core is no block of the transcript")

// Pieces is the part of a request that belongs to one run: the memory core with the second cache mark, and the blocks of
// the transcript, each encoded once (FG18, FG19, FG25). One run owns it and its task alone uses it.
//
// What was encoded stays, and more only follows it. A block is encoded when every tool call of the last answer has its
// result: before that, nobody can tell a call that still runs from one that was left without an answer (GR607). Until then
// the answer and what follows it wait, and there is no request.
//
// A block that comes while tools run, for example a steer, stands behind their results in the request: a provider refuses a
// message between a call and its result.
//
// A conversation is held once: the blocks in front of the last answer go when they are encoded, and only numbers of them
// stay. A waiting run would take about twice the memory otherwise. A transcript that Reset gets while its last answer waits
// is not encoded yet, so its blocks stay until the results are there.
type Pieces struct {
	prefix *Prefix
	core   []byte

	head     dialect.Prefix // the prefix as this run sends it
	life     time.Duration  // the lifetime on the two stable marks
	lifeKept bool           // a request was built; the lifetime stays

	log log
	err error // the memory core could not be encoded
}

// log is the transcript and its pieces. It is a value: a change is made on a copy, which replaces the old one when all
// of it went well.
type log struct {
	// blocks are those from the last answer on that was encoded, in the order they are sent and without the bytes of encoded
	// images. Before the first answer they are all blocks.
	blocks []dialect.Block
	open   []string // the calls of the last answer without a result
	fitted int      // of what dialect.Fit returns for blocks, how many are encoded
	pieces [][]byte // the memory core, when there is one, then the pieces of the fitted blocks

	pictures, ofResults, pictureBytes int // of the encoded blocks, see Pictures
}

// NewPieces starts the pieces of a run with the memory core, and puts the second cache mark behind it. The core was read
// once (FG25) and is recorded with the start of the run, so that a resumed run gets the same bytes. Without a core, when
// memory was late, there is no second mark. The core is not changed afterwards.
//
// An error of the encoder comes back from the first Add or Reset.
func NewPieces(p *Prefix, memoryCore []byte) *Pieces {
	ps := &Pieces{prefix: p, core: memoryCore, head: p.Encoded, life: p.life}
	if len(memoryCore) > 0 {
		piece, err := ps.memory(p.life)
		if err != nil {
			ps.err = err
			return ps
		}
		ps.log.pieces = [][]byte{piece}
	}
	return ps
}

// memory encodes the memory core with a lifetime on its mark.
func (ps *Pieces) memory(life time.Duration) ([]byte, error) {
	b := dialect.Block{Kind: dialect.BlockMemory, Text: ps.core}
	if ps.prefix.model.CacheMarks {
		b.Mark, b.MarkLife = true, life
	}
	piece, err := ps.prefix.Family.EncodePiece(b)
	if err != nil {
		return nil, fmt.Errorf("prompt: encode the memory core: %w", err)
	}
	return piece, nil
}

// Add encodes the block once and appends it. After an error the pieces are as they were before.
//
// An image needs its bytes (dialect.ImageRef.Data) until its block is encoded. Pieces does not keep them after that.
func (ps *Pieces) Add(b dialect.Block) error {
	if b.Kind == dialect.BlockResults {
		if len(b.Results) == 0 {
			return errors.New("prompt: a results block without a result")
		}
		for _, r := range b.Results {
			if !slices.Contains(ps.log.open, r.CallID) {
				return fmt.Errorf("prompt: a result for call %q, which waits for none", r.CallID)
			}
		}
	}
	return ps.extend(ps.log, b)
}

// Reset replaces all blocks, after a compaction. The prefix and the memory core stay. After an error the pieces are as
// they were before.
//
// A run that changes its model makes new Pieces from the prefix of the new model and gives them the whole transcript
// here: reasoning that the old model wrote is then left out, and images become words where the new model takes none.
func (ps *Pieces) Reset(blocks []dialect.Block) error {
	var fresh log
	if len(ps.core) > 0 && ps.err == nil {
		fresh.pieces = [][]byte{ps.log.pieces[0]}
	}
	if err := ps.extend(fresh, blocks...); err != nil {
		return err
	}
	ps.lifeKept = false
	return nil
}

// extend adds blocks to l, and makes l the log of the run when all went well. Results of waiting calls go right behind their
// answer, in front of what came while the tools ran. Nothing behind such an answer was encoded yet.
func (ps *Pieces) extend(l log, blocks ...dialect.Block) error {
	if ps.err != nil {
		return ps.err
	}
	for _, b := range blocks {
		at := len(l.blocks)
		switch b.Kind {
		case dialect.BlockMemory:
			return ErrMemoryBlock
		case dialect.BlockAnswer:
			l.open = nil
			for _, p := range b.Parts {
				if p.Kind == dialect.AnswerToolCall {
					l.open = append(l.open, p.CallID)
				}
			}
		case dialect.BlockResults:
			var open []string // a new slice: the log of the run may still need the old one
			for _, id := range l.open {
				if !slices.ContainsFunc(b.Results, func(r dialect.CallResult) bool { return r.CallID == id }) {
					open = append(open, id)
				}
			}
			if len(open) < len(l.open) {
				at = resultsPlace(l.blocks)
			}
			l.open = open
		}
		if at == len(l.blocks) {
			l.blocks = append(l.blocks, b) // behind the end of the run's log: that one does not see it
		} else {
			l.blocks = slices.Concat(l.blocks[:at], []dialect.Block{b}, l.blocks[at:]) // a new slice, for the same reason
		}
	}
	if len(l.open) == 0 {
		if err := ps.encode(&l); err != nil {
			return err
		}
	}
	ps.log = l
	return nil
}

// resultsPlace returns the place of the next results of the last answer: right behind it, or behind the results that it has
// already. There is an answer in blocks.
func resultsPlace(blocks []dialect.Block) int {
	at := len(blocks)
	for blocks[at-1].Kind != dialect.BlockAnswer && blocks[at-1].Kind != dialect.BlockResults {
		at--
	}
	return at
}

// encode appends the pieces of all blocks that have none yet, and drops the blocks that no later one needs.
//
// The rules of dialect.Fit look at one block, or at an answer with everything up to the next answer. So Fit gets the blocks
// from the last answer on that was encoded, and returns for the new ones what it would return for them in the whole
// transcript. Every call had its result, or a later answer, whenever encode ran before; so what is added never changes a block
// that Fit returned earlier.
func (ps *Pieces) encode(l *log) error {
	fitted := dialect.Fit(l.blocks, ps.prefix.model, fitTexts())
	l.pieces = slices.Grow(l.pieces, len(fitted)-l.fitted)
	for _, b := range fitted[l.fitted:] {
		l.count(b) // while the images still have their bytes
		if b.Kind == dialect.BlockSystem {
			b = systemBlock(b, ps.prefix.model.Switches)
			if len(b.Text)+len(b.System.ToolsAdded)+len(b.System.ToolsRemoved) == 0 {
				continue // nothing that this model can be told
			}
		}
		if b.Kind == dialect.BlockAnswer && !ps.prefix.model.Switches.ToolsAsNamespaces {
			b = withoutNamespaces(b)
		}
		piece, err := ps.prefix.Family.EncodePiece(b)
		if err != nil {
			return fmt.Errorf("prompt: encode a block of kind %d: %w", b.Kind, err)
		}
		l.pieces = append(l.pieces, piece)
	}
	l.fitted = len(fitted)
	l.forget(ps.prefix.model)
	dropImageBytes(l.blocks)
	return nil
}

// withoutNamespaces returns an answer whose calls name no namespace, for a model that does not take its tools in
// namespaces (dialect.Switches.ToolsAsNamespaces): a run that changed its connection has calls in its history that an
// earlier provider named one for, and a piece of a family does not know the model. The block is not changed; its parts
// are copied when one of them has a namespace.
func withoutNamespaces(b dialect.Block) dialect.Block {
	named := func(p dialect.AnswerPart) bool { return p.Namespace != "" }
	if !slices.ContainsFunc(b.Parts, named) {
		return b
	}
	b.Parts = slices.Clone(b.Parts)
	for i := range b.Parts {
		b.Parts[i].Namespace = ""
	}
	return b
}

// forget drops the blocks in front of the last answer. All blocks are encoded. The rest moves to a slice of its own, because
// a part of the old one would keep all of it in memory.
func (l *log) forget(m dialect.ModelRecord) {
	at := len(l.blocks) - 1
	for at > 0 && l.blocks[at].Kind != dialect.BlockAnswer {
		at--
	}
	if at <= 0 || l.blocks[at].Kind != dialect.BlockAnswer {
		return // nothing stands in front of the last answer, or there is none
	}
	l.blocks = slices.Clone(l.blocks[at:])
	l.fitted = len(dialect.Fit(l.blocks, m, fitTexts())) // Fit leaves out an answer that holds nothing for this model
}

// count adds the pictures of one block.
func (l *log) count(b dialect.Block) {
	add := func(parts []dialect.ContentPart) (n int) {
		for _, p := range parts {
			if p.Kind == dialect.ContentImage {
				n++
				l.pictureBytes += base64.StdEncoding.EncodedLen(len(p.Image.Data))
			}
		}
		return n
	}
	l.pictures += add(b.Content)
	for _, r := range b.Results {
		n := add(r.Content)
		l.pictures, l.ofResults = l.pictures+n, l.ofResults+n
	}
}

// Request returns the content of the next request: the prefix, the pieces and the moving mark. It copies no text.
//
// gap is the recorded time between two requests of such a run; 0 means that it is not known. From 5 minutes to an hour the
// two stable marks ask for the long lifetime, where the provider has one (WI36). The first request decides it, and it
// stays until Reset: another lifetime changes the cached bytes, and the provider would have to write them again (GR606).
//
// The content is empty, and no hop takes an empty step, while a call has no result (see Waiting) or after an error of
// NewPieces.
func (ps *Pieces) Request(gap time.Duration) dialect.Content {
	if ps.err != nil || len(ps.log.open) > 0 {
		return dialect.Content{}
	}
	if !ps.lifeKept {
		ps.chooseLife(gap)
		ps.lifeKept = true
	}
	return ps.prefix.Family.Assemble(ps.head, slices.Clip(ps.log.pieces))
}

// chooseLife puts the lifetime for gap on both stable marks. When an encoder fails, both keep the one they have: a request
// with a shorter lifetime is right too.
func (ps *Pieces) chooseLife(gap time.Duration) {
	head, life := ps.prefix.Encoded, ps.prefix.life
	if ps.prefix.long != nil && gap >= longFrom && gap <= longTo {
		long, err := ps.prefix.long()
		if err != nil {
			return
		}
		head, life = long, ps.prefix.model.CacheLong
	}
	if life == ps.life {
		return
	}
	if len(ps.core) > 0 {
		piece, err := ps.memory(life)
		if err != nil {
			return
		}
		// A new slice: a request that is under way may still read the old one.
		ps.log.pieces = slices.Concat([][]byte{piece}, ps.log.pieces[1:])
	}
	ps.head, ps.life = head, life
}

// Waiting returns the ids of the calls of the last answer that have no result yet. There is no request before all of them
// have one. A caller that gave up on a call gives it a result that says so.
func (ps *Pieces) Waiting() []string { return slices.Clone(ps.log.open) }

// Bytes returns the size of the prefix and of all pieces.
func (ps *Pieces) Bytes() int {
	n := len(ps.head.Bytes)
	for _, p := range ps.log.pieces {
		n += len(p)
	}
	return n
}

// Pictures returns how many pictures the pieces hold, how many of them stand in results of tools, and how many bytes of Bytes
// are theirs: a request carries a picture in base64, and a provider does not count its tokens by that length. A picture for a
// model that takes none is words and is not counted.
func (ps *Pieces) Pictures() (all, ofResults, bytes int) {
	return ps.log.pictures, ps.log.ofResults, ps.log.pictureBytes
}

// fitTexts returns the texts of the history repair.
func fitTexts() dialect.FitTexts {
	return dialect.FitTexts{
		NoResult:         texts.Get("dialect/no_result.txt"),
		ImageOmittedUser: texts.Get("dialect/image_omitted_user.txt"),
		ImageOmittedTool: texts.Get("dialect/image_omitted_tool.txt"),
	}
}

// systemBlock returns a system block as the provider takes it in the middle of a conversation. The block of the transcript
// keeps what was said.
//
//   - Section changes are written into the text. A family has no words of its own for them.
//   - Tool changes go only to a provider that takes both system messages and tool changes there. For another one they are
//     left out and the list in the prefix counts, so the engine has to build a new prefix after such a change.
//   - Where the provider takes no system message there, the text goes as a notice. The prefix is never edited (FG18).
func systemBlock(b dialect.Block, s dialect.Switches) dialect.Block {
	b.Text = []byte(joinTexts(string(b.Text), updateText(b.System.Sections)))
	b.System.Sections = nil
	if !s.SystemInMessages || !s.ToolsInMessages {
		b.System = dialect.SystemChange{}
	}
	if !s.SystemInMessages {
		b.Kind = dialect.BlockNotice
	}
	return b
}

// dropImageBytes takes the bytes out of every image. Blocks that hold some are changed as copies: the caller still has
// the originals.
func dropImageBytes(blocks []dialect.Block) {
	for i := range blocks {
		b := &blocks[i]
		b.Content = withoutBytes(b.Content)
		for j, r := range b.Results {
			if hasBytes(r.Content) {
				b.Results = slices.Clone(b.Results)
				b.Results[j].Content = withoutBytes(r.Content)
			}
		}
	}
}

func withoutBytes(parts []dialect.ContentPart) []dialect.ContentPart {
	if !hasBytes(parts) {
		return parts
	}
	parts = slices.Clone(parts)
	for i := range parts {
		parts[i].Image.Data = nil
	}
	return parts
}

func hasBytes(parts []dialect.ContentPart) bool {
	return slices.ContainsFunc(parts, func(p dialect.ContentPart) bool { return p.Image.Data != nil })
}
