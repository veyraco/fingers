package port

import (
	"errors"
	"fmt"
	"testing"
)

// A step may be asked again only before the first byte of an answer (RC74), so every typed
// error must tell whether there was one, also through a wrapping error.
func TestEveryStepErrorTellsWhetherTheAnswerHadStarted(t *testing.T) {
	for _, started := range []bool{false, true} {
		for _, err := range []error{
			ErrBusy{Started: started},
			ErrProviderDown{Started: started},
			ErrLimitReached{Started: started},
			ErrLeaseUnavailable{Started: started},
			ErrConnectionRemoved{Started: started},
			ErrProviderOff{Started: started},
			ErrHandleRejected{Started: started},
			ErrBadRequest{Started: started},
			ErrTooLong{Started: started},
			ErrRouteMoved{Started: started},
			ErrCut{Started: started},
			ErrCapReached{Started: started},
			ErrAuthFailed{Started: started},
			ErrRenewed{Started: started},
			ErrUnknownModel{Started: started},
		} {
			var step StepError
			if !errors.As(fmt.Errorf("turn 3: %w", err), &step) {
				t.Errorf("%T is not a StepError", err)
				continue
			}
			if step.AnswerStarted() != started {
				t.Errorf("%T: AnswerStarted() = %v, want %v", err, step.AnswerStarted(), started)
			}
		}
	}
}
