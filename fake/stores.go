package fake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// orgKey is a name that belongs to one organization.
type orgKey struct {
	org  core.OrgID
	name string
}

// Objects keeps objects per organization (GR124, FG34). It keeps them as they are: encryption is the matter of a
// real store.
type Objects struct {
	mu   sync.Mutex
	data map[orgKey][]byte
}

// NewObjects returns an empty store.
func NewObjects() *Objects { return &Objects{data: map[orgKey][]byte{}} }

// Keys returns the keys of an organization's objects in order.
func (o *Objects) Keys(org core.OrgID) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var keys []string
	for key := range o.data {
		if key.org == org {
			keys = append(keys, key.name)
		}
	}
	slices.Sort(keys)
	return keys
}

// Connect returns the store as one engine copy sees it.
func (o *Objects) Connect(rt core.Runtime) port.Objects { return objectStore{o, rt} }

type objectStore struct {
	o  *Objects
	rt core.Runtime
}

// Put stores the whole object or nothing: a reader that fails leaves what was there.
func (c objectStore) Put(ctx context.Context, org core.OrgID, key string, r io.Reader) error {
	if org.IsZero() || key == "" {
		return errors.New("fake: an object needs an organization and a key")
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return tell(ctx, c.rt, "objects/Put", func() error {
		c.o.mu.Lock()
		defer c.o.mu.Unlock()
		c.o.data[orgKey{org, key}] = data
		return nil
	})
}

// Get returns an error that wraps port.ErrNoObject when the organization has no object of that key.
func (c objectStore) Get(ctx context.Context, org core.OrgID, key string) (io.ReadCloser, error) {
	return ask(ctx, c.rt, "objects/Get", func() (io.ReadCloser, error) {
		c.o.mu.Lock()
		defer c.o.mu.Unlock()
		data, ok := c.o.data[orgKey{org, key}]
		if !ok {
			return nil, fmt.Errorf("fake: object %s of organization %s: %w", key, org, port.ErrNoObject)
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	})
}

// ErrErased means the keys of an organization are gone for ever, and with them everything sealed under them (S-084). For a
// version of a key it comes together with port.ErrNoKeyVersion.
var ErrErased = errors.New("fake: the organization was erased")

// KeyRing gives each organization its own data keys (FG52, S-084). The keys follow from the organization and the
// version, so that runs can be compared; they protect nothing.
type KeyRing struct {
	mu      sync.Mutex
	current map[core.OrgID]uint32
	erased  map[core.OrgID]bool
}

// NewKeyRing returns a ring in which every organization has the key version 1.
func NewKeyRing() *KeyRing {
	return &KeyRing{current: map[core.OrgID]uint32{}, erased: map[core.OrgID]bool{}}
}

// Rotate gives an organization a new key. The old ones still open what they sealed.
func (k *KeyRing) Rotate(org core.OrgID) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.current[org]++
}

// Erase drops every key of an organization.
func (k *KeyRing) Erase(org core.OrgID) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.erased[org] = true
}

// key returns a version of an organization's key; zero is the current one.
func (k *KeyRing) key(org core.OrgID, version uint32) (uint32, []byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	current := k.current[org] + 1
	if version == 0 {
		version = current
	}
	switch {
	case org.IsZero():
		return 0, nil, errors.New("fake: a data key belongs to an organization")
	case k.erased[org]:
		return 0, nil, ErrErased
	case version > current:
		return 0, nil, fmt.Errorf("%w: organization %s, version %d", port.ErrNoKeyVersion, org, version)
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "fake data key %s %d", org, version))
	return version, sum[:], nil
}

// Connect returns the ring as one engine copy sees it.
func (k *KeyRing) Connect(rt core.Runtime) port.KeyRing { return keyRing{k, rt} }

type keyRing struct {
	k  *KeyRing
	rt core.Runtime
}

func (c keyRing) DataKey(ctx context.Context, org core.OrgID) (uint32, []byte, error) {
	var version uint32
	key, err := ask(ctx, c.rt, "keyring/DataKey", func() (key []byte, err error) {
		version, key, err = c.k.key(org, 0)
		return key, err
	})
	if err != nil {
		return 0, nil, err
	}
	return version, key, nil
}

func (c keyRing) DataKeyVersion(ctx context.Context, org core.OrgID, version uint32) ([]byte, error) {
	return ask(ctx, c.rt, "keyring/DataKeyVersion", func() ([]byte, error) {
		if version == 0 {
			return nil, fmt.Errorf("%w: versions begin at 1", port.ErrNoKeyVersion)
		}
		_, key, err := c.k.key(org, version)
		if errors.Is(err, ErrErased) {
			err = fmt.Errorf("%w: %w", port.ErrNoKeyVersion, err)
		}
		return key, err
	})
}

// Tokens mints the tokens of runs (A1, W62). A token is readable text that names the run and its kind; it opens
// nothing.
type Tokens struct {
	life time.Duration

	mu     sync.Mutex
	minted int
}

// NewTokens returns a mint whose tokens live for life.
func NewTokens(life time.Duration) *Tokens { return &Tokens{life: life} }

// Minted returns how many tokens were asked for.
func (t *Tokens) Minted() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.minted
}

// Connect returns the mint as one engine copy sees it.
func (t *Tokens) Connect(rt core.Runtime) port.Tokens { return tokenMint{t, rt} }

type tokenMint struct {
	t  *Tokens
	rt core.Runtime
}

func (c tokenMint) ForRun(ctx context.Context, rc port.RunContext) ([]byte, time.Time, error) {
	token, err := ask(ctx, c.rt, "tokens/ForRun", func() ([]byte, error) {
		if len(rc.Principal) == 0 {
			return nil, errors.New("fake: a token is made from the principal of the run, and there is none")
		}
		c.t.mu.Lock()
		defer c.t.mu.Unlock()
		c.t.minted++
		return fmt.Appendf(nil, "fake token %d of the %s run %s", c.t.minted, rc.Kind, rc.Run), nil
	})
	if err != nil {
		return nil, time.Time{}, err
	}
	return token, c.rt.Now().Add(c.t.life), nil
}

// Access knows which runs lost their rights (RC93, GR70).
type Access struct {
	mu      sync.Mutex
	taken   map[core.RunID]string
	forced  *port.Rights
	delay   time.Duration
	deaf    bool
	waiting int
}

// NewAccess returns an Access under which every run may act.
func NewAccess() *Access { return &Access{taken: map[core.RunID]string{}} }

// TakeAway ends the rights of a run, for a reason that is not empty.
func (a *Access) TakeAway(run core.RunID, reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.taken[run] = reason
}

// GiveBack lets the run act again.
func (a *Access) GiveBack(run core.RunID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.taken, run)
}

// Force makes every later answer the given one, for every run, until Unforce. With port.RightsNotKnown the fake is a
// host that cannot tell, and what TakeAway and GiveBack noted shows again afterwards.
func (a *Access) Force(may port.Rights) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forced = &may
}

// Unforce ends Force.
func (a *Access) Unforce() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forced = nil
}

// Late makes every later answer come after d. The answer is that of the moment in which it comes. A question whose
// context ends first is answered with port.RightsNotKnown at once.
func (a *Access) Late(d time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.delay = d
}

// Deaf makes late answers take their whole time, also when the context of the question has ended.
func (a *Access) Deaf() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.deaf = true
}

// Waiting returns how many late questions are open.
func (a *Access) Waiting() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.waiting
}

// late waits for the answer of one question, and reports false when its context ended first.
func (a *Access) late(ctx context.Context, rt core.Runtime) bool {
	a.mu.Lock()
	d := a.delay
	if d > 0 {
		a.waiting++
	}
	if a.deaf {
		ctx = context.WithoutCancel(ctx)
	}
	a.mu.Unlock()
	if d <= 0 {
		return true
	}
	err := pause(ctx, rt, d)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.waiting--
	return err == nil
}

// Connect returns the answers as one engine copy has them in memory.
func (a *Access) Connect(rt core.Runtime) port.Access { return accessView{a, rt} }

type accessView struct {
	a  *Access
	rt core.Runtime
}

func (c accessView) StillAllowed(ctx context.Context, rc port.RunContext) (may port.Rights, reason string) {
	c.rt.Point("access/StillAllowed")
	if !c.a.late(ctx, c.rt) {
		return port.RightsNotKnown, "the question was not answered"
	}
	c.a.mu.Lock()
	defer c.a.mu.Unlock()
	if c.a.forced != nil {
		return *c.a.forced, ""
	}
	if reason, taken := c.a.taken[rc.Run]; taken {
		return port.RightsRefused, reason
	}
	return port.RightsAllowed, ""
}

// Memory is a memory that gives memory cores, at once or late (FG25, RC16, RC73). It does not know how long the
// engine waits: a late core comes late.
type Memory struct {
	mu    sync.Mutex
	cores map[orgKey][]byte
	delay time.Duration
	fail  error
	reads int
}

// NewMemory returns a memory that knows nothing.
func NewMemory() *Memory { return &Memory{cores: map[orgKey][]byte{}} }

// Set stores the core of an agent, by the name its manifests have for it.
func (m *Memory) Set(org core.OrgID, agent string, facts []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cores[orgKey{org, agent}] = bytes.Clone(facts)
}

// Late makes every later read take d.
func (m *Memory) Late(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delay = d
}

// Fail makes every later read fail with err; nil ends that.
func (m *Memory) Fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = err
}

// Reads returns how many reads arrived. The engine makes one for each attempt.
func (m *Memory) Reads() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads
}

// Connect returns the memory as one engine copy sees it.
func (m *Memory) Connect(rt core.Runtime) port.MemoryCore { return memoryReader{m, rt} }

type memoryReader struct {
	m  *Memory
	rt core.Runtime
}

// Read returns an empty core for an agent the memory knows nothing about.
func (c memoryReader) Read(ctx context.Context, rc port.RunContext) ([]byte, error) {
	return ask(ctx, c.rt, "memory/Read", func() ([]byte, error) {
		if rc.Manifest.Doc == nil {
			return nil, errors.New("fake: the run has no manifest that names its agent")
		}
		c.m.mu.Lock()
		c.m.reads++
		facts, delay, fail := c.m.cores[orgKey{rc.Org, rc.Manifest.Doc.Agent.ID}], c.m.delay, c.m.fail
		c.m.mu.Unlock()
		if err := pause(ctx, c.rt, delay); err != nil {
			return nil, err
		}
		return bytes.Clone(facts), fail
	})
}

// ErrNoSuchCheck means a rule names a check that nobody set (FG12).
var ErrNoSuchCheck = errors.New("fake: there is no such check")

// Proofs answers the named checks of job definitions (FG12 to FG14).
type Proofs struct {
	mu     sync.Mutex
	checks map[string][]port.ProofResult
	asked  map[orderCheck]int
}

type orderCheck struct {
	order core.OrderID
	check string
}

// NewProofs returns a checker without checks.
func NewProofs() *Proofs {
	return &Proofs{checks: map[string][]port.ProofResult{}, asked: map[orderCheck]int{}}
}

// Set gives a check its answers. Every order gets them in turn and the last one again from then on.
func (p *Proofs) Set(check string, answers ...port.ProofResult) error {
	if check == "" || len(answers) == 0 {
		return errors.New("fake: a check needs a name and an answer")
	}
	for i, a := range answers {
		whole := false
		switch a.State {
		case port.ProofProved:
			whole = a.Evidence.ID != "" && a.Evidence.Kind != 0
		case port.ProofMissing:
			whole = len(a.Points) > 0
		case port.ProofLater:
			whole = a.Later != 0
		}
		if !whole {
			return fmt.Errorf("fake: answer %d of check %s has no state, or lacks what the state needs", i+1, check)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checks[check] = answers
	return nil
}

// Connect returns the checker as one engine copy sees it.
func (p *Proofs) Connect(rt core.Runtime) port.ProofChecker { return proofChecker{p, rt} }

type proofChecker struct {
	p  *Proofs
	rt core.Runtime
}

func (c proofChecker) Check(ctx context.Context, rc port.RunContext, rule port.DoneRule) (port.ProofResult, error) {
	return ask(ctx, c.rt, "proof/Check", func() (port.ProofResult, error) {
		c.p.mu.Lock()
		defer c.p.mu.Unlock()
		answers := c.p.checks[rule.Name]
		if len(answers) == 0 {
			return port.ProofResult{}, fmt.Errorf("%w: %q", ErrNoSuchCheck, rule.Name)
		}
		key := orderCheck{rc.Order, rule.Name}
		n := min(c.p.asked[key], len(answers)-1)
		c.p.asked[key]++
		if a := answers[n]; a.State == port.ProofProved && a.Evidence.Kind != rule.Kind {
			return port.ProofResult{}, fmt.Errorf("fake: check %s proves %s and the order needs %s", rule.Name, a.Evidence.Kind, rule.Kind)
		}
		return answers[n], nil
	})
}

// Tenancy says where the rows of organizations live (T18).
type Tenancy struct {
	shards uint16
	mu     sync.Mutex
	moved  map[core.OrgID]int16
}

// NewTenancy spreads organizations over a number of data shards, at least one.
func NewTenancy(shards int16) *Tenancy {
	return &Tenancy{shards: uint16(max(shards, 1)), moved: map[core.OrgID]int16{}}
}

// Move puts an organization on another shard.
func (t *Tenancy) Move(org core.OrgID, shard int16) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.moved[org] = shard
}

// Connect returns the map as one engine copy has it in memory.
func (t *Tenancy) Connect(rt core.Runtime) port.Tenancy { return tenancyView{t, rt} }

type tenancyView struct {
	t  *Tenancy
	rt core.Runtime
}

func (c tenancyView) DataShard(org core.OrgID) int16 {
	c.rt.Point("tenancy/DataShard")
	c.t.mu.Lock()
	defer c.t.mu.Unlock()
	if shard, ok := c.t.moved[org]; ok {
		return shard
	}
	sum := sha256.Sum256(org[:])
	return int16(binary.BigEndian.Uint16(sum[:]) % c.t.shards)
}

// Live carries live frames to people who watch (FG24).
type Live struct {
	room int

	mu      sync.Mutex
	watched map[core.RunID][][]byte
	dropped int
}

// NewLive returns frames with room for so many of a run that nobody has taken yet, at least one.
func NewLive(room int) *Live {
	return &Live{room: max(room, 1), watched: map[core.RunID][][]byte{}}
}

// Watch begins to watch a run, Leave ends it.
func (l *Live) Watch(run core.RunID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.watched[run]; !ok {
		l.watched[run] = nil
	}
}

// Leave ends the watching of a run and drops what nobody took.
func (l *Live) Leave(run core.RunID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.watched, run)
}

// Take returns the frames that wait and makes room for new ones.
func (l *Live) Take(run core.RunID) [][]byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	frames, ok := l.watched[run]
	if ok {
		l.watched[run] = nil
	}
	return frames
}

// Dropped returns how many frames were lost because nobody watched or there was no room.
func (l *Live) Dropped() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dropped
}

// Connect returns the frames as one engine copy sees them.
func (l *Live) Connect(rt core.Runtime) port.LiveFrames { return liveFrames{l, rt} }

type liveFrames struct {
	l  *Live
	rt core.Runtime
}

func (c liveFrames) Watched(run core.RunID) bool {
	c.rt.Point("live/Watched")
	return c.l.watching(run)
}

func (l *Live) watching(run core.RunID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.watched[run]
	return ok
}

func (c liveFrames) Publish(run core.RunID, frame []byte) {
	c.rt.Point("live/Publish")
	c.l.mu.Lock()
	defer c.l.mu.Unlock()
	frames, ok := c.l.watched[run]
	if !ok || len(frames) >= c.l.room {
		c.l.dropped++
		return
	}
	c.l.watched[run] = append(frames, bytes.Clone(frame))
}

// Records keeps step and timing records (FG53, RC40).
type Records struct {
	mu      sync.Mutex
	steps   []port.StepRecord
	timings []port.TimingRecord
}

// NewRecords returns an empty sink.
func NewRecords() *Records { return &Records{} }

// Steps returns the step records in the order in which they came.
func (r *Records) Steps() []port.StepRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.steps)
}

// Timings returns the timing records in the order in which they came.
func (r *Records) Timings() []port.TimingRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.timings)
}

// Connect returns the sink as one engine copy sees it.
func (r *Records) Connect(rt core.Runtime) port.StepSink { return stepSink{r, rt} }

type stepSink struct {
	r  *Records
	rt core.Runtime
}

func (c stepSink) Step(rec port.StepRecord) {
	c.rt.Point("records/Step")
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	c.r.steps = append(c.r.steps, rec)
}

func (c stepSink) Timing(rec port.TimingRecord) {
	c.rt.Point("records/Timing")
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	c.r.timings = append(c.r.timings, rec)
}

// Updates keeps what people read on a task (S-047, RC87). An order has one entry for each step, call, item and phase:
// written again, also by a second attempt, it replaces the first. An entry of a run that never writes for real is
// refused.
type Updates struct {
	mu      sync.Mutex
	entries []updateRow
}

type updateRow struct {
	org   core.OrgID
	order core.OrderID
	entry port.UpdateEntry
}

// NewUpdates returns an empty list.
func NewUpdates() *Updates { return &Updates{} }

// Of returns the entries of a task in the order in which they were first written.
func (u *Updates) Of(org core.OrgID, task [16]byte) []port.UpdateEntry {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []port.UpdateEntry
	for _, row := range u.entries {
		if row.org == org && row.entry.Task == task {
			out = append(out, row.entry)
		}
	}
	return out
}

// Connect returns the list as one engine copy sees it.
func (u *Updates) Connect(rt core.Runtime) port.Updates { return updateWriter{u, rt} }

type updateWriter struct {
	u  *Updates
	rt core.Runtime
}

func (c updateWriter) Write(ctx context.Context, rc port.RunContext, e port.UpdateEntry) error {
	return tell(ctx, c.rt, "updates/Write", func() error {
		switch {
		case !rc.WritesForReal():
			return errors.New("fake: a run that does not write for real leaves no Updates entry")
		case e.Task == [16]byte{} || e.Task != rc.Task:
			return errors.New("fake: an Updates entry belongs to the task of its run")
		case e.Phase < port.UpdateStart || e.Phase > port.UpdateHostHolds:
			return errors.New("fake: an Updates entry needs its phase")
		case e.Text == "" || strings.ContainsAny(e.Text, "\r\n"):
			return errors.New("fake: an Updates entry is one line of text")
		}
		c.u.mu.Lock()
		defer c.u.mu.Unlock()
		for i, row := range c.u.entries {
			if old := row.entry; row.org == rc.Org && row.order == rc.Order && old.Task == e.Task && old.Step == e.Step &&
				old.Number == e.Number && old.Item == e.Item && old.Phase == e.Phase {
				c.u.entries[i].entry = e
				return nil
			}
		}
		c.u.entries = append(c.u.entries, updateRow{rc.Org, rc.Order, e})
		return nil
	})
}
