package core

import (
	"strings"
	"testing"
)

// The numbers are stored in rows, journal entries and events. This test fails when
// one of them moves (FG50, FG11).
func TestStoredNumbersDoNotMove(t *testing.T) {
	numbers := map[string][2]int{
		"EffectReads":              {int(EffectReads), 1},
		"EffectRepeatable":         {int(EffectRepeatable), 2},
		"EffectRepeatableWithKey":  {int(EffectRepeatableWithKey), 3},
		"EffectNotRepeatable":      {int(EffectNotRepeatable), 4},
		"ScopeInside":              {int(ScopeInside), 1},
		"ScopeOutside":             {int(ScopeOutside), 2},
		"PriorityPersonWaiting":    {int(PriorityPersonWaiting), 1},
		"PriorityOrdered":          {int(PriorityOrdered), 2},
		"PriorityBackground":       {int(PriorityBackground), 3},
		"ChangePlanned":            {int(ChangePlanned), 1},
		"ChangeDone":               {int(ChangeDone), 2},
		"ChangeUnknown":            {int(ChangeUnknown), 3},
		"ChangeRefused":            {int(ChangeRefused), 4},
		"ParkApproval":             {int(ParkApproval), 1},
		"ParkAnswer":               {int(ParkAnswer), 2},
		"ParkSubJob":               {int(ParkSubJob), 3},
		"ParkBudgetLease":          {int(ParkBudgetLease), 4},
		"ParkConnectionRemoved":    {int(ParkConnectionRemoved), 5},
		"ParkProviderDown":         {int(ParkProviderDown), 6},
		"ParkUsageQuotaDown":       {int(ParkUsageQuotaDown), 7},
		"ParkNeedsApprovalAgain":   {int(ParkNeedsApprovalAgain), 8},
		"ParkChangeUnknown":        {int(ParkChangeUnknown), 9},
		"ParkIdle":                 {int(ParkIdle), 10},
		"ParkJournalUnavailable":   {int(ParkJournalUnavailable), 11},
		"ParkEmergencyStop":        {int(ParkEmergencyStop), 12},
		"ParkOrganizationMove":     {int(ParkOrganizationMove), 13},
		"ParkServiceDown":          {int(ParkServiceDown), 14},
		"ParkModelConnection":      {int(ParkModelConnection), 15},
		"ParkHostHolds":            {int(ParkHostHolds), 16},
		"ParkEarlierPayment":       {int(ParkEarlierPayment), 17},
		"ParkNoProgress":           {int(ParkNoProgress), 18},
		"ParkHandleUnavailable":    {int(ParkHandleUnavailable), 20},
		"ParkDefinitionUnreadable": {int(ParkDefinitionUnreadable), 21},
		"ParkConversationTooLong":  {int(ParkConversationTooLong), 22},
		"OrderNotReleased":         {int(OrderNotReleased), 1},
		"OrderQueued":              {int(OrderQueued), 2},
		"OrderRunning":             {int(OrderRunning), 3},
		"OrderParked":              {int(OrderParked), 4},
		"OrderWaitingForProof":     {int(OrderWaitingForProof), 5},
		"OrderDone":                {int(OrderDone), 6},
		"OrderNotFinished":         {int(OrderNotFinished), 7},
		"OrderCancelled":           {int(OrderCancelled), 8},
		"OrderKindJob":             {int(OrderKindJob), 1},
		"OrderKindSetup":           {int(OrderKindSetup), 2},
		"OrderKindTrial":           {int(OrderKindTrial), 3},
		"OrderKindAnswer":          {int(OrderKindAnswer), 4},
		"RunKindProduction":        {int(RunKindProduction), 1},
		"RunKindEval":              {int(RunKindEval), 2},
		"RunKindPlayground":        {int(RunKindPlayground), 3},
		"StartedByAgents":          {int(StartedByAgents), 1},
		"StartedByWorkflows":       {int(StartedByWorkflows), 2},
		"StartedByAppRuntime":      {int(StartedByAppRuntime), 3},
		"ProofOutsideEvent":        {int(ProofOutsideEvent), 1},
		"ProofDeliveryOnTime":      {int(ProofDeliveryOnTime), 2},
		"ProofDraftAcceptance":     {int(ProofDraftAcceptance), 3},
		"DueReminder":              {int(DueReminder), 1},
		"DueCloseUnanswered":       {int(DueCloseUnanswered), 2},
		"DueSilentAcceptance":      {int(DueSilentAcceptance), 3},
		"DueProofDeadline":         {int(DueProofDeadline), 4},
		"DueApprovalDeadline":      {int(DueApprovalDeadline), 5},
		"DueNeuralWait":            {int(DueNeuralWait), 6},
		"RunPlaced":                {int(RunPlaced), 1},
		"RunRunning":               {int(RunRunning), 2},
		"RunParked":                {int(RunParked), 3},
		"RunEnded":                 {int(RunEnded), 4},
		"OutcomeFinished":          {int(OutcomeFinished), 1},
		"OutcomeWaitingForProof":   {int(OutcomeWaitingForProof), 2},
		"OutcomeLimit":             {int(OutcomeLimit), 3},
		"OutcomeStopped":           {int(OutcomeStopped), 4},
		"OutcomeFailed":            {int(OutcomeFailed), 5},
		"OutcomeSuperseded":        {int(OutcomeSuperseded), 6},
		"LoopEngine":               {int(LoopEngine), 1},
		"LoopSDK":                  {int(LoopSDK), 2},
		"IntervalParked":           {int(IntervalParked), 1},
		"IntervalEnded":            {int(IntervalEnded), 2},
		"IntervalCrash":            {int(IntervalCrash), 3},
	}
	for name, n := range numbers {
		if n[0] != n[1] {
			t.Errorf("%s = %d, the stored contract says %d", name, n[0], n[1])
		}
	}
}

func TestEveryStoredNumberHasAName(t *testing.T) {
	names := map[string][]string{
		"EffectKind":  {EffectReads.String(), EffectRepeatable.String(), EffectRepeatableWithKey.String(), EffectNotRepeatable.String()},
		"Scope":       {ScopeInside.String(), ScopeOutside.String()},
		"Priority":    {PriorityPersonWaiting.String(), PriorityOrdered.String(), PriorityBackground.String()},
		"ChangeState": {ChangePlanned.String(), ChangeDone.String(), ChangeUnknown.String(), ChangeRefused.String()},
		"OrderKind":   {OrderKindJob.String(), OrderKindSetup.String(), OrderKindTrial.String(), OrderKindAnswer.String()},
		"RunKind":     {RunKindProduction.String(), RunKindEval.String(), RunKindPlayground.String()},
		"StartedBy":   {StartedByAgents.String(), StartedByWorkflows.String(), StartedByAppRuntime.String()},
		"ProofKind":   {ProofOutsideEvent.String(), ProofDeliveryOnTime.String(), ProofDraftAcceptance.String()},
		"RunState":    {RunPlaced.String(), RunRunning.String(), RunParked.String(), RunEnded.String()},
		"LoopKind":    {LoopEngine.String(), LoopSDK.String()},
		"IntervalEnd": {IntervalParked.String(), IntervalEnded.String(), IntervalCrash.String()},
	}
	for r := ParkApproval; r.Valid(); r++ {
		names["ParkReason"] = append(names["ParkReason"], r.String())
	}
	for s := OrderNotReleased; s <= OrderCancelled; s++ {
		names["OrderState"] = append(names["OrderState"], s.String())
	}
	for k := DueReminder; k <= DueNeuralWait; k++ {
		names["DueKind"] = append(names["DueKind"], k.String())
	}
	for o := OutcomeFinished; o <= OutcomeSuperseded; o++ {
		names["Outcome"] = append(names["Outcome"], o.String())
	}
	for kind, list := range names {
		seen := make(map[string]bool)
		for _, name := range list {
			if strings.HasPrefix(name, "unknown(") || name == "" {
				t.Errorf("%s: a stored number has no name: %q", kind, name)
			}
			if seen[name] {
				t.Errorf("%s: the name %q is used twice", kind, name)
			}
			seen[name] = true
		}
	}
	if got := ParkReason(0).String(); got != "unknown(0)" {
		t.Errorf("zero is no park reason, got %q", got)
	}
	if got := (ParkConversationTooLong + 1).String(); got != "unknown(23)" {
		t.Errorf("the number after the last park reason is none, got %q", got)
	}
}

func TestEffectKindRules(t *testing.T) {
	if EffectReads.Changes() {
		t.Error("a reading call counts as a change")
	}
	for _, e := range []EffectKind{EffectRepeatable, EffectRepeatableWithKey, EffectNotRepeatable, 0, 9} {
		if !e.Changes() {
			t.Errorf("effect kind %d does not count as a change; an unknown kind must get a change row", e)
		}
	}
	if EffectKind(0).Valid() || EffectKind(5).Valid() || !EffectNotRepeatable.Valid() {
		t.Error("Valid is wrong")
	}
	for _, s := range []OrderState{OrderDone, OrderNotFinished, OrderCancelled} {
		if !s.Closed() {
			t.Errorf("%s is a final state", s)
		}
	}
	for _, s := range []OrderState{OrderNotReleased, OrderQueued, OrderRunning, OrderParked, OrderWaitingForProof} {
		if s.Closed() {
			t.Errorf("%s is not a final state", s)
		}
	}
}

// Whatever does not say that it moves no money is handled as money: no value, "not known", and a number of a newer version.
func TestWhatMovesMoney(t *testing.T) {
	for m, want := range map[Money]bool{0: true, MoneyNo: false, MoneyYes: true, MoneyNotKnown: true, 9: true} {
		if m.Moves() != want {
			t.Errorf("money %d, %s: moves %v, want %v", m, m, m.Moves(), want)
		}
	}
	if MoneyNo != 1 || MoneyYes != 2 || MoneyNotKnown != 3 {
		t.Error("the stored numbers have moved")
	}
}
