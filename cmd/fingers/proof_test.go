package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
)

// PROOF: the tests run once as they are, and then those of FX-75 once for each broken rule, each time in a process of its own.
func TestMain(m *testing.M) {
	if n, err := strconv.Atoi(os.Getenv("PROOF")); err == nil {
		proof.Store(int32(n))
		os.Exit(m.Run())
	}
	fmt.Println("PROOF 0: nothing broken, exit code", m.Run())
	for i := 1; i <= 6; i++ {
		c := exec.Command(os.Args[0], "-test.timeout=60s",
			"-test.run=^(TestSummaryIsCounted|TestLimitBySummary|TestLimitAfterRefusedAnswer|TestAbortedAnswerIsCounted|TestUseHasThePriceOfItsJob|TestBrokenSummaryIsCounted)$")
		c.Env = append(os.Environ(), "PROOF="+strconv.Itoa(i))
		out, err := c.CombinedOutput()
		fmt.Printf("PROOF %d begins\n%s\nPROOF %d ends: %v\n", i, out, i, err)
	}
	os.Exit(1)
}
