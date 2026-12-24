// Command fingers-dev is one engine copy on one machine, for trying the engine (FG1). It is never a production build: its run
// store and its journal are in memory and end with the process, it takes no other store, and it listens on this machine only.
//
//	fingers-dev -trial                                     a scripted job with fake ports, to its end; exit code 0 when it finished
//	fingers-dev [-order <text>]                            the same copy as a service, until SIGTERM
//	fingers-dev -config dev.json -order <text> -unattended [-once]
//	                                                       a real model and the tools of this machine (package local)
//
// WARNING: with the tools of this machine every call that the model asks for runs, and nobody is asked. A command runs as the user
// who started the program, with that user's files and the network. Outside Linux it can also read the environment of this program,
// which holds the key of the model. So local ports are refused without the flag -unattended.
//
// The files:
//
//	main.go    the flags, the listeners and the end of the program
//	config.go  the settings, and what is refused
//	copy.go    the wiring of the copy: every hook of the engine, the saver of ee/saving, the sweeper of the journals
//	ports.go   the fake ports and the local ones
//	objects.go how many days an object stays
//
// docs/built/FX-30.md explains the settings.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/server"
	"github.com/veyraco/fingers/shard"
)

// version is set by ci/build.sh.
var version = "dev"

const (
	trialFor   = time.Minute           // the trial has no waits, so this only ends one that hangs
	runLook    = 20 * time.Millisecond // how often the program looks whether its run is over
	headersFor = 5 * time.Second       // how long a caller may take to send its headers
	closeFor   = 5 * time.Second       // how long open requests may take after the copy has ended
	drainFor   = shard.HandOverLimit + 15*time.Second
)

// The exit codes.
const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run is the program. The end of ctx is the planned end of the copy.
func run(ctx context.Context, args []string, out, errs io.Writer) int {
	cfg, err := readConfig(args, errs)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case err != nil:
		fmt.Fprintln(errs, "fingers-dev:", err)
		return exitUsage
	case cfg.version:
		fmt.Fprintln(out, "fingers-dev", version)
		return exitOK
	}
	if err := play(ctx, cfg, out, slog.New(slog.NewTextHandler(errs, nil))); err != nil {
		fmt.Fprintln(errs, "fingers-dev:", err)
		return exitFailed
	}
	return exitOK
}

// play wires a copy and plays it to its end.
func play(ctx context.Context, cfg config, out io.Writer, log *slog.Logger) error {
	c, err := newCopy(ctx, cfg, log)
	if err != nil {
		return err
	}
	return c.play(ctx, cfg, out, log)
}

// play starts the copy, waits for the end of its run or of ctx, and gives the shards away. What the ports started, such as the
// tool host, ends last: until the shards are gone a turn may need it.
func (c *devCopy) play(ctx context.Context, cfg config, out io.Writer, log *slog.Logger) (err error) {
	defer func() { err = errors.Join(err, c.close()) }()
	stopServing := func() error { return nil }
	if !cfg.trial { // the trial needs no port, so it runs anywhere
		if stopServing, err = serve(cfg, c.server, log); err != nil {
			return err
		}
	}
	if err := c.server.Start(ctx); err != nil {
		return errors.Join(err, stopServing())
	}
	log.Info("started", "copy", c.id, "run", c.ref.Run, "ports", cfg.Ports, "saver", cfg.Saver, "version", version)

	waitCtx, cancel := ctx, context.CancelFunc(func() {})
	if cfg.trial {
		waitCtx, cancel = context.WithTimeout(ctx, trialFor)
	}
	result := c.wait(waitCtx, out)
	cancel()
	if !cfg.once && !cfg.trial {
		if result != nil && ctx.Err() == nil {
			log.Warn("the run is over", "why", result)
		}
		<-ctx.Done()
		result = nil
	}

	// The end of ctx began this end, so the end itself has a time of its own.
	end, cancelEnd := context.WithTimeout(context.WithoutCancel(ctx), drainFor)
	defer cancelEnd()
	return errors.Join(result, c.close(), c.server.Drain(end), stopServing())
}

// wait returns when the run of the program has ended, and an error when it did not finish its work or waits for somebody: who
// it waits for is not here.
func (c *devCopy) wait(ctx context.Context, out io.Writer) error {
	for {
		row, ok := c.platform.Run(c.ref.Org, c.ref.Run)
		if !ok {
			return errors.New("the run store does not know the run")
		}
		switch row.State {
		case core.RunEnded:
			stats := c.engine.Stats()
			fmt.Fprintf(out, "run %s ended: %s, %d turns, %d model steps tried again\n", row.ID, row.Outcome, stats.Turns, stats.ModelRetries)
			if stats.Panics > 0 {
				return fmt.Errorf("%d panics", stats.Panics)
			}
			if row.Outcome != core.OutcomeFinished {
				return fmt.Errorf("the run ended without its work: %s", row.Outcome)
			}
			return nil
		case core.RunParked:
			fmt.Fprintf(out, "run %s waits: %s\n", row.ID, row.ParkReason)
			return fmt.Errorf("the run waits: %s", row.ParkReason)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the run did not end: %w", ctx.Err())
		case <-time.After(runLook):
		}
	}
}

// serve opens the two ports: one for the service, one for the health checks. The function that it returns closes them.
func serve(cfg config, s *server.Server, log *slog.Logger) (func() error, error) {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true) // the callers are on this machine
	var open []*http.Server
	stop := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), closeFor)
		defer cancel()
		var errs []error
		for _, srv := range open {
			errs = append(errs, srv.Shutdown(ctx))
		}
		return errors.Join(errs...)
	}
	for _, door := range [...]struct {
		name, address string
		handler       http.Handler
	}{
		{"service", cfg.Listen, s.Handler(byOperation)}, {"health", cfg.Health, s.Health()},
	} {
		listener, err := net.Listen("tcp", door.address)
		if err != nil {
			return nil, errors.Join(err, stop())
		}
		// There is no limit on writing: a tool call of an external loop answers when the tool is done.
		srv := &http.Server{Handler: onlyThisMachine(door.handler), ReadHeaderTimeout: headersFor, Protocols: protocols}
		open = append(open, srv)
		go func() {
			if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				log.Error("a port is closed", "port", door.name, "err", err)
			}
		}()
		log.Info("listening", "port", door.name, "address", listener.Addr().String())
	}
	return stop, nil
}

// byOperation gives every caller the role that its operation needs. There is no identity on this machine: whoever reaches the
// port is the person who started the program. It must never stand in a program that other machines reach.
func byOperation(r *http.Request) (server.Role, error) { return server.RoleOf(r.URL.Path), nil }

// onlyThisMachine refuses a request whose Host is not this machine. A page in a browser could otherwise reach the port through
// a name of its own that it points at 127.0.0.1.
func onlyThisMachine(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if !loopback(host) {
			http.Error(w, "this port serves its own machine only", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
