package fake

import (
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// Host is one of each fake, wired together: everything the engine needs from its host (GR58, FP3). The fields are
// the other sides of the ports; a test sets them up and reads from them what happened.
type Host struct {
	Model       Model
	Owner       *Owner
	Tools       *Tools
	Definitions *Definitions
	Memory      *Memory
	Sandboxes   *Sandboxes
	External    *External
	Objects     *Objects
	KeyRing     *KeyRing
	Tokens      *Tokens
	Access      *Access
	Proofs      *Proofs
	Live        *Live
	Records     *Records
	Updates     *Updates
	Tenancy     *Tenancy
}

// Model is the other side of port.ModelStepper: Scripted, Recorded, or one that a test brings (FG31).
type Model interface {
	Connect(rt core.Runtime) port.ModelStepper
}

// Ports is every port of the engine, as one engine copy sees them (GR58).
type Ports struct {
	Model       port.ModelStepper
	Tools       port.ToolGateway
	Definitions port.Definitions
	Memory      port.MemoryCore
	Sandbox     port.SandboxBroker
	External    port.ExternalLoop
	Objects     port.Objects
	KeyRing     port.KeyRing
	Tokens      port.Tokens
	Access      port.Access
	Proof       port.ProofChecker
	Live        port.LiveFrames
	Records     port.StepSink
	Updates     port.Updates
	Tenancy     port.Tenancy
}

// NewHost returns a host around a model. rt is the runtime of the host's own machines; it must not be the runtime of
// an engine copy that a test kills. Without tools the host has SampleTools.
func NewHost(rt core.Runtime, model Model, tools ...Tool) (*Host, error) {
	if len(tools) == 0 {
		tools = SampleTools()
	}
	owner := NewOwner(rt, 0)
	gateway, err := NewTools(owner, tools...)
	if err != nil {
		return nil, err
	}
	return &Host{
		Model: model, Owner: owner, Tools: gateway, Definitions: NewDefinitions(gateway), Memory: NewMemory(),
		Sandboxes: NewSandboxes(rt), External: NewExternal(rt), Objects: NewObjects(), KeyRing: NewKeyRing(),
		Tokens: NewTokens(5 * time.Minute), Access: NewAccess(), Proofs: NewProofs(), Live: NewLive(256),
		Records: NewRecords(), Updates: NewUpdates(), Tenancy: NewTenancy(1),
	}, nil
}

// Connect returns the ports of one engine copy.
func (h *Host) Connect(rt core.Runtime) Ports {
	return Ports{
		Model: h.Model.Connect(rt), Tools: h.Tools.Connect(rt), Definitions: h.Definitions.Connect(rt),
		Memory: h.Memory.Connect(rt), Sandbox: h.Sandboxes.Connect(rt), External: h.External.Connect(rt),
		Objects: h.Objects.Connect(rt), KeyRing: h.KeyRing.Connect(rt), Tokens: h.Tokens.Connect(rt),
		Access: h.Access.Connect(rt), Proof: h.Proofs.Connect(rt), Live: h.Live.Connect(rt),
		Records: h.Records.Connect(rt), Updates: h.Updates.Connect(rt), Tenancy: h.Tenancy.Connect(rt),
	}
}

// Run returns the context of a new production run of one job, as a host would place it (FG9, RC116). Its ids are
// fresh; change what a test needs to be different.
func (h *Host) Run(ids *core.IDSource, org core.OrgID, m port.ManifestRef) (port.RunContext, error) {
	var id [4][16]byte
	for i := range id {
		var err error
		if id[i], err = ids.New(); err != nil {
			return port.RunContext{}, err
		}
	}
	return port.RunContext{
		Org: org, Run: id[0], Order: id[1], RootOrder: id[1], Line: core.RunLine{{Order: id[1], Run: id[0]}}, Attempt: 1,
		Kind: core.RunKindProduction, OrderKind: core.OrderKindJob, Priority: core.PriorityOrdered, Loop: core.LoopEngine,
		StartedBy: core.StartedByAgents, Task: id[2], Installation: id[3], Handle: []byte("fake handle"),
		Principal: []byte("fake principal"), Manifest: m,
	}, nil
}
