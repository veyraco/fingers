// Package scenarios holds the situations in which the whole engine is tried on the simulator (FG30): copies die, stand still
// and sleep, clocks run apart, a journal is lost, the run store changes its place, and every closing write arrives three times.
//
// A scenario builds one installation with the real engine, life cycle, recovery, shard keeper and sandbox sessions, and hurts
// it as its seed says. When its time is over, every rule of package checkers must hold, and then what the scenario itself asks
// for. All returns them for the command fingers-sim. The tests of this package run each over 2,000 seeds, and count what the
// seeds led to, so that no scenario passes because nothing happened in it.
package scenarios
