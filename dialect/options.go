package dialect

import (
	"errors"
	"fmt"
)

// CheckOptions refuses options that the request would not carry out (FG19, GR76): the hop that owns the options calls it
// before Family.Frame and sends nothing when it gives an error.
//
// Providers exist that pass over a field they do not know, so a request that is sent anyway can come back as an answer
// without its form and without a sign of it. A Family that is no OptionChecker has neither stop sequences nor an output
// schema.
func CheckOptions(f Family, o CallOptions) error {
	if c, ok := f.(OptionChecker); ok {
		return c.CheckOptions(o)
	}
	if o.OutputSchema != nil || o.Stop != nil && len(*o.Stop) > 0 {
		return fmt.Errorf("dialect: the family %q has no stop sequences and no output schema", f.Name())
	}
	return nil
}

// CheckAnswer is the part of OptionChecker that is the same for every family with both options (GR76, GR662). It refuses
// stop sequences for a model that takes none, an output schema for a provider that cannot hold an answer to one, and what
// CheckLimits refuses. The text of the error holds no part of the options.
func CheckAnswer(o CallOptions) error {
	switch {
	case o.Switches.NoStop && o.Stop != nil && len(*o.Stop) > 0:
		return errors.New("the model takes no stop sequences")
	case !o.Switches.OutputSchema && o.OutputSchema != nil:
		return errors.New("the model takes no output schema")
	}
	return CheckLimits(o.StepOptions)
}
