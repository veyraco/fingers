package server

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/runstate"
)

// readyFor is how long an answer of the stores counts, so that many probes ask them once.
const readyFor = time.Second

// readiness keeps the last answer of the stores.
type readiness struct {
	mu    sync.Mutex // held while the stores are asked: the other probes wait for the same answer
	asked bool
	at    time.Duration
	why   string
}

// Health serves GET /livez and GET /readyz, on a port of its own and without an identity: they say yes or no and one word.
//
// /livez says that the process answers, and nothing else: a store that is away is no reason to kill a copy whose runs wait.
// /readyz says that the lease can be proved, that both stores answer and that the copy does not end. The path to the models is
// in neither: the engine waits for a provider that is away (RC74), and a restart would not bring it back.
func (s *Server) Health() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) { say(w, http.StatusOK, "ok"+s.notReady(r.Context())) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if why := s.notReady(r.Context()); why != "" {
			say(w, http.StatusOK, why)
			return
		}
		say(w, http.StatusOK, "ok")
	})
	return mux
}

func say(w http.ResponseWriter, status int, word string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(word + "\n"))
}

// notReady returns why the copy is not ready, and nothing when it is.
func (s *Server) notReady(ctx context.Context) string {
	switch {
	case s.isDraining():
		return "draining"
	case !s.d.Keeper.Valid():
		return "lease"
	}
	return s.stores(ctx)
}

// stores asks both stores, at most once in readyFor.
func (s *Server) stores(ctx context.Context) string {
	r := &s.ready
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asked && s.d.RT.Steady()-r.at < readyFor {
		return r.why
	}
	// A probe that gives up must not leave its own end behind as the answer for the others.
	ctx, cancel := s.bounded(context.WithoutCancel(ctx), storeCall)
	defer cancel()
	r.why = ""
	if _, _, err := s.d.State.ShardsOf(ctx, s.d.Copy); err != nil {
		s.d.Log("readiness: run store", err)
		r.why = "run store"
	} else if err := s.d.Journal(ctx); err != nil {
		s.d.Log("readiness: journal store", err)
		r.why = "journal store"
	}
	r.asked, r.at = true, s.d.RT.Steady()
	return r.why
}

// holder returns the lease of the copy that holds a shard, and the epoch of the shard. It is advice.
func (s *Server) holder(ctx context.Context, shard core.RunShard) (runstate.Lease, core.Epoch, error) {
	ctx, cancel := s.bounded(ctx, storeCall)
	defer cancel()
	return s.d.State.HolderOf(ctx, shard)
}
