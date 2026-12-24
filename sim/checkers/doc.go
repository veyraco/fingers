// Package checkers holds what must be true after every schedule of the simulator (FG30, FG33, FG59): the four invariants of
// docs/architecture/failure-model.md, that an order is closed once, and that saved files reach the next sandbox.
//
// A checker never asks the engine what it did. It reads the run store, the journals, the owner that counts the changes and the
// sandbox broker, and what a recorder in front of one of them wrote down: the engine can be wrong about itself, and its stores
// are what the platform and the next holder see.
package checkers
