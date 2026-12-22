package dialect_test

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
)

// errorText is one text of the table conformance/dialect/errors.json with its recorded class.
type errorText struct{ Text, Provider, Class string }

// errorTexts reads the table. This file is the only reader of it in the module (GR662).
func errorTexts(t *testing.T) []errorText {
	t.Helper()
	raw, err := os.ReadFile("../conformance/dialect/errors.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct{ Texts []errorText }
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Texts) < 100 {
		t.Fatalf("the table has only %d texts", len(table.Texts))
	}
	return table.Texts
}

func TestClassifyEqualsTheTable(t *testing.T) {
	classes := map[string]dialect.Fault{
		"overflow": dialect.FaultTooLong, "retry": dialect.FaultRetry, "final": dialect.FaultFinal,
	}
	for _, e := range errorTexts(t) {
		want, ok := classes[e.Class]
		if !ok {
			t.Fatalf("the table has a class %q", e.Class)
		}
		if e.Provider == "cerebras" && strings.HasPrefix(e.Text, "400 ") {
			// DV-32: the legacy code knows by the provider's name that this empty answer means a long conversation. The
			// engine has no such branch: without a text the error is final.
			want = dialect.FaultFinal
		}
		if got := dialect.Classify(e.Text); got != want {
			t.Errorf("%q is %d, want %d", e.Text, got, want)
		}
	}
}

// TestAnUnexpectedFaultInsideAStream sends every text of the table as an "api_error" of the family anthropic_messages.
// The type means that the provider failed, so the error is one to repeat, with two exceptions that win (DV-37). The
// recorded class of a text is not the measure here: a status in front of the text is not at the start of an event.
func TestAnUnexpectedFaultInsideAStream(t *testing.T) {
	accountLimits := []string{
		"429 quota exceeded",
		`OpenAI API error (429): {"code":"subscription_sharing_usage_limit_exceeded","message":"Usage limit reached."}`,
		"insufficient_quota",
		"Monthly usage limit reached",
		"Your available balance is too low",
		"429 out of budget",
		"Please check your plan and billing details.",
	}
	seen := map[dialect.Fault]int{}
	for _, e := range errorTexts(t) {
		event := `{"type":"error","error":{"type":"api_error","message":` + string(dialect.AppendJSONString(nil, e.Text)) + `}}`
		reader := anthropic.Family{}.NewReader(dialect.ModelRecord{Family: dialect.AnthropicMessages})
		err := reader.Feed([]byte("event: error\ndata: "+event+"\n\n"), func(dialect.Event) {})
		var got *dialect.StreamError
		if !errors.As(err, &got) {
			t.Fatalf("%q gives the error %v", e.Text, err)
		}

		want := dialect.FaultRetry
		if slices.Contains(accountLimits, e.Text) {
			want = dialect.FaultFinal
		} else if dialect.Classify(event) == dialect.FaultTooLong {
			want = dialect.FaultTooLong
		}
		if got.Fault != want || got.Detail != "api_error" {
			t.Errorf("%q is %d with the detail %q, want %d", e.Text, got.Fault, got.Detail, want)
		}
		seen[got.Fault]++
	}
	if seen[dialect.FaultTooLong] != 30 || seen[dialect.FaultFinal] != len(accountLimits) {
		t.Errorf("%d texts are too long and %d are final, want 30 and %d",
			seen[dialect.FaultTooLong], seen[dialect.FaultFinal], len(accountLimits))
	}
}
