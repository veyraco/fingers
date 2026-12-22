// Package local is what the command line and the trial server put behind the ports of the engine
// on one machine: the provider itself in place of a gateway, the tool host as a child process, and
// stores in memory with one session file.
//
// Only cmd/fingers and cmd/fingers-dev import it (CONTRIBUTING.md, Dependencies). Nothing here
// serves more than one organization, and nothing here is for a server that several engine copies
// share.
//
// The invariants of the package:
//
//   - The key of a provider is read from the environment for each call and kept nowhere. It is in
//     no error, in no log and not in the environment of the tool host.
//   - The address a key is sent to comes from the Connection the program made, never from a request,
//     a tool or a session file, and no redirect is followed.
//   - A model step is sent once. Only the engine repeats one.
//   - A changing tool call runs once per tool key, for as long as the tool host lives. When the host
//     is gone in the middle of a call, the answer is "unknown" and never a guess.
//   - The session file holds complete lines only, and what stands in it is what session.FromJournal
//     makes of the journal.
package local
