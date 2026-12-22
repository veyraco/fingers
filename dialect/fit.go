package dialect

import "slices"

// FitTexts are the fixed texts of the history repair. The caller reads them from the text files.
//
// They are no_result.txt, image_omitted_user.txt and image_omitted_tool.txt of the package dialect/texts (GR607).
type FitTexts struct{ NoResult, ImageOmittedUser, ImageOmittedTool string }

// Fit returns the blocks as the model of m may receive them: reasoning that another model wrote is
// dropped, an image for a model without image input becomes its placeholder text (one per run of
// images), a tool call without a result gets the result t.NoResult as an error, and a system change
// that falls between a call and its results moves behind the results. A failed answer never reaches
// Fit: the engine throws it away and the session projection leaves it out.
// It never changes its input and returns the input slice itself when nothing has to change.
//
// Fit is for a whole transcript whose last tool calls have ended (GR607, FG46). It cannot tell a call that still runs
// from one that nobody will answer: given an answer alone, it writes the error result.
//
// In detail:
//   - Another model is one whose family or alias differs from the Author of the answer. The signatures on its text and
//     its tool calls go with the reasoning, because no other model can read them. An answer that held nothing but such
//     reasoning is dropped as a block.
//   - The results of a call are looked for up to the next answer. The missing ones follow the results that are there,
//     or stand in a block of their own right behind the answer.
//   - The blocks that are returned may share memory with the input. Nobody writes to either.
func Fit(blocks []Block, m ModelRecord, t FitTexts) []Block {
	return pairResults(fitBlocks(blocks, m, t), t.NoResult)
}

// fitBlocks applies the two rules that look at one block: foreign reasoning and images.
func fitBlocks(blocks []Block, m ModelRecord, t FitTexts) []Block {
	var out []Block // nil as long as nothing changed
	for i := range blocks {
		b, changed := fitBlock(&blocks[i], m, t)
		if changed && out == nil {
			out = append(make([]Block, 0, len(blocks)), blocks[:i]...)
		}
		if emptied := changed && b.Kind == BlockAnswer && len(b.Parts) == 0; out != nil && !emptied {
			out = append(out, *b)
		}
	}
	if out == nil {
		return blocks
	}
	return out
}

// fitBlock returns b itself, or a changed copy.
func fitBlock(b *Block, m ModelRecord, t FitTexts) (fitted *Block, changed bool) {
	switch {
	case b.Kind == BlockAnswer:
		if b.Author.Family == m.Family && b.Author.Model == m.Model || !slices.ContainsFunc(b.Parts, ofItsAuthor) {
			return b, false
		}
		c := *b
		c.Parts = make([]AnswerPart, 0, len(b.Parts))
		for _, p := range b.Parts {
			if p.Kind != AnswerReasoning {
				p.Opaque = nil
				c.Parts = append(c.Parts, p)
			}
		}
		return &c, true
	case m.Images:
		return b, false
	case b.Kind == BlockResults:
		if !slices.ContainsFunc(b.Results, func(r CallResult) bool { return slices.ContainsFunc(r.Content, isImage) }) {
			return b, false
		}
		c := *b
		c.Results = slices.Clone(b.Results)
		for i := range c.Results {
			c.Results[i].Content = omitImages(c.Results[i].Content, t.ImageOmittedTool)
		}
		return &c, true
	case slices.ContainsFunc(b.Content, isImage):
		c := *b
		c.Content = omitImages(b.Content, t.ImageOmittedUser)
		return &c, true
	}
	return b, false
}

// ofItsAuthor reports whether a part holds something that only the model that wrote it can read.
func ofItsAuthor(p AnswerPart) bool { return p.Kind == AnswerReasoning || len(p.Opaque) > 0 }

func isImage(p ContentPart) bool { return p.Kind == ContentImage }

// omitImages returns the parts with each run of images replaced by one placeholder. An image right behind a text that
// equals the placeholder gets none of its own, as in the legacy code.
func omitImages(parts []ContentPart, placeholder string) []ContentPart {
	if !slices.ContainsFunc(parts, isImage) {
		return parts
	}
	out := make([]ContentPart, 0, len(parts))
	said := false // the last part of out says it already
	for _, p := range parts {
		if !isImage(p) {
			out = append(out, p)
			said = string(p.Text) == placeholder
		} else if !said {
			out = append(out, ContentPart{Kind: ContentText, Text: []byte(placeholder)})
			said = true
		}
	}
	return out
}

// pairResults applies the two rules that look at an answer together with what follows it: every tool call has a result,
// and no system change stands before the results.
func pairResults(blocks []Block, noResult string) []Block {
	var out []Block // nil as long as nothing changed
	for start, end := 0, 0; start < len(blocks); start = end {
		// A turn is an answer with everything up to the next answer.
		for end = start + 1; end < len(blocks) && blocks[end].Kind != BlockAnswer; end++ {
		}
		turn := blocks[start:end]
		if turn[0].Kind != BlockAnswer || !slices.ContainsFunc(turn[0].Parts, isCall) {
			out = appendIfChanged(out, turn)
			continue
		}
		last := len(turn) - 1 // the last results of the turn; 0, the answer itself, when it has none
		for last > 0 && turn[last].Kind != BlockResults {
			last--
		}
		missing := unanswered(turn[0].Parts, turn[1:last+1], noResult)
		if len(missing) == 0 && !slices.ContainsFunc(turn[:last], isSystem) {
			out = appendIfChanged(out, turn)
			continue
		}

		if out == nil {
			out = append(make([]Block, 0, len(blocks)+1), blocks[:start]...)
		}
		if last == 0 {
			out = append(out, turn[0], Block{Kind: BlockResults, Results: missing})
			out = append(out, turn[1:]...)
			continue
		}
		for _, b := range turn[:last] {
			if !isSystem(b) {
				out = append(out, b)
			}
		}
		results := turn[last]
		if len(missing) > 0 {
			results.Results = slices.Concat(results.Results, missing)
		}
		out = append(out, results)
		for _, b := range turn[:last] {
			if isSystem(b) {
				out = append(out, b)
			}
		}
		out = append(out, turn[last+1:]...)
	}
	if out == nil {
		return blocks
	}
	return out
}

// appendIfChanged appends a turn that stays as it is, once an earlier one was changed.
func appendIfChanged(out, turn []Block) []Block {
	if out == nil {
		return nil
	}
	return append(out, turn...)
}

func isCall(p AnswerPart) bool { return p.Kind == AnswerToolCall }

func isSystem(b Block) bool { return b.Kind == BlockSystem }

// unanswered returns an error result for every tool call of an answer that has none in the blocks behind it.
func unanswered(answer []AnswerPart, behind []Block, noResult string) []CallResult {
	// The usual turn has one results block with one result per call, in order. It is found without a table.
	if n := len(behind); n > 0 && inOrder(answer, behind[n-1].Results) {
		return nil
	}
	answered := make(map[string]bool)
	for _, b := range behind {
		for _, r := range b.Results {
			answered[r.CallID] = true
		}
	}
	var missing []CallResult
	for _, p := range answer {
		if isCall(p) && !answered[p.CallID] {
			missing = append(missing, CallResult{CallID: p.CallID, Tool: p.Tool, Body: []byte(noResult), Failed: true})
		}
	}
	return missing
}

// inOrder reports whether the results begin with one result for each call, in the order of the calls.
func inOrder(answer []AnswerPart, results []CallResult) bool {
	n := 0
	for _, p := range answer {
		if !isCall(p) {
			continue
		}
		if n == len(results) || results[n].CallID != p.CallID {
			return false
		}
		n++
	}
	return true
}
