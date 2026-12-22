// Command fingers-dev will be the engine on in-memory stores and local tools, for
// trying it on one machine. It is never a production build. Today it prints its version.
package main

import "fmt"

// version is set by ci/build.sh.
var version = "dev"

func main() {
	fmt.Println("fingers-dev", version)
}
