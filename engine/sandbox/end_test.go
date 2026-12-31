package sandbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// The tests of how a run stops with a sandbox: the life cycle of engine/lifecycle and the sessions of this package together.

// A run that parked goes on with its files: on another copy, and on the same one after that copy has forgotten it. The model is
// told, and the broker knows what the run has read before anything starts there (FG39, FG51).
func TestParkedRunComesBack(t *testing.T) {
	for name, dies := range map[string]bool{"on another copy": true, "on the same copy, later": false} {
		t.Run(name, func(t *testing.T) {
			inOfficeUntil(t, 5, 30*time.Minute, func(o *office) func() {
				c := o.add("a", 1)
				j := o.place(7200)
				j.says(0, writes("notes", "closes at six"), runs("secret"))
				j.says(0, waits())
				j.says(0, reads("notes"))
				j.says(0)
				o.after(j.is(core.RunParked), time.Second, func() {
					if boxes := j.boxes(); len(boxes) != 1 || !boxes[0].Released {
						t.Errorf("while the run is parked its sandboxes are %+v", boxes)
					}
					if dies {
						o.w.Kill("a")
						o.add("b", 2)
						o.w.Runtime("test").Sleep(time.Minute)
					} else {
						o.w.Runtime("test").Sleep(forgetFor + time.Minute)
						if n := len(c.s.boxes); n != 0 {
							t.Errorf("the copy still knows %d runs", n)
						}
					}
					j.goOn()
				})
				return func() {
					messages := j.finished()
					j.told(messages, "closes at six", 2) // the call that wrote it, and what was read
					j.told(messages, replaced, 1)
					boxes := j.boxes()
					if len(boxes) != 2 || !boxes[1].Ref.Restored || !boxes[1].Private || len(boxes[1].Hosts) != 1 || boxes[1].Hosts[0] != "example.com" {
						t.Errorf("the sandboxes of the run are %+v", boxes)
					}
				}
			})
		})
	}
}

// However an attempt ends, its row names the files, the seconds of the sandbox are noted, and the sandbox is given back once
// (FG39, MT4).
func TestEndNamesTheFiles(t *testing.T) {
	refused := fake.Answer{Refuse: port.ErrBadRequest{Detail: "too many tools"}}
	for name, c := range map[string]struct {
		proof   port.ProofResult
		last    *fake.Answer // in place of an answer without calls
		outcome core.Outcome
	}{
		"finished":            {agrees, nil, core.OutcomeFinished},
		"failed":              {agrees, &refused, core.OutcomeFailed},
		"waits for its proof": {port.ProofResult{State: port.ProofLater, Later: core.ProofOutsideEvent}, nil, core.OutcomeWaitingForProof},
		"proof never found":   {port.ProofResult{State: port.ProofMissing, Points: []string{"the total"}}, nil, core.OutcomeLimit},
	} {
		t.Run(name, func(t *testing.T) {
			inOffice(t, 3, func(o *office) func() {
				check(o.host.Proofs.Set("done", c.proof))
				a := o.add("a", 1)
				j := o.place(7200)
				j.says(0, writes("notes", "closes at six"), runs("slow tidy"))
				if c.last != nil {
					check(o.script.AddFor(j.rc.Run, *c.last))
				}
				for range 3 {
					j.says(0)
				}
				return func() {
					if row := j.row(); row.State != core.RunEnded || row.Outcome != c.outcome {
						t.Errorf("the run is %s with the outcome %s", row.State, row.Outcome)
					}
					if got := j.file("notes"); got != "closes at six" {
						t.Errorf("the files that the row names have %q", got)
					}
					if seconds := j.stretch().SandboxSeconds; seconds < 15 || seconds > 17 {
						t.Errorf("%d seconds of the sandbox are noted", seconds)
					}
					if n := a.did("bind") + a.did("release"); n != 2 {
						t.Errorf("the broker did %q", a.broker.log)
					}
				}
			})
		})
	}
}

// did returns how often the broker of the copy did something.
func (c *engineCopy) did(what string) (n int) {
	for _, line := range c.broker.log {
		if line == what {
			n++
		}
	}
	return n
}

// A proof that is missing sends the run back to work, in the sandbox that it has.
func TestMissingProofKeepsTheSandbox(t *testing.T) {
	inOffice(t, 3, func(o *office) func() {
		missing := port.ProofResult{State: port.ProofMissing, Points: []string{"the total"}}
		check(o.host.Proofs.Set("done", missing, missing, agrees))
		c := o.add("a", 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0)
		j.says(0, reads("notes"))
		j.says(0)
		j.says(0)
		return func() {
			messages := j.finished()
			j.told(messages, replaced, 0)
			if c.did("bind") != 1 || c.did("release") != 1 {
				t.Errorf("the broker did %q", c.broker.log)
			}
		}
	})
}

// Files that cannot be saved at the end stay in their sandbox, with the broker. The row names the newest files that were saved,
// and the run pays for the sandbox up to the last call that the broker answered (FG39, MT4).
func TestLastSaveFails(t *testing.T) {
	inOffice(t, 3, func(o *office) func() {
		c := o.add("a", 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(20*time.Second, writes("notes", "closes at seven"))
		j.says(20 * time.Second)
		o.after(func() bool { return c.did("save") > 0 }, time.Second, func() { c.broker.fails["save"], c.broker.fails["save all"] = -1, -1 })
		return func() {
			j.finished()
			if got := j.file("notes"); got != "closes at six" {
				t.Errorf("the files that the row names have %q", got)
			}
			if boxes := j.boxes(); len(boxes) != 1 || !boxes[0].Open || string(boxes[0].Files["notes"]) != "closes at seven" {
				t.Errorf("the sandboxes of the run are %+v", boxes)
			}
			b := c.s.boxes[place{j.rc.Org, j.rc.Run}]
			if s := c.s.Stats(); s.Kept != 1 || s.GivenBack != 0 || b == nil || !b.dirty {
				t.Errorf("the sessions counted %+v and have the sandbox %+v", s, b)
			}
			if seconds := j.stretch().SandboxSeconds; seconds != 20 {
				t.Errorf("%d seconds of the sandbox are noted", seconds)
			}
		}
	})
}

// When the copy dies between the park entry and the row, the next one writes the row from the entry, with the files (FG39).
func TestDeathBetweenEntryAndRow(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		o.add("a", 1)
		o.w.OnPoint("a", "runstate/Park", kernel.KillHere())
		o.after(func() bool { return o.w.Killed("a") }, 0, func() { o.add("b", 2) })
		j := o.place(200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0, waits())
		return func() {
			if row := j.row(); !o.w.Killed("a") || row.State != core.RunParked || row.ParkReason != core.ParkApproval {
				t.Errorf("the run is %s for %s", row.State, row.ParkReason)
			}
			if got := j.file("notes"); got != "closes at six" {
				t.Errorf("the files that the row names have %q", got)
			}
		}
	})
}

// A broker that hangs in every call keeps no run from ending: the end is written within endFor.
func TestBrokerHangsAtTheEnd(t *testing.T) {
	for name, c := range map[string]struct {
		next  func(j *job)
		state core.RunState
		ends  time.Duration // when the run would end if the broker answered
	}{
		"finished": {func(j *job) { j.says(5 * time.Second) }, core.RunEnded, 5 * time.Second},
		"stopped": {func(j *job) {
			j.says(time.Hour)
			j.o.after(func() bool { return len(j.boxes()) > 0 }, 5*time.Second, j.stops)
		}, core.RunEnded, 7 * time.Second},
		// The run keeps its place for a tenth of the 95 seconds that are left.
		"parked": {func(j *job) { j.says(5*time.Second, waits()) }, core.RunParked, 15 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			inOffice(t, 3, func(o *office) func() {
				a := o.add("a", 1)
				a.broker.hangs = "write"
				j := o.place(100)
				j.says(0, writes("notes", "closes at six"))
				c.next(j)
				return func() {
					if row := j.row(); row.State != c.state {
						t.Errorf("the run is %s", row.State)
					}
					if held := j.stretch().Held(); held < c.ends || held > c.ends+endLimit+time.Second {
						t.Errorf("the run had its place for %s", held)
					}
					if s := a.s.Stats(); s.Kept != 1 || !j.boxes()[0].Open {
						t.Errorf("the sessions counted %+v", s)
					}
				}
			})
		})
	}
}

// endLimit is the longest that the end of a sandbox may take.
const endLimit = time.Minute

// A run whose journal takes no entry any more parks without one, and its row alone names the files.
func TestJournalAwayAtTheEnd(t *testing.T) {
	inOffice(t, 3, func(o *office) func() {
		o.add("a", 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(5*time.Second, writes("notes", "closes at seven"))
		o.after(func() bool { return len(j.boxes()) > 0 }, 2*time.Second, func() { o.w.OnPoint("a", "engine/journal", kernel.Fail()) })
		return func() {
			if row := j.row(); row.State != core.RunParked || row.ParkReason != core.ParkJournalUnavailable {
				t.Errorf("the run is %s for %s", row.State, row.ParkReason)
			}
			entries, _, err := journal.Load(context.Background(), o.kept, journal.NewSealer(core.NewRuntime(), o.host.KeyRing.Connect(core.NewRuntime())),
				journal.Ref{Org: j.rc.Org, Run: j.rc.Run})
			if err != nil || entries[len(entries)-1].Kind == journal.KindPark {
				t.Errorf("the journal has %d entries, %v", len(entries), err)
			}
			if got := j.file("notes"); got != "closes at six" {
				t.Errorf("the files that the row names have %q", got)
			}
		}
	})
}

// The last save may take long, as long as all of the end stays within its limit.
func TestLongLastSave(t *testing.T) {
	inOffice(t, 3, func(o *office) func() {
		c := o.add("a", 1)
		c.broker.takes["save all"] = 50 * time.Second
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0)
		return func() {
			j.finished()
			if held := j.stretch().Held(); held < 50*time.Second || held > endLimit {
				t.Errorf("the run had its place for %s", held)
			}
			if got := j.file("notes"); got != "closes at six" || c.did("release") != 1 || c.s.Stats().Kept != 0 {
				t.Errorf("the row names files with %q, and the broker did %q", got, c.broker.log)
			}
		}
	})
}

// A parked run that is stopped has no session any more. Its row keeps the name of its files.
func TestStoppedWhileParked(t *testing.T) {
	inOfficeUntil(t, 3, 30*time.Minute, func(o *office) func() {
		o.add("a", 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(0, waits())
		o.after(j.is(core.RunParked), forgetFor+time.Minute, j.stops)
		return func() {
			if row := j.row(); row.State != core.RunEnded || row.Outcome != core.OutcomeStopped {
				t.Errorf("the run is %s with the outcome %s", row.State, row.Outcome)
			}
			if got := j.file("notes"); got != "closes at six" {
				t.Errorf("the files that the row names have %q", got)
			}
		}
	})
}

// The end of a sandbox takes a minute at most, whatever the broker and other work in the sandbox do, and a second call for the
// same end costs nothing. A sandbox that was not given back by then stays with the broker, and nobody touches it any more.
func TestEndHasALimit(t *testing.T) {
	for name, begin := range map[string]func(b *bench, r *working){
		"the last save hangs": func(b *bench, _ *working) { b.broker.takes["save all"] = forEver },
		"an earlier save would end too late": func(b *bench, r *working) {
			b.broker.takes["save"] = endLimit - 2*time.Second
			r.endTurn()
		},
		"it cannot be given back": func(b *bench, _ *working) { b.broker.takes["release"] = forEver },
		"it is given back after the hold time": func(b *bench, _ *working) {
			b.broker.takes["release"] = forEver
			b.rt.Sleep(3*time.Minute + time.Second)
		},
		"a long save, then no proof of the lease": func(b *bench, _ *working) {
			b.broker.takes["save all"] = 45 * time.Second
			b.unsure = true
		},
		"everything hangs, and another sandbox is being opened": func(b *bench, r *working) {
			b.broker.fails["exec"] = 1
			b.broker.hang()
			ctx, stop := context.WithCancel(context.Background())
			b.broker.takes["exec"] = 0
			b.rt.Go("call", func() {
				if _, err := r.call(ctx, "bash", `{"command":"ls"}`); err == nil {
					b.t.Error("the command ran")
				}
			})
			b.rt.Sleep(5 * time.Second)
			stop()
		},
	} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				r := b.run()
				r.write("a", "one")
				b.rt.Sleep(10 * time.Second)
				begin(b, r)
				began := b.rt.Steady()
				r.release()
				if took := b.rt.Steady() - began; took < 30*time.Second || took > endLimit-3*time.Second { // it gives up after 55 s
					t.Errorf("the end took %s", took)
				}
				late, stop := context.WithCancel(context.Background())
				stop() // a call that was given up and comes late does not bring the run back
				if _, err := r.call(late, "read", `{"path":"a"}`); !errors.Is(err, context.Canceled) {
					t.Errorf("a call that was given up ends with %v", err)
				}
				began = b.rt.Steady()
				r.release()
				if took := b.rt.Steady() - began; took != 0 {
					t.Errorf("the second end took %s", took)
				}
				did := len(b.broker.log)
				b.unsure, b.broker.takes = false, map[string]time.Duration{}
				b.rt.Sleep(time.Hour)
				r.has(1, true)
				if s := b.s.Stats(); s.Kept != 1 || s.GivenBack != 0 || len(b.broker.log) != did || len(b.s.boxes) != 0 {
					t.Errorf("the sessions know %d runs and counted %+v", len(b.s.boxes), s)
				}
			})
		})
	}
}

// Only a last save that succeeded lets the sandbox go, also when the save of the turn before it took every file: the engine
// does not know what was left out there. It is tried again, like any other save (FG39).
func TestLastSaveIsNeeded(t *testing.T) {
	for fails, open := range map[int]bool{3: false, -1: true} {
		onBench(t, func(b *bench) {
			r := b.run()
			r.write("a", "one")
			r.endTurn()
			b.rt.Sleep(time.Second)
			b.broker.fails["save all"] = fails
			r.release()
			r.has(1, open)
			if s := b.s.Stats(); (s.Kept > 0) != open || b.did("save") != 1 {
				t.Errorf("the sessions counted %+v, and the broker did %q", s, b.broker.log)
			}
		})
	}
}

// A run that comes back to a sandbox that had stayed with the broker goes on in it with all its files, and the model is told
// nothing. The time in between is the broker's own: it is not noted, also when the sandbox is given back later (MT4). A run that
// ends without another call in it has a last save all the same, and its end names the files of that one (FG39).
func TestBackToAKeptSandbox(t *testing.T) {
	const (
		works = iota // the run goes on in the sandbox
		gone         // the broker has closed it by itself in the meantime
		quiet        // the run makes no call in it any more
	)
	for name, back := range map[string]int{"it works there": works, "the sandbox is gone": gone, "it makes no call": quiet} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				slow(b.host, "build", 10*time.Second)
				r := b.run()
				r.write("a", "one")
				r.gives("build", "bash", `{"command":"build"}`)
				b.broker.fails["save all"] = -1
				r.release()
				r.has(1, true)
				if got := r.noted(); got != 10 {
					t.Errorf("%d seconds are noted for the first stretch", got)
				}
				b.rt.Sleep(time.Minute)
				delete(b.broker.fails, "save all")
				boxes, seconds, told := 1, int64(20), 0
				switch back {
				case works:
					r.reads("a", "one")
				case gone:
					b.host.Sandboxes.Lose(r.rc.Run)
					r.gives("there is no file a", "read", `{"path":"a"}`)
					boxes, told = 2, 1
				case quiet:
					seconds = 10
				}
				if back != quiet {
					r.gives("build", "bash", `{"command":"build"}`)
				}
				r.endTurn()
				checkpoint := must(b.s.Release(context.Background(), r))
				if again := must(b.s.Release(context.Background(), r)); again != checkpoint {
					t.Errorf("the same end names the files %q and then %q", checkpoint, again)
				}
				if len(r.told) != told || told > 0 && r.told[0] != texts.Get("engine/sandbox_replaced.txt") {
					t.Errorf("the model was told %q", r.told)
				}
				r.has(boxes, false)
				if got := r.noted(); got != seconds {
					t.Errorf("%d seconds are noted, want %d", got, seconds)
				}
				if back == gone {
					return
				}
				other := r.rc
				other.Run[0] ^= 0xff // it starts from the files that the end names
				must(b.ports.Sandbox.Bind(context.Background(), other, checkpoint, false))
				if got := string(b.host.Sandboxes.Of(other.Run)[0].Files["a"]); got != "one" {
					t.Errorf("the files that the end names have %q", got)
				}
			})
		})
	}
}

// A run that comes back on the same copy, has read nothing private, makes no call and ends before its first turn does. The files
// that the park before could not save are saved now, and the row names them: the engine says at once that the run is back
// (FG39).
func TestBackAndOverBeforeTheFirstTurnEnds(t *testing.T) {
	inOffice(t, 3, func(o *office) func() {
		c := o.add("a", 1)
		c.broker.fails["save"], c.broker.fails["save all"] = -1, -1
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		check(o.script.AddFor(j.rc.Run, fake.Answer{Refuse: port.ErrCapReached{}}))
		check(o.script.AddFor(j.rc.Run, fake.Answer{Refuse: port.ErrBadRequest{Detail: "too many tools"}}))
		o.after(j.is(core.RunParked), time.Second, func() {
			if row := j.row(); row.ParkReason != core.ParkModelConnection || row.CheckpointRef != "" || c.s.Stats().Kept != 1 {
				t.Errorf("the run is parked for %s, its row names the files %q, and the sessions counted %+v", row.ParkReason, row.CheckpointRef, c.s.Stats())
			}
			delete(c.broker.fails, "save")
			delete(c.broker.fails, "save all")
			j.goOn()
		})
		return func() {
			if row := j.row(); row.State != core.RunEnded || row.Outcome != core.OutcomeFailed {
				t.Errorf("the run is %s with the outcome %s", row.State, row.Outcome)
			}
			if got := j.file("notes"); got != "closes at six" {
				t.Errorf("the files that the row names have %q", got)
			}
			if boxes := j.boxes(); len(boxes) != 1 || !boxes[0].Released {
				t.Errorf("the sandboxes of the run are %+v", boxes)
			}
		}
	})
}
