// Package kernel is the deterministic simulator of the engine (FG29, FG30).
//
// A World runs real engine code against a simulated core.Runtime: tasks run one at a
// time, the next task is chosen from a seed, and virtual time moves only when every task
// waits. A scenario can kill a group of tasks (one engine copy), freeze it, run its steady
// clock fast or slow, and delay or fail a named Point. Invariants are checked after every
// step. The same seed always gives the same schedule, so a failure is replayed from its
// seed alone.
//
// The rules a schedule follows, the format of a trace line and the way to write a
// scenario are in docs/architecture/failure-model.md.
//
// The kernel itself uses goroutines and channels (one coroutine per task, one goroutine
// per worker of Explore); it is not code under simulation and the runtime rule of
// CONTRIBUTING.md does not cover it.
package kernel
