package engine

import (
	"slices"

	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

// This file is what the engine makes of the run settings of a manifest (port.RunSettings). The core tools are the business
// of the prompt builder; the rest fills the options of a step. Without settings every step has the options it had before.

// OutputForm is what Event.LeftOut names when a step was due the form of the final answer (port.RunSettings.OutputSchema)
// and the route of its model does not take one.
const OutputForm = "output_form"

// effort is the reasoning effort of the step that is sent now: that of the manifest, and from the moment the work was given
// back to the model, its effort after a return. Empty leaves it to the provider. The model is the same in both.
func (a *actor) effort() string {
	s := a.rc.Manifest.Doc.RunSettings()
	if a.returned && s.EffortAfterReturn != "" {
		return s.EffortAfterReturn
	}
	return s.Effort
}

// stepLimit is the most steps of the run: the limit of the engine, that of an answer for an answer, and that of the
// manifest, whichever is the lowest.
func (a *actor) stepLimit() int {
	most := a.e.c.Turns
	if a.answers() {
		most = min(most, answerSteps)
	}
	if n := a.rc.Manifest.Doc.RunSettings().StepLimit; n > 0 && uint64(n) < uint64(max(most, 0)) {
		most = int(n)
	}
	if b := a.host.bound; b > 0 && b < most {
		most = b
	}
	return most
}

// form puts the form of the final answer on a step that may call no tool, and on no other: a form rules every text of the
// model, and a step that may call tools is not yet the final answer. It returns what Event.LeftOut says when the route of
// the model takes no form: the step is then sent without it, and whoever reads the answer has to check it.
func (a *actor) form(o *dialect.StepOptions) []string {
	s := a.rc.Manifest.Doc.RunSettings()
	if s.OutputSchema == nil || !o.NoTools {
		return nil
	}
	with := *o
	with.OutputSchema = &dialect.OutputSchema{Schema: s.OutputSchema}
	if dialect.CheckOptions(a.e.d.Families[a.model.Family], dialect.CallOptions{StepOptions: with, Switches: a.model.Switches}) != nil {
		return []string{OutputForm}
	}
	*o = with
	return nil
}

// returned reports whether the notices of a journal say that the work was given back to the model: one of them is the
// notice about a failed proof.
func returned(notices []string) bool {
	return slices.ContainsFunc(notices, func(text string) bool {
		return noticeKind([]byte(text)) == journalv1.NoticeKind_NOTICE_KIND_PROOF_MISSING
	})
}
