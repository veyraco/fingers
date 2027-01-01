// Package mcp is the client of the command line for tool servers of the Model Context Protocol, over standard input and
// output or over streamable HTTP. Only cmd/fingers imports it: the engine, its server and the managed mode have none.
//
// It is the small part of the protocol that offering tools needs: initialize, tools/list and tools/call. The client
// declares no capability, so a server gets nothing from the program but an answer to its ping.
//
// The invariants:
//
//   - A server is one that the settings file of the person names. Nothing is looked for and nothing starts by itself, and
//     a settings file in the folder of the work names none (CheckFile).
//   - A started program gets the few variables of local.CommandEnvironment and the ones that its entry names, never a key
//     of a model. It does not work in the folder of the work. It leads a session of its own, which ends with the Servers.
//   - A key is named by the name of its variable. Its value is cut out of everything that a server says, before it is cut
//     to length, and stands in no error and no log. The standard error of a server is thrown away.
//   - Whatever a server says is foreign: names have one form and clashes are refused, descriptions and schemas are bounded,
//     results are bounded and labelled as outside content. What it says about its tools being safe counts for nothing: every
//     call is a change outside, which nobody repeats.
//   - The tools are those of the start. A later change of the list is told to the person and changes nothing.
//   - A server that hangs or dies fails its call and no other thing.
package mcp
