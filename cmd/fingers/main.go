// Command fingers runs an agent on this machine: one task (run), a conversation (chat), or as the agent of another program
// that leads it over two pipes (rpc -managed, the package rpc). It also shows session files and writes them anew.
//
// Everything of a run is in the memory of the program. What stays is the session file, when the person asked for one.
//
// The rules:
//
//   - A token of a sign-in (fingers login) is kept in the keychain, or in the file that the person names, and nowhere else.
//   - A key is never in the arguments, in a settings file, in a log or in a session file. run and chat read it from the
//     environment, under the name that the settings give. In the managed mode it comes in a command and stays in memory.
//   - A tool call that writes, runs a command or reaches the network waits for a yes. Without somebody who can answer it is
//     refused. -unattended turns that off, and it is only a flag.
//   - Only the settings file that -config names is read. AGENTS.md and SKILL.md are read as text, and nothing in them runs.
//   - The process ends in main and nowhere else.
//
// docs/built/FX-31b.md explains the settings and the parts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// version is set by ci/build.sh.
var version = "0.0.0-dev"

// The exit codes.
const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
	exitLimit  = 3 // run and chat: a limit of the person ended them
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run is the program. The end of ctx ends the active run and then the program, in bounded time.
func run(ctx context.Context, args []string, in io.Reader, out, errs io.Writer) int {
	err := command(ctx, args, in, out, errs)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return exitOK
	}
	// The text can name a folder of the repository or hold a line of a session file, so nothing in it may steer the terminal.
	fmt.Fprintln(errs, "fingers:", plain(err.Error()))
	return exitCode(err)
}

// exitCode is the exit code of a program that err ended.
func exitCode(err error) int {
	if errors.Is(err, errUsage) {
		return exitUsage
	}
	if _, ok := errors.AsType[limitReached](err); ok {
		return exitLimit
	}
	return exitFailed
}

func command(ctx context.Context, args []string, in io.Reader, out, errs io.Writer) error {
	if len(args) == 0 {
		return wrong("name a command")
	}
	name, args := args[0], args[1:]
	switch name {
	case "-h", "-help", "--help", "help":
		_, err := io.WriteString(out, usage)
		return err
	case "version", "-version", "--version":
		_, err := fmt.Fprintln(out, "fingers", version)
		return err
	case "session":
		if len(args) == 0 || args[0] != "show" && args[0] != "export" {
			return wrong("session takes show or export")
		}
		name, args = name+" "+args[0], args[1:]
	case "login", "status", "logout":
		return signInCommand(ctx, onThisMachine.signIn, name, args, out, errs)
	case "run", "chat", "rpc":
	default:
		return wrong("there is no command %q", name)
	}
	cfg, err := readConfig(name, args, errs)
	if err != nil {
		return err
	}
	switch name {
	case "session show":
		return showSession(cfg.rest[0], out)
	case "session export":
		return exportSession(cfg.rest[0], cfg.out, out)
	case "rpc":
		return serveManaged(ctx, cfg, in, out, errs)
	case "chat":
		return chat(ctx, cfg, in, out, errs)
	}
	return runTask(ctx, cfg, in, out, errs)
}
