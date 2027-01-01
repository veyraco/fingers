package local

import (
	"errors"
	"net/http"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/port"
)

// TestStepWithASignIn: a request names the program as the connection says, an error of Refused takes the place of the usual
// one, and a sign-in that is down for a moment stays so.
func TestStepWithASignIn(t *testing.T) {
	refused := errors.New("the limit of your plan is reached")
	var agent string
	conn := connection(dialect.OpenAIChat)
	conn.Agent = "Fingers/9.9.9"
	conn.Authorize = func(http.Header) error { return nil }
	conn.Refused = func(status int, _ http.Header, _ []byte) error {
		if status == http.StatusTooManyRequests {
			return refused
		}
		return nil
	}
	status := http.StatusTooManyRequests
	road := roundTrip(func(r *http.Request) (*http.Response, error) {
		agent = r.Header.Get("User-Agent")
		return says(status, "{}")(r)
	})
	step := func() error {
		m := NewModelStepperOver(map[string]Connection{"small": conn}, road)
		_, err := m.Step(t.Context(), stepRequest(t, openaichat.Family{}))
		return err
	}
	if err := step(); !errors.Is(err, refused) || agent != "Fingers/9.9.9" {
		t.Errorf("the program is %q and the error %v", agent, err)
	}
	status = http.StatusBadRequest
	if _, bad := errors.AsType[port.ErrBadRequest](step()); !bad {
		t.Error("an answer that Refused leaves is not handled as usual")
	}
	conn.Authorize = func(http.Header) error { return port.ErrProviderDown{} }
	if _, down := errors.AsType[port.ErrProviderDown](step()); !down {
		t.Error("a sign-in that is down is not tried again")
	}
}
