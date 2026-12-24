// Command fingers-sim runs the scenarios of the simulator over many seeds, and replays one seed with its trace.
//
//	fingers-sim -list
//	fingers-sim -scenario <name> [-seeds 2000] [-first 1] [-workers 0]
//	fingers-sim -scenario <name> -seed <n> [-trace 200]
//
// docs/architecture/failure-model.md explains the scenarios and the output.
package main

import (
	"os"

	"github.com/veyraco/fingers/sim/kernel"
	engine "github.com/veyraco/fingers/sim/scenarios"
)

func main() { os.Exit(kernel.Main(os.Args[1:], os.Stdout, scenarios()...)) }

// scenarios returns every scenario of the command: the two of the kernel, and those of the whole engine. The second one has a
// planted bug: it shows what a failure looks like.
func scenarios() []kernel.Scenario {
	return append([]kernel.Scenario{kernel.ToyLease(false), kernel.ToyLease(true)}, engine.All()...)
}
