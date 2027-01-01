package signin

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/port"
)

// The values that must show up in no error and no address.
const (
	canaryAccess  = "canary-access-token-1234567890"
	canaryRefresh = "canary-refresh-token-1234567890"
	issued        = "oaiapp_test_1"
)

type object = map[string]any

// fake is the provider on the loopback address.
type fake struct {
	url string
	key *rsa.PrivateKey

	mu           sync.Mutex
	nonce        string
	challenge    string
	claims       func(object) // spoils the claims of the ID token
	signer       *rsa.PrivateKey
	scope        string
	tokenStatus  int
	tokenCode    string
	revokeStatus int
	renewals     int
	tokens       []url.Values
	revoked      []url.Values
	agents       []string
}

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, minKeyBits)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{key: newKey(t), scope: scopes}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

func encoded(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// idToken is signed with the signer, or with the published key.
func (f *fake) idToken() string {
	claims := object{"iss": f.url, "aud": issued, "sub": "person-1", "nonce": f.nonce, "exp": time.Now().Add(time.Hour).Unix()}
	if f.claims != nil {
		f.claims(claims)
	}
	header, _ := json.Marshal(object{"alg": "RS256", "kid": "k1"})
	body, _ := json.Marshal(claims)
	signed := encoded(header) + "." + encoded(body)
	digest := sha256.Sum256([]byte(signed))
	key := f.key
	if f.signer != nil {
		key = f.signer
	}
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		panic(err)
	}
	return signed + "." + encoded(signature)
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agents = append(f.agents, r.UserAgent())
	reply := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		reply(200, object{"issuer": f.url, "jwks_uri": f.url + "/keys", "revocation_endpoint": f.url + "/revoke"})
	case "/keys":
		reply(200, object{"keys": []object{{
			"kty": "RSA", "kid": "k1", "n": encoded(f.key.N.Bytes()), "e": encoded(big.NewInt(int64(f.key.E)).Bytes()),
		}}})
	case "/token":
		_ = r.ParseForm()
		f.tokens = append(f.tokens, r.PostForm)
		if f.tokenStatus != 0 {
			reply(f.tokenStatus, object{"error": f.tokenCode, "error_description": canaryRefresh})
			return
		}
		if r.PostForm.Get("grant_type") == "refresh_token" {
			f.renewals++
			n := strings.Repeat("i", f.renewals)
			reply(200, object{"access_token": canaryAccess + n, "refresh_token": canaryRefresh + n, "expires_in": 3600})
			return
		}
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if encoded(sum[:]) != f.challenge {
			reply(400, object{"error": "invalid_grant"})
			return
		}
		reply(200, object{
			"access_token": canaryAccess, "refresh_token": canaryRefresh, "id_token": f.idToken(), "scope": f.scope,
			"expires_in": 3600,
		})
	case "/revoke":
		_ = r.ParseForm()
		f.revoked = append(f.revoked, r.PostForm)
		if f.revokeStatus != 0 {
			reply(f.revokeStatus, object{})
		}
	default:
		http.NotFound(w, r)
	}
}

func (f *fake) tokenRequests() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.tokens)
}

func folder(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fileStore(t *testing.T, path string) Store {
	t.Helper()
	s, err := NewFileStore(path, folder(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func clientOf(f *fake, store Store) *Client {
	c := New(store, "1.2.3")
	c.Provider = Provider{
		Authorize: f.url + "/authorize", Token: f.url + "/token", Discovery: f.url + "/.well-known/openid-configuration",
		Issuer: f.url, Resource: "https://api.example.com/v1",
	}
	c.pause = func(context.Context, time.Duration) {}
	return c
}

// get is the browser.
func get(t *testing.T, address, host string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

// browse opens the address of a sign-in and comes back to the program. change spoils the callback.
func browse(t *testing.T, f *fake, change func(url.Values)) (func(string), *url.Values) {
	asked := &url.Values{}
	return func(address string) {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		*asked = q
		f.mu.Lock()
		f.nonce, f.challenge = q.Get("nonce"), q.Get("code_challenge")
		f.mu.Unlock()
		back := url.Values{"code": {"the-code"}, "state": {q.Get("state")}}
		if q.Get("client_id") == firstClient {
			back.Set("client_id", issued)
		}
		if change != nil {
			change(back)
		}
		get(t, q.Get("redirect_uri")+"?"+back.Encode(), "")
	}, asked
}

func noCanary(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(text, "canary-") {
			t.Errorf("a token is in %q", text)
		}
	}
}

func stored(t *testing.T, c *Client) record {
	t.Helper()
	r, err := c.load()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestLogin: the sign-in asks for what the provider's pages say, under the name of this program, and keeps the tokens of a
// checked ID token. The second one uses the issued client id.
func TestLogin(t *testing.T) {
	f := newFake(t)
	path := filepath.Join(folder(t), "signin.json")
	c := clientOf(f, fileStore(t, path))

	show, asked := browse(t, f, nil)
	var address string
	if err := c.Login(t.Context(), func(a string) { address = a; show(a) }); err != nil {
		t.Fatal(err)
	}
	q := *asked
	for name, want := range map[string]string{
		"client_id": firstClient, "agent_name_hint": "Fingers", "response_type": "code", "code_challenge_method": "S256",
		"scope":    "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct",
		"resource": "https://api.example.com/v1",
	} {
		if q.Get(name) != want {
			t.Errorf("%s is %q, want %q", name, q.Get(name), want)
		}
	}
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Hostname() != "127.0.0.1" || redirect.Path != "/auth/callback" {
		t.Errorf("the redirect is %q", q.Get("redirect_uri"))
	}
	if !strings.HasPrefix(q.Get("ext_agent_host_id"), "urn:uuid:") || len(q.Get("state")) < 43 || len(q.Get("nonce")) < 43 {
		t.Errorf("the host id, state or nonce is too little: %v", q)
	}
	noCanary(t, address)
	exchange := f.tokenRequests()[0]
	if exchange.Get("client_id") != issued || exchange.Get("redirect_uri") != q.Get("redirect_uri") ||
		exchange.Get("resource") != "https://api.example.com/v1" {
		t.Errorf("the exchange is %v", exchange)
	}
	for _, agent := range f.agents {
		if agent != "Fingers/1.2.3" {
			t.Errorf("a request calls the program %q", agent)
		}
	}
	r := stored(t, c)
	if r.ClientID != issued || r.Access != canaryAccess || r.Refresh != canaryRefresh || r.Subject != "person-1" {
		t.Errorf("stored client %q, subject %q", r.ClientID, r.Subject)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file has mode %v, %v", info.Mode(), err)
	}
	if got := string(c.Hide([]byte("a " + canaryAccess + " and " + canaryRefresh))); strings.Contains(got, "canary-") {
		t.Errorf("Hide leaves %q", got)
	}

	show, asked = browse(t, f, nil)
	if err := c.Login(t.Context(), show); err != nil {
		t.Fatal(err)
	}
	if asked.Get("client_id") != issued || asked.Has("agent_name_hint") || asked.Get("ext_agent_host_id") != r.HostID {
		t.Errorf("the second sign-in asks %v", *asked)
	}
}

// TestLoginRefused: a callback or an ID token that is not what was asked for leaves no token.
func TestLoginRefused(t *testing.T) {
	other := newKey(t)
	claim := func(name string, value any) func(*fake) {
		return func(f *fake) { f.claims = func(c object) { c[name] = value } }
	}
	back := func(name, value string) func(url.Values) { return func(q url.Values) { q.Set(name, value) } }
	for _, c := range []struct {
		name     string
		provider func(*fake)
		callback func(url.Values)
		refused  string
	}{
		{"a wrong state", nil, back("state", "another"), "wrong state"},
		{"no state", nil, func(q url.Values) { q.Del("state") }, "wrong state"},
		{"a value twice", nil, func(q url.Values) { q.Add("code", "second") }, "twice"},
		{"not allowed", nil, back("error", "access_denied"), "did not allow"},
		{"no client id is issued", nil, func(q url.Values) { q.Del("client_id") }, "no client id"},
		{"the entry id comes back", nil, back("client_id", firstClient), "no client id"},
		{"a wrong nonce", claim("nonce", "another"), nil, "wrong nonce"},
		{"another issuer", claim("iss", "https://other.example.com"), nil, "another issuer"},
		{"another audience", claim("aud", "oaiapp_other"), nil, "another audience"},
		{"a second audience without azp", claim("aud", []string{issued, "x"}), nil, "another audience"},
		{"ended", claim("exp", time.Now().Add(-time.Hour).Unix()), nil, "has ended"},
		{"no subject", claim("sub", ""), nil, "no subject"},
		{"another key", func(f *fake) { f.signer = other }, nil, "no published key"},
		{"the code is not taken", func(f *fake) { f.tokenStatus, f.tokenCode = 400, "invalid_grant" }, nil, "not exchanged"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			if c.provider != nil {
				c.provider(f)
			}
			client := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
			show, _ := browse(t, f, c.callback)
			err := client.Login(t.Context(), show)
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Fatalf("the error is %v, want one with %q", err, c.refused)
			}
			noCanary(t, err.Error())
			if r := stored(t, client); r.Access != "" || r.Refresh != "" {
				t.Error("a token was stored")
			}
		})
	}
}

// TestCallback: a request for another host or path is no callback, and only the first callback counts.
func TestCallback(t *testing.T) {
	f := newFake(t)
	c := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
	var statuses []int
	err := c.Login(t.Context(), func(address string) {
		u, _ := url.Parse(address)
		q := u.Query()
		f.mu.Lock()
		f.nonce, f.challenge = q.Get("nonce"), q.Get("code_challenge")
		f.mu.Unlock()
		redirect := q.Get("redirect_uri")
		full := redirect + "?" + url.Values{"code": {"c"}, "client_id": {issued}, "state": {q.Get("state")}}.Encode()
		statuses = append(statuses,
			get(t, full, "evil.example.com"),
			get(t, strings.Replace(full, "/auth/callback", "/other", 1), ""),
			get(t, full, ""),
			get(t, full, ""))
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{403, 404, 200, 400}; !slices.Equal(statuses, want) {
		t.Errorf("the answers are %v, want %v", statuses, want)
	}
}

// TestNoPlanScope: without the use of the plan no token is kept, and the one that came is ended.
func TestNoPlanScope(t *testing.T) {
	f := newFake(t)
	f.scope = "openid offline_access"
	c := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
	show, _ := browse(t, f, nil)
	err := c.Login(t.Context(), show)
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("the error is %v", err)
	}
	if r := stored(t, c); r.Refresh != "" || r.ClientID != issued {
		t.Error("the record does not hold the registration alone")
	}
	if len(f.revoked) != 1 || f.revoked[0].Get("token") != canaryRefresh {
		t.Errorf("revoked %d tokens", len(f.revoked))
	}
}

// old stores a sign-in whose access token has ended.
func old(t *testing.T, c *Client, client string) {
	t.Helper()
	err := c.save(record{
		HostID: "urn:uuid:1", ClientID: client, Access: canaryAccess, Refresh: canaryRefresh, Expires: time.Now().Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
}

// broken is a store that cannot be written for a while.
type broken struct {
	Store
	fail bool
}

func (b *broken) Save(data []byte) error {
	if b.fail {
		return errors.New("the disk is full")
	}
	return b.Store.Save(data)
}

// TestRenew: one writer renews, the rotated token is stored before it is used, and one that cannot be stored is not lost.
func TestRenew(t *testing.T) {
	t.Run("once for two programs", func(t *testing.T) {
		f := newFake(t)
		path := filepath.Join(folder(t), "signin.json")
		first, second := clientOf(f, fileStore(t, path)), clientOf(f, fileStore(t, path))
		old(t, first, issued)
		var wg sync.WaitGroup
		for _, c := range []*Client{first, second, first, second} {
			wg.Go(func() {
				h := http.Header{}
				if err := c.Authorize(h); err != nil || h.Get("Authorization") != "Bearer "+canaryAccess+"i" {
					t.Errorf("no renewed token: %v", err)
				}
			})
		}
		wg.Wait()
		if got := f.tokenRequests(); len(got) != 1 || got[0].Get("refresh_token") != canaryRefresh || got[0].Get("client_id") != issued {
			t.Errorf("%d renewals", len(got))
		}
		if r := stored(t, first); r.Refresh != canaryRefresh+"i" {
			t.Error("the rotated token is not stored")
		}
	})
	t.Run("the store fails", func(t *testing.T) {
		f := newFake(t)
		store := &broken{Store: fileStore(t, filepath.Join(folder(t), "signin.json"))}
		c := clientOf(f, store)
		old(t, c, issued)
		store.fail = true
		for range 2 {
			if err := c.Authorize(http.Header{}); err == nil || !strings.Contains(err.Error(), "cannot be stored") {
				t.Fatalf("a token that is not stored is used: %v", err)
			}
		}
		store.fail = false
		h := http.Header{}
		if err := c.Authorize(h); err != nil || h.Get("Authorization") != "Bearer "+canaryAccess+"i" {
			t.Fatalf("after the store works: %v", err)
		}
		if r := stored(t, c); r.Refresh != canaryRefresh+"i" || len(f.tokenRequests()) != 1 {
			t.Errorf("%d renewals", len(f.tokenRequests()))
		}
	})
	t.Run("a final error", func(t *testing.T) {
		f := newFake(t)
		f.tokenStatus, f.tokenCode = 400, "invalid_grant"
		c := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
		old(t, c, issued)
		for range 2 {
			err := c.Authorize(http.Header{})
			if !errors.Is(err, ErrSignInAgain) {
				t.Fatalf("the error is %v", err)
			}
			noCanary(t, err.Error())
		}
		if r := stored(t, c); r.Refresh != "" || r.Access != "" || len(f.tokenRequests()) != 1 {
			t.Error("the ended tokens stay, or are tried again")
		}
	})
	t.Run("the provider is down", func(t *testing.T) {
		f := newFake(t)
		f.tokenStatus, f.tokenCode = 500, "server_error"
		c := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
		old(t, c, issued)
		err := c.Authorize(http.Header{})
		if _, down := errors.AsType[port.ErrProviderDown](err); !down {
			t.Fatalf("the error is %v", err)
		}
		noCanary(t, err.Error())
		if r := stored(t, c); r.Refresh != canaryRefresh {
			t.Error("the token is gone")
		}
	})
}

// TestNoClient: without an issued client id no request leaves.
func TestNoClient(t *testing.T) {
	f := newFake(t)
	c := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
	old(t, c, "")
	if err := c.Authorize(http.Header{}); !errors.Is(err, ErrNoClient) {
		t.Errorf("Authorize: %v", err)
	}
	if err := c.revoke(t.Context(), "", canaryRefresh); !errors.Is(err, ErrNoClient) {
		t.Errorf("revoke: %v", err)
	}
	if unconfirmed, err := c.Logout(t.Context(), false); err != nil || !unconfirmed {
		t.Errorf("Logout: %v, %v", unconfirmed, err)
	}
	if len(f.agents) != 0 {
		t.Errorf("%d requests left", len(f.agents))
	}
}

// TestLogout: the refresh token is revoked and removed; a provider that does not confirm is tried again and told.
func TestLogout(t *testing.T) {
	for _, c := range []struct {
		name        string
		status      int
		forget      bool
		requests    int
		unconfirmed bool
	}{
		{"confirmed", 0, false, 1, false},
		{"forget", 0, true, 1, false},
		{"the provider fails", 503, false, 3, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.revokeStatus = c.status
			client := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
			old(t, client, issued)
			unconfirmed, err := client.Logout(t.Context(), c.forget)
			if err != nil || unconfirmed != c.unconfirmed || len(f.revoked) != c.requests {
				t.Fatalf("unconfirmed %v, %d requests, %v", unconfirmed, len(f.revoked), err)
			}
			if q := f.revoked[0]; q.Get("token") != canaryRefresh || q.Get("token_type_hint") != "refresh_token" {
				t.Error("not the refresh token")
			}
			r := stored(t, client)
			if r.Access != "" || r.Refresh != "" || r.HostID == "" || (r.ClientID == "") != c.forget {
				t.Errorf("left: client %q, host %q", r.ClientID, r.HostID)
			}
		})
	}
}

// TestRefused: the codes of the provider become words for the person, and nothing else of the answer is shown.
func TestRefused(t *testing.T) {
	f := newFake(t)
	c := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
	body := func(code string) []byte {
		return []byte(`{"error":{"code":"` + code + `","message":"` + canaryAccess + `"}}`)
	}
	for _, k := range []struct {
		status     int
		code, want string
		down       bool
	}{
		{429, "subscription_sharing_usage_limit_exceeded", usagePage, false},
		{503, "subscription_sharing_usage_unavailable", "cannot check your plan", true},
		{403, "subscription_sharing_user_not_eligible", "cannot be used here", false},
		{400, "subscription_sharing_unsupported_capability", "fault of Fingers", false},
		{403, "chatpass_v2_scope_not_authorized", "fault of Fingers", false},
		{403, "", "refused the request", false},
	} {
		err := c.Refused(k.status, http.Header{}, body(k.code))
		if err == nil || !strings.Contains(err.Error(), k.want) {
			t.Errorf("%d %s: %v", k.status, k.code, err)
			continue
		}
		if _, down := errors.AsType[port.ErrProviderDown](err); down != k.down {
			t.Errorf("%d %s: down is %v", k.status, k.code, down)
		}
		noCanary(t, err.Error())
	}
	if err := c.Refused(400, http.Header{}, body("context_length_exceeded")); err != nil {
		t.Errorf("another code is not left to the usual handling: %v", err)
	}
}

// TestRefusedToken: a refused access token is renewed once, also when several requests were refused with it; a refusal of
// the new one is final.
func TestRefusedToken(t *testing.T) {
	f := newFake(t)
	c := clientOf(f, fileStore(t, filepath.Join(folder(t), "signin.json")))
	err := c.save(record{
		HostID: "urn:uuid:1", ClientID: issued, Access: canaryAccess, Refresh: canaryRefresh, Expires: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	sent := func() http.Header {
		h := http.Header{}
		if err := c.Authorize(h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	first, second := sent(), sent()
	answer := []byte(`{"error":{"code":"subscription_sharing_invalid_user"}}`)
	for i, h := range []http.Header{first, second} {
		err = c.Refused(401, h, answer)
		if _, down := errors.AsType[port.ErrProviderDown](err); !down || len(f.tokenRequests()) != 1 {
			t.Fatalf("refusal %d of the old token: %v", i+1, err)
		}
	}
	err = c.Refused(401, sent(), answer)
	if _, bad := errors.AsType[port.ErrBadRequest](err); !bad || len(f.tokenRequests()) != 1 {
		t.Errorf("the refusal of the new token: %v", err)
	}
}

// TestHideReadsTheFileAgain: a token that another program renewed is hidden too.
func TestHideReadsTheFileAgain(t *testing.T) {
	path := filepath.Join(folder(t), "signin.json")
	mine, other := New(fileStore(t, path), "1"), New(fileStore(t, path), "1")
	for _, token := range []string{canaryAccess, canaryAccess + "-renewed-elsewhere"} {
		if err := other.save(record{HostID: "urn:uuid:1", Access: token}); err != nil {
			t.Fatal(err)
		}
		if got := string(mine.Hide([]byte("x " + token + " y"))); got != "x [a key was here] y" {
			t.Errorf("Hide gives %q", got)
		}
	}
}

// TestFileStoreIgnoringCase: on a disk that ignores case the work folder has more than one name.
func TestFileStoreIgnoringCase(t *testing.T) {
	dir := folder(t)
	work, other := filepath.Join(dir, "Proj"), filepath.Join(dir, "proj")
	for _, d := range []string{work, other} { // two folders on the disk of CI, one for the comparison below
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	defer func(old func(a, b fs.FileInfo) bool) { sameFile = old }(sameFile)
	sameFile = func(a, b fs.FileInfo) bool { return strings.EqualFold(a.Name(), b.Name()) }
	for _, path := range []string{filepath.Join(other, "signin.json"), filepath.Join(other, "a", "signin.json")} {
		if _, err := NewFileStore(path, work); err == nil {
			t.Errorf("%s is taken", path)
		}
	}
	if _, err := NewFileStore(filepath.Join(dir, "signin.json"), work); err != nil {
		t.Errorf("a file beside the work folder: %v", err)
	}
}

// TestKeychainEnvironment: a keychain program gets the few variables that it needs and no other.
func TestKeychainEnvironment(t *testing.T) {
	t.Setenv("FINGERS_CANARY", canaryAccess)
	t.Setenv("HOME", "/home/person")
	out, code, _, err := runCommand(nil, "/usr/bin/env")
	if err != nil || code != 0 || !strings.Contains(string(out), "HOME=/home/person\n") {
		t.Fatalf("env: %d, %v", code, err)
	}
	for line := range strings.Lines(string(out)) {
		if name, _, _ := strings.Cut(line, "="); !slices.Contains(keychainVariables, name) {
			t.Errorf("the helper gets the variable %s", name)
		}
	}
}

// TestKeychainLeftovers: parts of a write that failed are removed, and an entry that cannot be deleted does not fail a
// write but is told at the sign-out.
func TestKeychainLeftovers(t *testing.T) {
	for name, entries := range map[string]func(commandRun) items{
		"mac":   func(run commandRun) items { return mac{run, "security"} },
		"linux": func(run commandRun) items { return secretService{run, "secret-tool"} },
	} {
		t.Run(name, func(t *testing.T) {
			ring := &keyring{items: map[string]string{}}
			store := &keychain{items: entries(ring.run), lock: filepath.Join(folder(t), "lock")}
			long := []byte(strings.Repeat(canaryRefresh, 200))
			ring.room = 2
			if err := store.Save(long); err == nil {
				t.Fatal("a write without room succeeds")
			}
			if len(ring.items) != 0 {
				t.Errorf("%d parts of the failed write stay", len(ring.items))
			}
			ring.room = 0
			if err := store.Save(long); err != nil {
				t.Fatal(err)
			}
			ring.stuck = true
			if err := store.Save([]byte("{}")); err != nil {
				t.Fatalf("an entry that stays fails the write: %v", err)
			}
			_, err := New(store, "1").Logout(t.Context(), false)
			if err == nil || !strings.Contains(err.Error(), "could be deleted") {
				t.Errorf("Logout: %v", err)
			}
		})
	}
}

// TestFileStore: the file is never inside the work folder, never reached through a link and never open to others.
func TestFileStore(t *testing.T) {
	work, out := folder(t), folder(t)
	write := func(path string, mode os.FileMode) string {
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	plain := write(filepath.Join(out, "plain"), 0o600)
	link(os.Symlink(plain, filepath.Join(out, "link")))
	link(os.Symlink(out, filepath.Join(work, "folder-out")))
	link(os.Symlink(work, filepath.Join(out, "folder-in")))
	link(os.Link(write(filepath.Join(out, "two"), 0o600), filepath.Join(out, "two-again")))
	shared := filepath.Join(out, "shared")
	link(os.Mkdir(shared, 0o700))
	link(os.Chmod(shared, 0o777))
	for name, path := range map[string]string{
		"inside the work folder":    filepath.Join(work, "signin.json"),
		"deep inside":               filepath.Join(work, "a", "b"),
		"a link":                    filepath.Join(out, "link"),
		"a folder that is a link":   filepath.Join(out, "folder-in", "signin.json"),
		"a link in the work folder": filepath.Join(work, "folder-out", "signin.json"),
		"a second name":             filepath.Join(out, "two"),
		"others can read":           write(filepath.Join(out, "open"), 0o644),
		"others can write there":    filepath.Join(shared, "signin.json"),
	} {
		if _, err := NewFileStore(path, work); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	s, err := NewFileStore(plain, work)
	if err != nil {
		t.Fatal(err)
	}
	// A link that comes after the start is refused at the use.
	link(os.Remove(plain))
	link(os.Symlink(filepath.Join(work, "target"), plain))
	if err := s.Save([]byte(canaryRefresh)); err == nil {
		t.Error("a later link is followed by Save")
	}
	if _, err := s.Load(); err == nil {
		t.Error("a later link is followed by Load")
	}
}

// keyring plays the programs security and secret-tool.
type keyring struct {
	items map[string]string
	args  []string
	fail  bool
	room  int  // above 0: no more than that many entries are taken
	stuck bool // no entry can be deleted
}

func (k *keyring) run(stdin []byte, _ string, args ...string) ([]byte, int, string, error) {
	k.args = append(k.args, strings.Join(args, " "))
	if k.fail {
		return nil, 2, "no service", nil
	}
	account := func(name string) string { return args[slices.Index(args, name)+1] }
	full := k.room > 0 && len(k.items) >= k.room
	switch {
	case k.stuck && (args[0] == "delete-generic-password" || args[0] == "clear"):
		return nil, 2, "refused", nil
	case full && (args[0] == "-i" || args[0] == "store"):
		return nil, 2, "no room", nil
	}
	switch args[0] {
	case "-i":
		f := strings.Fields(string(stdin))
		k.items[f[slices.Index(f, "-a")+1]] = f[slices.Index(f, "-w")+1]
	case "find-generic-password":
		v, ok := k.items[account("-a")]
		if !ok {
			return nil, 44, "", nil
		}
		return []byte(v + "\n"), 0, "", nil
	case "delete-generic-password":
		delete(k.items, account("-a"))
	case "store":
		k.items[account("account")] = string(stdin)
	case "lookup":
		v, ok := k.items[account("account")]
		if !ok {
			return nil, 1, "", nil
		}
		return []byte(v), 0, "", nil
	case "clear":
		delete(k.items, account("account"))
	}
	return nil, 0, "", nil
}

// TestKeychain: a record goes through the keychain in parts, never in the arguments of a command, and a keychain that
// does not work names the file as the choice.
func TestKeychain(t *testing.T) {
	for name, entries := range map[string]func(commandRun) items{
		"mac":   func(run commandRun) items { return mac{run, "security"} },
		"linux": func(run commandRun) items { return secretService{run, "secret-tool"} },
	} {
		t.Run(name, func(t *testing.T) {
			ring := &keyring{items: map[string]string{}}
			store := &keychain{items: entries(ring.run), lock: filepath.Join(folder(t), "lock")}
			if data, err := store.Load(); err != nil || data != nil {
				t.Fatalf("an empty keychain gives %q, %v", data, err)
			}
			long := []byte(strings.Repeat(canaryRefresh, 200))
			for _, data := range [][]byte{long, []byte(canaryAccess)} {
				if err := store.Save(data); err != nil {
					t.Fatal(err)
				}
				got, err := store.Load()
				if err != nil || string(got) != string(data) {
					t.Fatalf("read %d bytes, %v", len(got), err)
				}
			}
			if len(ring.items) != 2 {
				t.Errorf("%d items stay, want the head and one part", len(ring.items))
			}
			secret := base64.StdEncoding.EncodeToString([]byte(canaryAccess))
			for _, args := range ring.args {
				if strings.Contains(args, secret) || strings.Contains(args, "canary-") {
					t.Errorf("a token is in the arguments %q", args)
				}
			}
			c := New(store, "1")
			if got := string(c.Hide([]byte("x " + secret))); strings.Contains(got, secret) {
				t.Error("what the keychain holds is not hidden")
			}
			// This record leaves a last part of four characters; hiding those would alter ordinary text.
			if err := store.Save([]byte(strings.Repeat("a", chunk/4*3) + `"}}`)); err != nil || string(c.Hide([]byte("x In19"))) != "x In19" {
				t.Errorf("a short last part is hidden from ordinary text (%v)", err)
			}
			ring.fail = true
			if _, err := store.Load(); err == nil || !strings.Contains(err.Error(), "-credentials-file") {
				t.Errorf("a keychain that does not work: %v", err)
			}
			if err := store.Save(long); err == nil || !strings.Contains(err.Error(), "-credentials-file") {
				t.Errorf("a keychain that cannot be written: %v", err)
			}
		})
	}
}
