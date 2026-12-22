// Package fake implements every interface of package port in memory, so that the engine can run without a host: in
// tests, under the simulator, in trials and in benchmarks (FP3, FG25, FG32, FG59, RC26, GR124).
//
// Each fake is a value that stands for the other side of a port: a program on another machine, with its own clock
// and its own tasks. Connect(rt) gives one engine copy its end of it. When the simulator kills the copy, the other
// side goes on, as it would in production. NewHost makes one of each, wired together.
//
// Rules that hold for every fake:
//
//   - It is as strict as the contract, or stricter. A request that a real host would refuse is refused with an
//     error that says what is wrong with it. A fake that forgave a mistake would hide it.
//   - Every call has two named points (core.Runtime.Point) on the engine's side: "<port>/<method>" before
//     anything has happened and "<port>/<method>/answer" when it has. A copy that ends at the first left no trace;
//     one that ends at the second does not know what it did. Where the method can return an error and the runtime has
//     PointErr, the point can fail: before means the request was lost, after means the answer was.
//   - What a call changes, it changes in one step between its points. No lock is held at a point or while waiting,
//     so the engine must hold none either when it calls a port.
//   - Time, tasks and random bytes come from core.Runtime alone. A given schedule always gives the same result.
//   - A fake keeps everything until the test ends. It is not a store for a long-running process.
//
// The two models are Scripted, which gives a list of written answers, and Recorded, which replays stored streams.
// Package scenario plays the files of conformance/loop.
package fake
