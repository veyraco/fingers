package external

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// PROOF: throwaway.
func TestProof(t *testing.T) {
	for how, tests := range map[string]map[string]func(*testing.T){
		"mute":   {"broken": TestBrokenWorkersFail, "cannot": TestSubjectThatCannotFail},
		"wrong":  {"good": TestGoodWorkerPasses, "real": TestGoodWorkerPassesOnRealTasks},
		"stay":   {"cancelled": TestCancelledKitLeavesNoLoop},
		"lax":    {"unusable": TestUnusableSubject, "skipped": TestWhatDoesNotApplyIsSkipped},
		"strict": {"others": TestOtherGoodWorkersPass},
	} {
		for name, test := range tests {
			t.Run(how+"/"+name, func(t *testing.T) {
				proof = how
				defer func() { proof = "" }()
				test(t)
			})
		}
	}
}

func TestProofWhichChecksFire(t *testing.T) {
	TestUnusableSubject(t)
	TestSubjectThatCannotFail(t)
	TestBrokenWorkersFail(t)
	for _, file := range []string{"engine.go", "cases.go"} {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(text), "\n") {
			at := fmt.Sprintf("%s:%d", file, i+1)
			if (strings.Contains(line, "r.wrong(") || strings.Contains(line, "p.Wrong(")) && !fired[at] {
				t.Logf("NEVER FIRED %s %s", at, strings.TrimSpace(line))
			}
		}
	}
	t.Error("PROOF: see the list above")
}
