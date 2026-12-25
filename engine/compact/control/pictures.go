package control

import (
	"slices"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/prompt"
)

// A provider of the anthropic_messages family takes a request with many pictures badly. So above mostPictures the oldest
// pictures of tool results give way, in steps of pictureStep: the number that is left out follows from the journal alone, every
// holder of the run builds the same bytes, and the cached start of the request changes only at every tenth picture.
const (
	mostPictures = 20
	pictureStep  = 10
)

// leavesOutPictures reports whether older pictures of tool results are left out of the requests of a model.
func leavesOutPictures(model dialect.ModelRecord) bool {
	return model.Family == dialect.AnthropicMessages && model.Images
}

// tooManyPictures reports whether the request that the run would make has more pictures than the provider takes well, and
// some of them may go. It reads nothing but the pieces.
func tooManyPictures(model dialect.ModelRecord, ps *prompt.Pieces) bool {
	all, ofResults, _ := ps.Pictures()
	return leavesOutPictures(model) && all > mostPictures && ofResults > 0
}

// omitPictures puts the placeholder of an omitted picture in the place of the oldest pictures of tool results. With n pictures
// in the blocks and n above mostPictures, the oldest pictureStep times the steps that n is above it are left out, or all of the
// tool results when there are fewer. Pictures of the order and of people stay. blocks are those of the journal. It returns how
// many it left out.
func omitPictures(model dialect.ModelRecord, blocks []dialect.Block) (omitted int) {
	if !leavesOutPictures(model) {
		return 0
	}
	n := 0
	for i := range blocks {
		n += countPictures(blocks[i].Content)
		for _, r := range blocks[i].Results {
			n += countPictures(r.Content)
		}
	}
	if n <= mostPictures {
		return 0
	}
	most := (n - mostPictures + pictureStep - 1) / pictureStep * pictureStep
	left := most
	placeholder := texts.Get("dialect/image_omitted_tool.txt")
	for i := range blocks {
		for j := range blocks[i].Results {
			if r := &blocks[i].Results[j]; left > 0 && countPictures(r.Content) > 0 {
				r.Content, left = withoutOldest(r.Content, left, placeholder)
			}
		}
	}
	return most - left
}

func countPictures(parts []dialect.ContentPart) (n int) {
	for _, p := range parts {
		if p.Kind == dialect.ContentImage {
			n++
		}
	}
	return n
}

// withoutOldest returns the parts with up to left of its first pictures replaced, one placeholder for each run of them, and
// how many are left to replace after them. parts is not changed.
func withoutOldest(parts []dialect.ContentPart, left int, placeholder string) ([]dialect.ContentPart, int) {
	out := make([]dialect.ContentPart, 0, len(parts))
	said := false // the last part of out says it already
	for _, p := range parts {
		switch {
		case p.Kind != dialect.ContentImage:
			out = append(out, p)
			said = string(p.Text) == placeholder
		case left > 0:
			left--
			if !said {
				out = append(out, dialect.ContentPart{Kind: dialect.ContentText, Text: []byte(placeholder)})
				said = true
			}
		default:
			out = append(out, p)
			said = false
		}
	}
	return slices.Clip(out), left
}

// leftOut notes how many pictures the request that was just built leaves out, and reports those that the request before it did
// not leave out. So a picture is reported once by a copy, about ten together. What is remembered goes with the run: the next
// copy that holds it, and the next model, report anew what their first request leaves out.
func (c *Control) leftOut(r engine.ContextRun, s *state, omitted int) {
	if more := omitted - s.omitted; more > 0 {
		c.observe(r, Report{Action: PicturesLeftOut, Pictures: more, Conn: s.conn})
	}
	s.omitted = omitted
}

// trim has the request built again without the pictures that omitPictures leaves out.
func (c *Control) trim(r engine.ContextRun, s *state) error {
	h, err := r.History()
	if err != nil {
		return err
	}
	_, omitted := s.apply(h)
	if err := r.Rebuild(h.Blocks); err != nil {
		return err
	}
	c.leftOut(r, s, omitted)
	return nil
}
