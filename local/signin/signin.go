// Package signin is the sign-in with a plan of a person on that person's own computer (GR76).
//
// It knows one provider, ChatGPT, and does only what the provider's pages for open local programs say:
//
//   - https://developers.openai.com/siwc/token-sharing-open-source/sign-in
//   - https://developers.openai.com/siwc/token-sharing-open-source/profiles-and-sessions
//   - https://developers.openai.com/siwc/token-sharing-open-source/errors-and-recovery
//
// The rules:
//
//   - The program names itself as Fingers, and with its version in every request. No name, id, header or text of another
//     program is used.
//   - A token is only in the Store, in memory and in the request that needs it. No error, log or URL holds one.
//   - One writer renews: a lock between processes, and the record is read again under it. A rotated refresh token is
//     stored before its access token is used.
//   - Without an issued client id nothing is sent that needs one.
package signin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/port"
)

// Provider is where a sign-in happens (GR76). Tests put a fake one on the loopback address here.
type Provider struct {
	Authorize string // the page that the person opens
	Token     string // exchange and renewal
	Discovery string // names the published keys and the revocation address
	Issuer    string // of the ID token
	Resource  string // what the tokens are for, and the base address of model requests
}

// ChatGPT returns the addresses that the provider's pages give.
func ChatGPT() Provider {
	return Provider{
		Authorize: "https://auth.openai.com/api/accounts/authorize",
		Token:     "https://auth.openai.com/api/accounts/oauth/token",
		Discovery: "https://auth.openai.com/.well-known/openid-configuration",
		Issuer:    "https://auth.openai.com",
		Resource:  "https://api.openai.com/v1",
	}
}

const (
	// firstClient is the documented entry of a first registration. It is never stored and never used at the token address.
	firstClient = "dynamic_agent_client"
	agentName   = "Fingers"
	scopes      = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	planScope   = "chatgpt.tokens.use.direct"
	usagePage   = "https://chatgpt.com/settings/usage"
	// early is how long before its end an access token is renewed.
	early   = 5 * time.Minute
	maxBody = 1 << 20
)

// The errors that a person has to act on.
var (
	// ErrSignedOut means that there is no sign-in to use.
	ErrSignedOut = errors.New("not signed in to ChatGPT: run fingers login")
	// ErrSignInAgain means that the provider ended the sign-in.
	ErrSignInAgain = errors.New("the ChatGPT sign-in has ended: sign in again with fingers login")
	// ErrNoClient means that there is no issued client id, so nothing is sent.
	ErrNoClient = errors.New("signin: there is no issued client id, so this sign-in is not configured: run fingers login")
)

// record is what is stored. The ID token is not kept: it is checked once.
type record struct {
	HostID   string    `json:"ext_agent_host_id"`
	Issuer   string    `json:"issuer,omitempty"`
	Subject  string    `json:"subject,omitempty"`
	ClientID string    `json:"client_id,omitempty"`
	Access   string    `json:"access_token,omitempty"`
	Refresh  string    `json:"refresh_token,omitempty"`
	Scopes   []string  `json:"scopes,omitempty"`
	Expires  time.Time `json:"expires_at,omitzero"`
}

// Client signs in, renews and signs out (GR76). It is safe for use by several tasks.
type Client struct {
	Provider Provider
	Store    Store

	agent string
	http  *http.Client
	now   func() time.Time
	pause func(context.Context, time.Duration)

	mu      sync.Mutex
	cached  record
	pending *record // a renewed record that could not be stored yet; its old token is already given up
	forced  string  // the access token that a renewal after a refusal gave: it gets no second one

	hidden  sync.Mutex
	secrets []string
}

// New returns the client of ChatGPT over a store, for the program of this version.
func New(store Store, version string) *Client {
	return &Client{
		Provider: ChatGPT(), Store: store, agent: agentName + "/" + version, now: time.Now,
		http: &http.Client{
			Timeout: 30 * time.Second,
			// A redirect would carry a code or a token to another address.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		pause: func(ctx context.Context, d time.Duration) {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
			case <-ctx.Done():
			}
		},
	}
}

// Status is what a person is told about the sign-in. It holds no secret (GR76).
type Status struct {
	SignedIn   bool
	Registered bool // a client id was issued, so the next sign-in needs no new registration
	Expires    time.Time
	Where      string // the store
}

// Status reads the store. It sends nothing.
func (c *Client) Status() (Status, error) {
	r, err := c.load()
	return Status{SignedIn: r.Refresh != "", Registered: r.ClientID != "", Expires: r.Expires, Where: c.Store.Where()}, err
}

func (c *Client) load() (record, error) {
	var r record
	data, err := c.Store.Load()
	if err != nil || len(data) == 0 {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return record{}, fmt.Errorf("signin: the record in %s is damaged", c.Store.Where())
	}
	c.keepOut(r.Access, r.Refresh)
	return r, nil
}

func (c *Client) save(r record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	c.keepOut(r.Access, r.Refresh)
	return c.Store.Save(data)
}

// keepOut remembers values that Hide takes out.
func (c *Client) keepOut(values ...string) {
	c.hidden.Lock()
	defer c.hidden.Unlock()
	for _, v := range values {
		if len(v) >= 8 && !slices.Contains(c.secrets, v) {
			c.secrets = append(c.secrets, v)
		}
	}
}

// Hide takes every token that this process has seen, and what a keychain holds of it, out of a text. A file that another
// program wrote is read again first.
func (c *Client) Hide(text []byte) []byte {
	if s, ok := c.Store.(interface{ changed() bool }); ok && s.changed() {
		_, _ = c.load() // a file that cannot be read leaves what is known
	}
	c.hidden.Lock()
	all := slices.Clone(c.secrets)
	c.hidden.Unlock()
	if s, ok := c.Store.(interface{ stored() []string }); ok {
		all = append(all, s.stored()...)
	}
	// The longest first: a value that begins with another one would keep its end otherwise.
	slices.SortFunc(all, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	out := string(text)
	for _, secret := range all {
		out = strings.ReplaceAll(out, secret, "[a key was here]")
	}
	return []byte(out)
}

// Authorize puts the access token into the headers of a model request, and renews it before its end. It is the Authorize of a
// connection.
func (c *Client) Authorize(h http.Header) error {
	token, err := c.access(context.Background(), "")
	if err != nil {
		return err
	}
	h.Set("Authorization", "Bearer "+token)
	return nil
}

// access returns a token that can be used. refused names a token that the provider did not take: it is renewed although
// its time is not over.
func (c *Client) access(ctx context.Context, refused string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	usable := func(r record) bool {
		return c.pending == nil && r.Access != "" && r.Access != refused && r.Expires.Sub(c.now()) > early
	}
	if usable(c.cached) {
		return c.cached.Access, nil
	}
	unlock, err := c.Store.Lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	if c.pending != nil { // the token in the store is given up already: nothing is done before the new one is stored
		if err := c.save(*c.pending); err != nil {
			return "", fmt.Errorf("signin: the renewed sign-in cannot be stored: %w", err)
		}
		c.pending = nil
	}
	r, err := c.load() // another process may have renewed, or signed out
	if err != nil {
		return "", err
	}
	c.cached = r
	switch {
	case usable(r):
		return r.Access, nil
	case r.Refresh == "" && r.ClientID != "":
		return "", ErrSignInAgain
	case r.Refresh == "":
		return "", ErrSignedOut
	case r.ClientID == "":
		return "", ErrNoClient
	}
	return c.renew(ctx, r, refused)
}

// renew asks for new tokens. The caller holds both locks.
func (c *Client) renew(ctx context.Context, r record, refused string) (string, error) {
	// Once the request is sent the old token may be gone, so the end of the caller does not stop it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	t, err := c.token(ctx, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {r.ClientID}, "refresh_token": {r.Refresh}, "resource": {c.Provider.Resource},
	})
	var answered *answerError
	if errors.As(err, &answered) && answered.final() {
		r.Access, r.Refresh, r.Scopes, r.Expires = "", "", nil, time.Time{}
		c.cached = r
		return "", errors.Join(ErrSignInAgain, c.save(r))
	}
	if errors.As(err, &answered) && answered.code == "invalid_client" {
		return "", errors.New("signin: the provider does not know this client: run fingers logout -forget and fingers login")
	}
	if err != nil {
		if r.Access != refused && r.Expires.After(c.now()) {
			return r.Access, nil // still good; the next request tries again
		}
		return "", fmt.Errorf("%w: the sign-in could not be renewed: %v", port.ErrProviderDown{}, err)
	}
	r.Access, r.Expires = t.Access, c.now().Add(time.Duration(t.ExpiresIn)*time.Second)
	if t.Refresh != "" {
		r.Refresh = t.Refresh
	}
	if t.Scope != "" {
		r.Scopes = strings.Fields(t.Scope)
	}
	c.cached = r
	if err := c.save(r); err != nil {
		c.pending = &r
		return "", fmt.Errorf("signin: the renewed sign-in cannot be stored: %w", err)
	}
	return r.Access, nil
}

// word is a name that a provider gives an error. Nothing else of an answer is shown.
var word = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// errorCode reads {"error":"x"} and {"error":{"code":"x"}}.
func errorCode(body []byte) string {
	var a struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &a) != nil {
		return ""
	}
	var code string
	if json.Unmarshal(a.Error, &code) != nil {
		var o struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(a.Error, &o) == nil {
			code = o.Code
		}
	}
	if !word.MatchString(code) {
		return ""
	}
	return code
}

// answerError is an answer of the provider that is not a success.
type answerError struct {
	status int
	code   string
}

func (e *answerError) Error() string {
	return strings.TrimSpace(fmt.Sprintf("the provider answered %d %s", e.status, e.code))
}

// final says that the refresh token cannot be used any more.
func (e *answerError) final() bool {
	switch e.code {
	case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated",
		"refresh_token_reused":
		return true
	}
	return false
}

// send makes one request with the name of this program, and reads a bounded answer.
func (c *Client) send(ctx context.Context, method, address string, form url.Values) ([]byte, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, errors.New("signin: the address cannot be used")
	}
	req.Header.Set("User-Agent", c.agent)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("signin: %w", err) // it names the address, which holds no secret
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("signin: the answer broke off: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, &answerError{res.StatusCode, errorCode(data)}
	}
	return data, nil
}

type tokens struct {
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	ID        string `json:"id_token"`
	Scope     string `json:"scope"`
	ExpiresIn int64  `json:"expires_in"`
}

func (c *Client) token(ctx context.Context, form url.Values) (tokens, error) {
	var t tokens
	data, err := c.send(ctx, http.MethodPost, c.Provider.Token, form)
	if err != nil {
		return t, err
	}
	if json.Unmarshal(data, &t) != nil || t.Access == "" || t.ExpiresIn <= 0 {
		return tokens{}, errors.New("signin: the token answer cannot be read")
	}
	c.keepOut(t.Access, t.Refresh, t.ID)
	return t, nil
}

// The sentences for the two codes that can come as an answer or inside a stream.
const (
	limitReached = "your ChatGPT plan usage limit is reached; see " + usagePage
	cannotCheck  = "ChatGPT cannot check your plan at the moment"
)

// StreamWords returns the words for the person for the error of a stream that had started, whose text names a code of the
// provider. Every other text stays as it is.
func StreamWords(fault string) string {
	switch {
	case strings.Contains(fault, "subscription_sharing_usage_limit_exceeded"):
		return limitReached
	case strings.Contains(fault, "subscription_sharing_usage_unavailable"):
		return cannotCheck
	}
	return fault
}

// Refused turns an answer of a model request that is not a stream into words for the person. nil: the usual handling of the
// status. sent holds the headers of the refused request. It is the Refused of a connection.
func (c *Client) Refused(status int, sent http.Header, body []byte) error {
	say := func(format string, args ...any) error {
		return port.ErrBadRequest{Detail: fmt.Sprintf(format, args...)}
	}
	switch code := errorCode(body); {
	case status == http.StatusTooManyRequests && code == "subscription_sharing_usage_limit_exceeded":
		return say("%s", limitReached)
	case status == http.StatusServiceUnavailable &&
		(code == "subscription_sharing_usage_unavailable" || code == "subscription_sharing_user_unavailable"):
		return fmt.Errorf("%w: %s", port.ErrProviderDown{}, cannotCheck)
	case status == http.StatusForbidden && code == "subscription_sharing_user_not_eligible":
		return say("This plan cannot be used here")
	case status == http.StatusUnauthorized && code == "subscription_sharing_invalid_user":
		return c.renewOnce(strings.TrimPrefix(sent.Get("Authorization"), "Bearer "))
	case code == "subscription_sharing_unsupported_capability" || code == "subscription_sharing_route_not_supported" ||
		code == "chatpass_v2_scope_not_authorized" || code == "chatpass_v2_invalid_authorization_context":
		return say("this is a fault of Fingers, please report it: the provider answered %d %s", status, code)
	case code == "" && (status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusServiceUnavailable):
		return say("the provider refused the request (status %d)", status)
	}
	return nil
}

// renewOnce renews after a refused token, once. Only a final error of the renewal asks for a new sign-in. Several tasks can
// be refused with one token: the first renews, the others find another token and try it.
func (c *Client) renewOnce(refused string) error {
	c.mu.Lock()
	current, second := c.cached.Access, refused != "" && refused == c.forced
	c.mu.Unlock()
	switch {
	case second:
		return port.ErrBadRequest{Detail: "the provider refused the sign-in also after its renewal"}
	case current != refused:
		return fmt.Errorf("%w: the sign-in has changed, try again", port.ErrProviderDown{})
	}
	token, err := c.access(context.Background(), refused)
	if _, down := errors.AsType[port.ErrProviderDown](err); down {
		return err
	}
	if err != nil {
		return port.ErrBadRequest{Detail: err.Error()}
	}
	c.mu.Lock()
	c.forced = token
	c.mu.Unlock()
	return fmt.Errorf("%w: the sign-in was renewed", port.ErrProviderDown{})
}
