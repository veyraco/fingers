module github.com/veyraco/fingers

go 1.27.0

require (
	connectrpc.com/connect v1.21.1
	github.com/veyraco/fingers/dialect v0.3.0
	google.golang.org/protobuf v1.36.12
)

// The request families are a module of their own, so that other programs can import them
// alone (FP2). The engine always builds against the folder beside it.
replace github.com/veyraco/fingers/dialect => ./dialect
