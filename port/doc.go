// Package port holds what the engine needs from its host, as Go interfaces, together
// with every type that crosses them (GR58).
//
// The engine is written against these interfaces and imports no implementation. Package
// fake implements each of them in memory, package local for the command line, and a
// platform that runs the engine brings its own (CONTRIBUTING.md, dependency rule).
//
// One file holds one interface and its types. The exported names of this package are
// a contract and change only through a proposal in docs/notes/.
//
// Sources: decisions FG2, FG8, FG12, FG17, FG23 and FG53; boards 11, 125 and 126.
package port
