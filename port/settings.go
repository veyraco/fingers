package port

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/veyraco/fingers/dialect"
)

// RunSettings are the settings of a run that a manifest may carry. Every one is optional: a manifest without them gives,
// byte for byte, the requests that it gave before they existed. They fill dialect.StepOptions, and there is no second way
// to set these for a step of the loop.
//
// An output form that the route of the model does not take is left out, never an error in the middle of a run. No switch
// of a model record says that a route takes no effort: a request family sends the effort in its own form, and a provider
// may refuse it. A setting that nothing could carry out (an unknown effort, a form that is no schema, a tool the run does not have) is refused when the
// run starts: the run parks with core.ParkDefinitionUnreadable.
//
// What they do to the cached start of the prompt (FG18): CoreTools changes it, because it decides which definitions stand
// there. Effort, EffortAfterReturn, StepLimit and OutputSchema do not: a Prefix is built without them.
type RunSettings struct {
	// Effort is the reasoning effort of the steps of the loop: one of Efforts. Empty leaves it to the provider.
	Effort string `json:"effort,omitempty"`
	// EffortAfterReturn takes the place of Effort for the steps that come after the work was given back to the model
	// because its proof failed. The model stays the same. Empty means that Effort goes on.
	EffortAfterReturn string `json:"effort_after_return,omitempty"`
	// StepLimit is the most steps of the run. It can only lower the limit that holds without it; zero is no limit of its
	// own.
	StepLimit uint32 `json:"step_limit,omitempty"`
	// OutputSchema is the form of the final answer, a JSON Schema as dialect.OutputSchema takes it. It is sent with a step
	// that may call no tool and with no other. Only a run of the kind answer has such a step: the last one its limits
	// allow, or the one after a card. An answer that ends earlier, the usual case, is free text and no event says so, so a
	// host does not rely on the final answer having the form.
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	// CoreTools names the tools whose full definitions stand in the prompt from the start, in place of the core set of the
	// catalogue (ToolCatalogue.WithCore). Empty leaves the core set as the catalogue has it.
	CoreTools []string `json:"core_tools,omitempty"`
}

// Efforts are the words that RunSettings takes for an effort. Which of them a model tells apart is the business of its
// request family.
var Efforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// Check refuses settings that no request could carry. The tools of CoreTools are checked against the catalogue of the run
// by ToolCatalogue.WithCore. The text of the error holds no part of the form.
func (s RunSettings) Check() error {
	for _, effort := range []string{s.Effort, s.EffortAfterReturn} {
		if effort != "" && !slices.Contains(Efforts, effort) {
			return fmt.Errorf("run settings: %q is no effort", effort)
		}
	}
	if s.OutputSchema != nil {
		if err := dialect.CheckLimits(dialect.StepOptions{OutputSchema: &dialect.OutputSchema{Schema: s.OutputSchema}}); err != nil {
			return fmt.Errorf("run settings: %w", err)
		}
	}
	return nil
}

// WithCore returns the catalogue with the named tools as its core set. Every other granted tool, one of the old core set
// too, is a deferred one and is reached as every deferred tool is: a tool that left the core set gets its line in the
// index. A gateway whose search looks through the deferred tools only has to look through these as well; it reads the names
// in the manifest it is given. A name that is no granted tool is an error. Without names the catalogue is returned as it
// is; the input is never changed.
func (c ToolCatalogue) WithCore(names []string) (ToolCatalogue, error) {
	if len(names) == 0 {
		return c, nil
	}
	granted := slices.Concat(c.Core, c.Deferred)
	for _, name := range names {
		if !slices.ContainsFunc(granted, func(t ToolDef) bool { return t.Name == name }) {
			return ToolCatalogue{}, fmt.Errorf("run settings: the run has no tool %q", name)
		}
	}
	core, deferred, index := []ToolDef(nil), []ToolDef(nil), slices.Clone(c.Index)
	for i, t := range granted {
		if slices.Contains(names, t.Name) {
			core = append(core, t)
			continue
		}
		deferred = append(deferred, t)
		if i < len(c.Core) {
			if len(index) > 0 && index[len(index)-1] != '\n' {
				index = append(index, '\n')
			}
			index = fmt.Appendf(index, "- %s: %s\n", t.Name, t.Description)
		}
	}
	c.Core, c.Deferred, c.Index = core, deferred, index
	return c, nil
}
