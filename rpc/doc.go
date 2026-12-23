// Package rpc speaks managed RPC v1, the protocol by which a program runs an agent of Fingers: JSON records, one on a
// line, commands in and answers and events out (D4). Serve reads and checks the commands, keeps the limits, asks for
// approvals and carries the questions to the memory and the spans to the caller. The agent itself is a Session, which
// the Host makes; this package never calls a model and never runs a tool.
//
// What always holds:
//
//   - Every command gets one answer, in the order of the commands. Only a command that finds the queue full is
//     answered at once, and an abort finds a place in it also then. A message is answered before the first event that
//     follows from it.
//   - Every other record has a number, and the numbers rise by one without a gap.
//   - A record is read strictly. A member that the protocol does not know is an error, never ignored: a caller that
//     misspells a limit must not believe that it has one.
//   - No tool call runs before Link.Check allowed it: its paths first, then the approval, then the paths again.
//   - Once a limit was reached, no command makes a model work any more, in this run and in every later one of the
//     process, and nobody is asked for an approval.
//   - The secrets of the caller appear in no record, no log line, no error and no checkpoint, also when a stream cuts
//     them into pieces.
//   - The memory of another run reaches no session: it is taken out of every checkpoint that is imported.
//   - Files are written below the folder for checkpoints and nowhere else.
//   - The package never ends the process and never reads its environment.
package rpc
