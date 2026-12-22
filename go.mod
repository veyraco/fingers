module github.com/veyraco/fingers

go 1.27.0

require github.com/veyraco/fingers/dialect v0.0.0

// The request families are a module of their own, so that other programs can import them
// alone (FP2). The engine always builds against the folder beside it.
replace github.com/veyraco/fingers/dialect => ./dialect
