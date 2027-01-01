package main

import (
	"net/http"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/rpc"
)

// TestCredentialHeader: each kind of credential goes in one header for each family, and only in that one.
func TestCredentialHeader(t *testing.T) {
	path := newModelPath(settingsOf(t.TempDir()), rpc.Network{}, true, nil)
	path.door = &terminal{}
	const bearer, apiKey = "Authorization", "X-Api-Key"
	for _, c := range []struct{ kind, family, header string }{
		{"proxy_token", dialect.AnthropicMessages, apiKey},
		{"api_key", dialect.AnthropicMessages, apiKey},
		{"oauth_access_token", dialect.AnthropicMessages, bearer},
		{"proxy_token", dialect.OpenAIChat, bearer},
		{"api_key", dialect.OpenAIChat, bearer},
		{"oauth_access_token", dialect.OpenAIChat, bearer},
		{"proxy_token", openairesponses.Name, bearer},
		{"api_key", openairesponses.Name, bearer},
		{"oauth_access_token", openairesponses.Name, bearer},
	} {
		h := http.Header{}
		if err := path.authorize(h, c.family, &rpc.Credentials{Kind: c.kind, Secret: "not-a-key"}); err != nil {
			t.Fatal(err)
		}
		want := "not-a-key"
		if c.header == bearer {
			want = "Bearer not-a-key"
		}
		if len(h) != 1 || h.Get(c.header) != want {
			t.Errorf("%s with %s sends %v, want only %s", c.kind, c.family, h, c.header)
		}
	}
}
