package main

import "testing"

func TestStateFindsWhatCanHoldState(t *testing.T) {
	src := `package engine

import (
	"sync"
	"sync/atomic"
)

var cache map[string]int

var (
	seen          = map[string]bool{}
	names, count  = []string{"a"}, 1
	last          *int
	lock          sync.Mutex
	current       atomic.Pointer[int]
	made          = make(map[string]int)
	fresh         = new(int)
	shared        = &sync.Pool{}
	text          = []byte("x")
	rows          [4][]byte
)
`
	got, err := checkState(tree("engine/a.go", src))
	wantFindings(t, got, err,
		"engine/a.go:8: package-level variable cache is a map",
		"engine/a.go:11: package-level variable seen is a map",
		"engine/a.go:12: package-level variable names is a slice",
		"engine/a.go:13: package-level variable last is a pointer",
		"engine/a.go:14: package-level variable lock is a sync value",
		"engine/a.go:15: package-level variable current is a sync value",
		"engine/a.go:16: package-level variable made is a map",
		"engine/a.go:17: package-level variable fresh is a pointer",
		"engine/a.go:18: package-level variable shared is a pointer",
		"engine/a.go:19: package-level variable text is a slice",
		"engine/a.go:20: package-level variable rows is a slice",
	)
}

func TestStateAllowsConstantsErrorsAndMarkedTables(t *testing.T) {
	src := `package journal

import "errors"

const size = 1

var ErrGone = errors.New("gone")

var version = "dev"

var zero [32]byte

var _ Store = (*memory)(nil)

//fingers:readonly the names of the kinds, in order
var names = []string{"open"}

var (
	//fingers:readonly the escapes of the format
	escapes = map[byte]string{}
)

func f() { var local map[string]int; _ = local }
`
	got, err := checkState(tree("journal/a.go", src, "journal/a_test.go", "package journal\n\nvar m = map[int]int{}\n",
		"core/a.go", "package core\n\nvar m = map[int]int{}\n"))
	wantFindings(t, got, err)
}

func TestStateWantsAReasonBehindTheMark(t *testing.T) {
	got, err := checkState(tree("shard/a.go", "package shard\n\n//fingers:readonly \nvar m = map[int]int{}\n"))
	wantFindings(t, got, err, "shard/a.go:4: package-level variable m is a map")
}
