// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

package saving

import (
	"cmp"
	"strings"

	"github.com/veyraco/fingers/port"
)

const (
	// routeMaxShare is the most a pick may cost, as a part of the price of the run's model.
	routeMaxShare = 0.8
	// routeReviewShare is the least a reviewing model may cost, as such a part.
	routeReviewShare = 0.25
	// summaryOutputTokens is the room a model needs for the answer of a summary call.
	summaryOutputTokens = 8192
)

// Model is what routing needs to know about a model (FG26). Its prices are only compared with
// each other; what a call costs is counted elsewhere.
type Model struct {
	Provider string
	ID       string // the provider's name of the model
	Ref      port.ConnectionRef
	// Window and MaxOutput are in tokens.
	Window, MaxOutput int
	Reasoning         bool // the model reasons before it answers
	TakesText         bool
	// InputPrice and OutputPrice are per token, in any one unit. 0 means not known.
	InputPrice, OutputPrice float64
}

// Price returns the price that is compared: three parts input and one part output, because a
// sub-task reads far more than it writes.
func (m *Model) Price() float64 { return (3*m.InputPrice + m.OutputPrice) / 4 }

// vendor returns the part of the name before the slash, on a provider that serves the models
// of several vendors.
func (m *Model) vendor() string {
	if at := strings.IndexByte(m.ID, '/'); at > 0 {
		return m.ID[:at]
	}
	return ""
}

// TaskClass says what a sub-task needs of its model (FG26).
type TaskClass uint8

// The classes of sub-tasks.
const (
	// ClassSummary writes a summary: the cheapest model does.
	ClassSummary TaskClass = 1
	// ClassSearch looks something up: the cheapest model does.
	ClassSearch TaskClass = 2
	// ClassReview checks the work of the run: the strongest model that is still cheaper.
	ClassReview TaskClass = 3
)

// RouteRequest asks for the model of one sub-task (FG26).
type RouteRequest struct {
	Class            TaskClass
	Current          Model
	Candidates       []Model
	MinContextTokens int // the window the sub-task needs
	MinOutputTokens  int // the output it needs
}

// Route picks another model for a sub-task (FG26); ok is false when the current one stays. A
// pick is of the same provider, and of the same vendor where a provider serves several; it has
// the room that is asked for and costs at most 80% of the current model. A review runs on the
// strongest of those, never below 25% of the price, and on a model that reasons when the
// current one does. Every other class runs on the cheapest. Of two models with one price the
// shorter name wins, which is the alias of a dated version, then the later name.
func Route(r RouteRequest) (m Model, ok bool) {
	current := r.Current.Price()
	if !(current > 0) {
		return Model{}, false
	}
	review := r.Class == ClassReview
	best := -1
	for i := range r.Candidates {
		c := &r.Candidates[i]
		price := c.Price()
		switch {
		case c.Provider != r.Current.Provider || c.ID == r.Current.ID:
			continue
		case r.Current.vendor() != "" && c.vendor() != r.Current.vendor():
			continue
		case !c.TakesText || c.Window < r.MinContextTokens || c.MaxOutput < r.MinOutputTokens:
			continue
		case !(price > 0) || price > current*routeMaxShare:
			continue
		case review && (price < current*routeReviewShare || r.Current.Reasoning && !c.Reasoning):
			continue
		}
		if best < 0 || compareModels(c, &r.Candidates[best], review) < 0 {
			best = i
		}
	}
	if best < 0 {
		return Model{}, false
	}
	return r.Candidates[best], true
}

// compareModels orders two models that both fit: the better one is smaller.
func compareModels(a, b *Model, dearest bool) int {
	price := cmp.Compare(a.Price(), b.Price())
	if dearest {
		price = -price
	}
	return cmp.Or(price, cmp.Compare(len(a.ID), len(b.ID)), cmp.Compare(b.ID, a.ID))
}
