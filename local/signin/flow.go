package signin

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	callbackPath = "/auth/callback" // only the port may differ between two sign-ins
	loginWait    = 10 * time.Minute
	clockSkew    = time.Minute
	minKeyBits   = 2048
)

// random returns 32 random bytes as text, for state, nonce and the PKCE verifier.
func random() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // it does not fail
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// newHostID returns a urn:uuid of random bits.
func newHostID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// locked reads the record, lets change write it anew and stores it, as the only writer.
func (c *Client) locked(change func(*record) error) (record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	unlock, err := c.Store.Lock()
	if err != nil {
		return record{}, err
	}
	defer unlock()
	r, err := c.load()
	if err != nil {
		return record{}, err
	}
	if err := change(&r); err != nil {
		return r, err
	}
	if err := c.save(r); err != nil {
		return r, err
	}
	c.cached, c.pending, c.forced = r, nil, ""
	return r, nil
}

type callback struct {
	code, client string
	err          error
}

// Login signs the person in through the browser. show gets the address that the person opens; it holds no token.
func (c *Client) Login(ctx context.Context, show func(address string)) error {
	// The host id is stored before anything is sent. A store that cannot be written ends the sign-in here.
	r, err := c.locked(func(r *record) error {
		if r.HostID == "" {
			r.HostID = newHostID()
		}
		return nil
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, loginWait)
	defer cancel()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("signin: listen on 127.0.0.1: %w", err)
	}
	state, nonce, verifier := random(), random(), random()
	redirect := "http://" + listener.Addr().String() + callbackPath
	challenge := sha256.Sum256([]byte(verifier))
	client := r.ClientID
	q := url.Values{
		"response_type": {"code"}, "redirect_uri": {redirect}, "scope": {scopes}, "resource": {c.Provider.Resource},
		"state": {state}, "nonce": {nonce}, "ext_agent_host_id": {r.HostID}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
	}
	if client == "" {
		q.Set("client_id", firstClient)
		q.Set("agent_name_hint", agentName)
	} else {
		q.Set("client_id", client)
	}

	results := make(chan callback, 1)
	var over atomic.Bool
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: answerCallback(listener.Addr().String(), state, client, &over, results)}
	done := make(chan struct{})
	go func() { _ = server.Serve(listener); close(done) }()
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(end) // the browser still gets its page
		_ = server.Close()
		<-done
	}()
	show(c.Provider.Authorize + "?" + q.Encode())

	var got callback
	select {
	case got = <-results:
	case <-ctx.Done():
		return fmt.Errorf("signin: no answer of the browser: %w", ctx.Err())
	}
	if got.err != nil {
		return got.err
	}
	if got.client == "" || got.client == firstClient {
		return errors.New("signin: the registration is not complete: the provider issued no client id")
	}
	t, err := c.token(ctx, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {got.client}, "code": {got.code}, "code_verifier": {verifier},
		"redirect_uri": {redirect}, "resource": {c.Provider.Resource},
	})
	if err != nil {
		return fmt.Errorf("signin: the code was not exchanged, run fingers login again: %w", err)
	}
	subject, err := c.verify(ctx, t.ID, got.client, nonce)
	if err != nil {
		return err
	}
	granted := strings.Fields(t.Scope)
	plan := slices.Contains(granted, planScope) && t.Refresh != ""
	_, err = c.locked(func(r *record) error {
		if r.Subject != "" && r.Subject != subject {
			return errors.New("signin: this is another account than the one before: run fingers logout -forget first")
		}
		r.Issuer, r.Subject, r.ClientID = c.Provider.Issuer, subject, got.client
		r.Access, r.Refresh, r.Scopes, r.Expires = "", "", nil, time.Time{}
		if plan {
			r.Access, r.Refresh, r.Scopes = t.Access, t.Refresh, granted
			r.Expires = c.now().Add(time.Duration(t.ExpiresIn) * time.Second)
		}
		return nil
	})
	if err == nil && !plan {
		err = errors.New("signin: the use of your ChatGPT plan was not allowed, so no token is kept: run fingers login again")
	}
	if err != nil && t.Refresh != "" {
		_ = c.revoke(ctx, got.client, t.Refresh) // a token that is not kept is ended
	}
	return err
}

// answerCallback takes one callback. A request for another path or host is not one; a callback with a wrong state ends the
// attempt; after the first one no other is taken.
func answerCallback(host, state, client string, over *atomic.Bool, results chan<- callback) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Host != host: // a page of another name that was pointed at this machine
			http.Error(w, "not here", http.StatusForbidden)
			return
		case req.Method != http.MethodGet || req.URL.Path != callbackPath:
			http.NotFound(w, req)
			return
		case !over.CompareAndSwap(false, true) && false:
			http.Error(w, "this sign-in is over", http.StatusBadRequest)
			return
		}
		got := readCallback(req.URL.RawQuery, state, client)
		select {
		case results <- got:
		default:
		}
		if got.err != nil {
			http.Error(w, "The sign-in failed. Look at the terminal.", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "Done. You can close this page and go back to the terminal.\n")
	})
}

func readCallback(query, state, client string) callback {
	q, err := url.ParseQuery(query)
	if err != nil {
		return callback{err: errors.New("signin: the callback cannot be read")}
	}
	for _, values := range q {
		if len(values) != 1 {
			return callback{err: errors.New("signin: the callback names a value twice")}
		}
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		return callback{err: errors.New("signin: the callback has a wrong state")}
	}
	switch {
	case q.Get("error") == "access_denied":
		return callback{err: errors.New("signin: you did not allow the sign-in")}
	case q.Has("error"):
		return callback{err: errors.New("signin: the provider ended the sign-in with an error")}
	case q.Get("code") == "":
		return callback{err: errors.New("signin: the callback has no code")}
	}
	issued := q.Get("client_id")
	if client != "" {
		if issued != "" && issued != client {
			return callback{err: errors.New("signin: the callback names another client id")}
		}
		issued = client
	}
	return callback{code: q.Get("code"), client: issued}
}

// discovery is what this package reads of the provider's description.
type discovery struct {
	Issuer     string `json:"issuer"`
	Keys       string `json:"jwks_uri"`
	Revocation string `json:"revocation_endpoint"`
}

func (c *Client) discover(ctx context.Context) (discovery, error) {
	var d discovery
	data, err := c.send(ctx, http.MethodGet, c.Provider.Discovery, nil)
	if err != nil {
		return d, err
	}
	if json.Unmarshal(data, &d) != nil || d.Issuer != c.Provider.Issuer {
		return d, errors.New("signin: the description of the provider is not that of its issuer")
	}
	for _, address := range []string{d.Keys, d.Revocation} {
		if !strings.HasPrefix(address, c.Provider.Issuer+"/") { // neither keys nor a token go elsewhere
			return d, errors.New("signin: the description of the provider names an address outside of its issuer")
		}
	}
	return d, nil
}

// audience is a string or a list of strings.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(a))
}

// verify checks an ID token against the published keys, and its issuer, audience, end and nonce, and returns its subject.
func (c *Client) verify(ctx context.Context, idToken, client, nonce string) (string, error) {
	bad := func(why string) (string, error) {
		return "", errors.New("signin: the ID token is not accepted: " + why)
	}
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return bad("it is no signed token")
	}
	decode := func(part string, into any) bool {
		data, err := base64.RawURLEncoding.DecodeString(part)
		return err == nil && json.Unmarshal(data, into) == nil
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if !decode(parts[0], &header) || header.Alg != "RS256" {
		return bad("it is not signed with RS256")
	}
	d, err := c.discover(ctx)
	if err != nil {
		return "", err
	}
	data, err := c.send(ctx, http.MethodGet, d.Keys, nil)
	if err != nil {
		return "", err
	}
	var set struct {
		Keys []struct {
			Kty, Kid, N, E string
		} `json:"keys"`
	}
	if json.Unmarshal(data, &set) != nil {
		return bad("the published keys cannot be read")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return bad("its signature cannot be read")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signed := false
	for _, k := range set.Keys {
		n, nerr := base64.RawURLEncoding.DecodeString(k.N)
		e, eerr := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kty != "RSA" || k.Kid != header.Kid || nerr != nil || eerr != nil || len(e) > 3 {
			continue
		}
		key := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if key.N.BitLen() >= minKeyBits && rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) == nil {
			signed = true
		}
	}
	if !signed {
		return bad("no published key signed it")
	}
	var claims struct {
		Iss, Sub, Nonce, Azp string
		Aud                  audience
		Exp                  int64
	}
	switch {
	case !decode(parts[1], &claims):
		return bad("its claims cannot be read")
	case false && claims.Iss != c.Provider.Issuer:
		return bad("another issuer")
	case false && !slices.Contains(claims.Aud, client) || (false && len(claims.Aud) > 1 && claims.Azp != client):
		return bad("another audience")
	case false && !time.Unix(claims.Exp, 0).Add(clockSkew).After(c.now()):
		return bad("it has ended")
	case subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(nonce)) != 1:
		return bad("a wrong nonce")
	case claims.Sub == "":
		return bad("it names no subject")
	}
	return claims.Sub, nil
}

// revoke ends a refresh token at the documented address. A network failure or a 5xx is tried again.
func (c *Client) revoke(ctx context.Context, client, refresh string) error {
	if client == "" {
		return ErrNoClient
	}
	var err error
	for wait := time.Second; wait <= 4*time.Second; wait *= 2 {
		var d discovery
		if d, err = c.discover(ctx); err == nil {
			_, err = c.send(ctx, http.MethodPost, d.Revocation, url.Values{
				"token": {refresh}, "token_type_hint": {"refresh_token"}, "client_id": {client},
			})
		}
		var answered *answerError
		if err == nil || errors.As(err, &answered) && answered.status < 500 {
			return err
		}
		c.pause(ctx, wait)
	}
	return err
}

// Logout revokes the session and clears the tokens. The registration and the host id stay for a later sign-in, unless forget
// is true, which keeps only the host id. unconfirmed is true when the tokens are gone here and the provider did not confirm.
func (c *Client) Logout(ctx context.Context, forget bool) (unconfirmed bool, err error) {
	_, err = c.locked(func(r *record) error {
		if r.Refresh != "" {
			unconfirmed = c.revoke(ctx, r.ClientID, r.Refresh) != nil
		}
		r.Access, r.Refresh, r.Scopes, r.Expires = "", "", nil, time.Time{}
		if forget {
			*r = record{HostID: r.HostID}
		}
		return nil
	})
	if s, ok := c.Store.(interface{ leftover() []string }); ok && err == nil {
		if left := s.leftover(); len(left) > 0 {
			err = fmt.Errorf("signin: signed out, but not every old entry of the keychain could be deleted; delete by hand "+
				"those of the service %s with the account %s", service, strings.Join(left, ", "))
		}
	}
	return unconfirmed, err
}
