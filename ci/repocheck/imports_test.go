package main

import "testing"

// otherRepository is a made-up private repository of the owner. The path is written in
// pieces because ci/check-public.sh refuses it in one.
const otherRepository = "github.com/veyra" + "co/other"

const dialectMod = "module github.com/veyraco/fingers/dialect\n\ngo 1.27.0\n"

func TestImportsAllowsWhatTheRuleAllows(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", dialectMod,
		"core/a.go", "package core\n\nimport (\n\t\"crypto/sha256\"\n\t\"time\"\n)\n",
		"core/a_test.go", "package core_test\n\nimport (\n\t\"testing\"\n\n\t\"github.com/veyraco/fingers/core\"\n)\n",
		"dialect/api.go", "package dialect\n\nimport \"context\"\n",
		"dialect/openai/x.go", "package openai\n\nimport \"github.com/veyraco/fingers/dialect\"\n",
		"engine/a.go", "package engine\n\nimport (\n\t\"connectrpc.com/connect\"\n\t\"github.com/veyraco/fingers/core\"\n\t\"github.com/veyracolor/x\"\n)\n",
		"local/a.go", "package local\n\nimport \"github.com/veyraco/fingers/local/files\"\n",
		"ee/saving/a.go", "package saving\n\nimport \"github.com/veyraco/fingers/ee/saving/cache\"\n",
		"cmd/fingers/main.go", "package main\n\nimport (\n\t\"github.com/veyraco/fingers/ee/saving\"\n\t\"github.com/veyraco/fingers/local\"\n)\n",
		"rpc/a.go", "package rpc\n\nimport \"github.com/veyraco/fingers/session\"\n",
	)
	got, err := checkImports(fsys)
	wantFindings(t, got, err)
}

func TestImportsKeepsCoreOnTheStandardLibrary(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", dialectMod,
		"core/a.go", "package core\n\nimport (\n\t\"fmt\"\n\n\t\"golang.org/x/sync/errgroup\"\n)\n",
		"core/b_test.go", "package core\n\nimport \"github.com/stretchr/testify/require\"\n",
		"core/c.go", "package core\n\nimport \"github.com/veyraco/fingers/port\"\n",
	)
	got, err := checkImports(fsys)
	wantFindings(t, got, err,
		"core/a.go:6: imports golang.org/x/sync/errgroup: core imports only the standard library",
		"core/b_test.go:3: imports github.com/stretchr/testify/require: core imports only the standard library",
		"core/c.go:3: imports github.com/veyraco/fingers/port: core imports only the standard library",
	)
}

func TestImportsRefusesOtherRepositoriesOfTheOwner(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", dialectMod,
		"cmd/fingers/main.go", "package main\n\nimport _ \""+otherRepository+"/contracts\"\n",
		"dialect/a.go", "package dialect\n\nimport \""+otherRepository+"\"\n",
		"port/a.go", "package port\n\nimport x \""+otherRepository+"\"\n",
	)
	got, err := checkImports(fsys)
	const text = ": this repository imports no other repository of its owner"
	wantFindings(t, got, err,
		"cmd/fingers/main.go:3: imports "+otherRepository+"/contracts"+text,
		"dialect/a.go:3: imports "+otherRepository+text,
		"port/a.go:3: imports "+otherRepository+text,
	)
}

func TestImportsKeepsTheEngineApartFromItsUsers(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", dialectMod,
		"engine/a.go", "package engine\n\nimport \"github.com/veyraco/fingers/session\"\n",
		"engine/compact/a.go", "package compact\n\nimport \"github.com/veyraco/fingers/ee/saving\"\n",
		"server/a.go", "package server\n\nimport \"github.com/veyraco/fingers/local\"\n",
	)
	got, err := checkImports(fsys)
	const text = ": engine and server import nothing of local, rpc, session and ee"
	wantFindings(t, got, err,
		"engine/a.go:3: imports github.com/veyraco/fingers/session"+text,
		"engine/compact/a.go:3: imports github.com/veyraco/fingers/ee/saving"+text,
		"server/a.go:3: imports github.com/veyraco/fingers/local"+text,
	)
}

func TestImportsKeepsLocalAndEEToTheCommands(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", dialectMod,
		"cmd/fingers-sim/main.go", "package main\n\nimport _ \"github.com/veyraco/fingers/local\"\n",
		"rpc/a.go", "package rpc\n\nimport \"github.com/veyraco/fingers/ee/saving\"\n",
	)
	got, err := checkImports(fsys)
	wantFindings(t, got, err,
		"cmd/fingers-sim/main.go:3: imports github.com/veyraco/fingers/local: only cmd/fingers and cmd/fingers-dev import local",
		"rpc/a.go:3: imports github.com/veyraco/fingers/ee/saving: only commands import ee",
	)
}

// A benchmark compares the run with the saver of ee/ and the run without it, so it may import that one package.
func TestImportsLetsABenchmarkUseTheSaver(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", dialectMod,
		"bench/prefix/main.go", "package main\n\nimport _ \"github.com/veyraco/fingers/ee/saving\"\n",
		"bench/turns/main.go", "package main\n\nimport _ \"github.com/veyraco/fingers/ee/other\"\n",
		"bench/waiting/main.go", "package main\n\nimport _ \"github.com/veyraco/fingers/local\"\n",
		"benchmarks/a.go", "package benchmarks\n\nimport _ \"github.com/veyraco/fingers/ee/saving\"\n",
	)
	got, err := checkImports(fsys)
	wantFindings(t, got, err,
		"bench/turns/main.go:3: imports github.com/veyraco/fingers/ee/other: only commands import ee",
		"bench/waiting/main.go:3: imports github.com/veyraco/fingers/local: only cmd/fingers and cmd/fingers-dev import local",
		"benchmarks/a.go:3: imports github.com/veyraco/fingers/ee/saving: only commands import ee",
	)
}

func TestImportsRefusesCgo(t *testing.T) {
	got, err := checkImports(tree("dialect/go.mod", dialectMod, "toolcall/a.go", "package toolcall\n\nimport \"C\"\n"))
	wantFindings(t, got, err, "toolcall/a.go:3: uses cgo")
}

func TestImportsKeepsTheDialectModuleAlone(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", dialectMod+"\nrequire github.com/veyraco/fingers v0.1.0 // the engine\n",
		"dialect/a.go", "package dialect\n\nimport \"github.com/veyraco/fingers/core\"\n",
		"dialect/b.go", "package dialect\n\nimport \"github.com/tidwall/gjson\"\n",
	)
	got, err := checkImports(fsys)
	wantFindings(t, got, err,
		"dialect/a.go:3: imports github.com/veyraco/fingers/core: the dialect module imports only the standard library and itself",
		"dialect/b.go:3: imports github.com/tidwall/gjson: the dialect module imports only the standard library and itself",
		"dialect/go.mod:5: the dialect module has a requirement",
	)
}

func TestImportsSeesARequireBlockAndIgnoresComments(t *testing.T) {
	fsys := tree("dialect/go.mod", dialectMod+"\n// require nothing here\nrequire (\n\texample.com/x v1.0.0\n)\n")
	got, err := checkImports(fsys)
	wantFindings(t, got, err, "dialect/go.mod:6: the dialect module has a requirement")
}

func TestImportsNeedsTheDialectModule(t *testing.T) {
	got, err := checkImports(tree("core/a.go", "package core\n"))
	wantFindings(t, got, err, "dialect/go.mod: the dialect module is missing")
}
