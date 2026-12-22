// Package core holds the types every other package of the engine shares: ids, the
// tool key and the tool digest, shard arithmetic, the write fence, the state numbers
// every store keeps, and the Clock and Runtime that give time and concurrency.
//
// It does no I/O and imports only the standard library (CONTRIBUTING.md, dependency
// rule). The exported names of this package are a contract: every other job compiles
// against them, and they change only through a proposal in docs/notes/.
//
// Sources: decisions FG29, FG32 and FG33; boards 125, 126 and 130.
package core
