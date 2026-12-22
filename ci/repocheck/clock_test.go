package main

import (
	"strings"
	"testing"
)

func TestClockRefusesTheRealClockAndRawConcurrency(t *testing.T) {
	cases := []struct {
		name string
		body string // statements of a function in a simulated package
		want []string
	}{
		{"now", "_ = time.Now()", []string{"time.Now"}},
		{"sleep", "time.Sleep(time.Second)", []string{"time.Sleep"}},
		{"after", "_ = time.After", []string{"time.After"}},
		{"timer", "t := time.NewTimer(time.Second)\n_ = t", []string{"time.NewTimer"}},
		{"since", "_ = time.Since(time.Time{})", []string{"time.Since"}},
		{"ticker", "_ = time.NewTicker(time.Second)", []string{"time.NewTicker"}},
		{"after func", "time.AfterFunc(time.Second, func() {})", []string{"time.AfterFunc"}},
		{"go", "go func() {}()", []string{"go statement"}},
		{"select", "select {}", []string{"select statement"}},
		{"make", "c := make(chan int)\n_ = c", []string{"channel type"}},
		{"send", "var q queue\nq.c <- 1", []string{"channel send"}},
		{"receive", "var q queue\n_ = <-q.c", []string{"channel receive"}},
		{"context", "<-ctx.Done()", []string{"channel receive"}},
		{"close", "var q queue\nclose(q.c)", []string{"close of a channel"}},
	}
	for _, c := range cases {
		src := "package engine\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nfunc f(ctx context.Context) {\n" + c.body + "\n}\n"
		got, err := checkClock(tree("engine/turn.go", src))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: got %d findings, want %d:\n%s", c.name, len(got), len(c.want), texts(got))
			continue
		}
		for i, want := range c.want {
			if !strings.Contains(got[i].Text, want) || !strings.HasSuffix(got[i].Text, clockRule) {
				t.Errorf("%s: finding %d = %q, want %q and the rule", c.name, i, got[i].Text, want)
			}
		}
	}
}

func TestClockGivesThePlace(t *testing.T) {
	src := "package shard\n\nimport \"time\"\n\nfunc f() {\n\t_ = time.Now()\n}\n"
	got, err := checkClock(tree("shard/lease.go", src))
	wantFindings(t, got, err, "shard/lease.go:6: time.Now: simulated code takes time and concurrency only from core.Runtime")
}

func TestClockFollowsARenamedImport(t *testing.T) {
	src := "package engine\n\nimport clock \"time\"\n\nfunc f() {\n\t_ = clock.Now()\n\tvar time struct{ Now func() }\n\t_ = time\n}\n"
	got, err := checkClock(tree("engine/a.go", src))
	wantFindings(t, got, err, "engine/a.go:6: time.Now")

	dot := "package engine\n\nimport . \"time\"\n\nfunc f() {\n\t_ = Now()\n}\n"
	got, err = checkClock(tree("engine/a.go", dot))
	wantFindings(t, got, err, "engine/a.go:3: dot import of package time")
}

func TestClockAllowsTypesAndDurations(t *testing.T) {
	src := `package engine

import (
	"context"
	"time"
)

type runtime interface {
	Sleep(ctx context.Context, d time.Duration) error
}

func f(ctx context.Context, rt runtime, at time.Time) (time.Time, error) {
	if err := rt.Sleep(ctx, 2*time.Second+time.Duration(3)*time.Millisecond); err != nil {
		return time.Time{}, err
	}
	return at.Add(time.Minute).Truncate(time.Hour), nil
}
`
	got, err := checkClock(tree("engine/a.go", src))
	wantFindings(t, got, err)
}

func TestClockChecksOnlySimulatedCode(t *testing.T) {
	src := "package x\n\nimport \"time\"\n\nfunc f() {\n\tgo func() {}()\n\t_ = time.Now()\n}\n"
	notChecked := []string{
		"core/runtime.go",
		"runstate/api.go",
		"local/files.go",
		"cmd/fingers-dev/main.go",
		"sim/kernel.go",
		"engine/turn_test.go",
		"journal/mem/store_test.go",
		"enginex/a.go",
	}
	for _, path := range notChecked {
		got, err := checkClock(tree(path, src))
		if err != nil || len(got) != 0 {
			t.Errorf("%s: err %v, findings:\n%s", path, err, texts(got))
		}
	}
	checked := []string{
		"engine/turn.go",
		"engine/context/build.go",
		"shard/lease.go",
		"toolcall/plan.go",
		"prompt/order.go",
		"ee/saving/prune.go",
		"fake/tools.go",
		"journal/fold.go",
		"journal/mem/store.go",
		"runstate/mem/store.go",
	}
	for _, path := range checked {
		got, err := checkClock(tree(path, src))
		if err != nil || len(got) != 2 {
			t.Errorf("%s: err %v, got %d findings, want 2:\n%s", path, err, len(got), texts(got))
		}
	}
}
