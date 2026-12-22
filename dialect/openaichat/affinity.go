package openaichat

import "fmt"

// The forms in which a provider takes the session of a request, so that it sends related requests to one machine.
const (
	// AffinityOpenAI is the three headers of OpenAI's own client.
	AffinityOpenAI = "openai"
	// AffinityNoSession is AffinityOpenAI without the header "session_id".
	AffinityNoSession = "openai-nosession"
	// AffinityOpenRouter is the one header of OpenRouter.
	AffinityOpenRouter = "openrouter"
)

// AffinityHeaders calls set for every header that names the session in the given form. The hop that sends the request
// to the provider calls it, for example with the Set method of a http.Header. An empty form or an empty session has no
// header. The session is not cut.
//
// The form is an argument because dialect.Switches has no field for it (docs/notes/proposal-FX-13-1.md).
func AffinityHeaders(form, session string, set func(name, value string)) error {
	var names []string
	switch form {
	case "":
	case AffinityOpenAI:
		names = []string{"session_id", "x-client-request-id", "x-session-affinity"}
	case AffinityNoSession:
		names = []string{"x-client-request-id", "x-session-affinity"}
	case AffinityOpenRouter:
		names = []string{"x-session-id"}
	default:
		return fmt.Errorf("%w: the form of the session headers is %q", ErrRequest, form)
	}
	if session != "" {
		for _, name := range names {
			set(name, session)
		}
	}
	return nil
}
