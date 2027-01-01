module github.com/veyraco/fingers

go 1.27.0

require (
	connectrpc.com/connect v1.21.1
	github.com/veyraco/fingers/dialect v0.10.0
	google.golang.org/protobuf v1.36.12
)

replace github.com/veyraco/fingers/dialect => ./dialect
