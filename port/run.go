package port

import (
	"errors"

	"github.com/veyraco/fingers/core"
)

// RunContext names one run for every call the engine makes on its behalf: who it
// belongs to, what it is and which definitions it uses (FG9, FG10, W62, W145). It is
// built once per run from the run row and the order row and never changes.
type RunContext struct {
	Org       core.OrgID
	Run       core.RunID
	Order     core.OrderID
	RootOrder core.OrderID // the order at the top of the sub-jobs; a sticky key of the model path (RC29)
	// Line says as part of which attempts of the orders above the run works (FG58). It is empty when that is not known, and then
	// the run is taken for another attempt than every other run of the tree.
	Line    core.RunLine
	Attempt uint16 // from 1; a retry uses the same manifest (AD20)

	Kind      core.RunKind   // only production runs write for real (W62, RC73)
	OrderKind core.OrderKind // a trial order never writes for real either (FG9)
	Priority  core.Priority  // the order's class at admission by the host (FG44)
	Loop      core.LoopKind  // who runs the loop (FG8)
	StartedBy core.StartedBy // what created the order (GR64)
	Depth     uint8          // 0 for an order nobody's run placed; the depth of a sub-job is capped (RC77)

	Shard     core.RunShard // the run shard of the run (FG29)
	DataShard int16         // the shard a database keeps the organization in (T18)

	Task         [16]byte // the task the order belongs to; zero when it has none (GR90, S-047)
	Installation [16]byte // the agent installation the job runs as

	Handle    []byte // the job handle of model steps, opaque to the engine (W145)
	Principal []byte // the stored proof of who the run acts for, opaque to the engine (A1)

	Manifest ManifestRef
}

// WritesForReal reports whether the run may change anything outside its own journal:
// a production run of an order that is not a trial. For every other run stand-ins
// answer the changing tools and no Updates entry is written (RC73, S-047).
func (rc RunContext) WritesForReal() bool {
	return rc.Kind == core.RunKindProduction && rc.OrderKind != core.OrderKindTrial
}

// ManifestRef points at the manifest of a run: the list of all definition versions
// the run uses, fixed when the run is created (AD20, RC116).
// Its hash is the key under which definitions and prefixes are cached.
type ManifestRef struct {
	Org  core.OrgID
	Hash [32]byte  // SHA-256 of the stored document
	Doc  *Manifest // the manifest itself; shared and never changed
}

// Manifest is every version a run uses (AD20, RC116). The version of the job definition
// was fixed by the order; the other versions are those of the definition release that
// was current when the run was created. Neither changes while the job runs or is
// retried (FG10). A reader ignores fields it does not know, so a host may store more.
type Manifest struct {
	Format  uint32 `json:"format"`  // the version of this document's shape: 1
	Release uint64 `json:"release"` // the definition release the versions were read from (AD1, AD15)

	Agent         DefinitionVersion `json:"agent"`
	JobDefinition DefinitionVersion `json:"job_definition"` // fixed by the order (RC116)

	// Layers are the other definitions and text layers the stable part of the prompt
	// is built from: rules, persona, skills, and the instructions of the organization,
	// the workspace and the agent (AD16, FG17).
	Layers []DefinitionVersion `json:"layers"`

	ToolRegistry string   `json:"tool_registry_digest"` // SHA-256 of the tool registry release, hexadecimal
	Tools        []string `json:"tools"`                // the effective tools of the run
	AppTools     []string `json:"app_tools"`            // tools of attached apps

	// Models is the ordered model list: the first pair is used, the next is the named
	// backup the run switches to between turns (U81, RC74).
	Models    []ConnectionRef `json:"models"`
	Catalogue uint64          `json:"model_catalogue_release"` // the model catalogue release (GR76)

	// Pools are the pool records that the admission of the run knew, at most one for a pair of Models. A run builds its
	// first step for them; without one the first step may cost a round trip (ErrRouteMoved).
	Pools []ManifestPool `json:"pools,omitempty"`

	// GapSeconds is the usual gap between two requests of a job of this kind, as the host measured it. It chooses the
	// lifetime of the cached prompt (FG18). Zero means that nobody knows it; then the default lifetime is used.
	GapSeconds uint32 `json:"gap_seconds,omitempty"`

	// Settings are the run settings of the job; nil when it has none.
	Settings *RunSettings `json:"settings,omitempty"`
}

// RunSettings returns the settings of the run; without any it is the zero value, which changes nothing.
func (m *Manifest) RunSettings() RunSettings {
	if m == nil || m.Settings == nil {
		return RunSettings{}
	}
	return *m.Settings
}

// ManifestPool is the pool behind one pair of the manifest's model list (GR76, U81).
type ManifestPool struct {
	Model ConnectionRef `json:"model"`
	Pool  PoolRecord    `json:"pool"`
}

// DefinitionVersion names one versioned definition or text layer of a manifest
// (AD20). Cache keys contain the version, so an entry can never be stale (AD16).
type DefinitionVersion struct {
	Kind    string `json:"kind"`    // for example "agent", "job_definition", "persona", "organization"
	ID      string `json:"id"`      // the id or name of the definition
	Version uint32 `json:"version"` // its version number
}

// ConnectionID identifies a model connection of an organization (U81, GR76).
type ConnectionID [16]byte

// String returns the id as a lower-case UUID.
func (id ConnectionID) String() string { return core.FormatID(id) }

// IsZero reports whether the id is unset.
func (id ConnectionID) IsZero() bool { return id == ConnectionID{} }

// MarshalText writes the id as a lower-case UUID, which is how a manifest carries it.
func (id ConnectionID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }

// UnmarshalText reads the id from a lower-case UUID.
func (id *ConnectionID) UnmarshalText(text []byte) error {
	parsed, err := core.ParseID[ConnectionID](string(text))
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

// ConnectionRef names one (connection, model) pair of the manifest's ordered model
// list (U81, WI35). A run uses one pair and changes it only between turns.
type ConnectionRef struct {
	Connection ConnectionID `json:"connection"`
	Model      string       `json:"model"` // the model alias within the connection; behind some connections it names a route
}

// ErrStopped is the cause of the context of a run that a person stopped (FG54): context.Cause returns it for the context
// of a call, and for every context derived from it. SandboxBroker.Exec says what an adapter may do then.
var ErrStopped = errors.New("engine: the run was stopped")

// ErrLost is the cause of the context of a run that this copy does not hold any more: another copy goes on with it (FG29).
var ErrLost = errors.New("engine: the run is held by another copy")
