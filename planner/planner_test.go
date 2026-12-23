package planner

import (
	"context"
	"encoding/json"
	"math/bits"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) Snapshot {
	t.Helper()
	raw, err := os.ReadFile("../examples/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var s Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func solve(t *testing.T, s Snapshot, policy string) Result {
	t.Helper()
	r, err := Solve(t.Context(), s, policy, 100000)
	if err != nil {
		t.Fatal(err)
	}
	for reason := range r.Reasons {
		if strings.HasPrefix(reason, "replay:") {
			t.Fatal(reason)
		}
	}
	return r
}

// exhaustive independently enumerates every nonempty node bit mask and
// individual rental transition. It uses no search bounds, decision generator
// or planner scoring. Transition semantics are shared, then replayed again.
func exhaustive(t *testing.T, s Snapshot) *Metrics {
	start, err := initial(s)
	if err != nil {
		t.Fatal(err)
	}
	var best *Metrics
	var enumerate func(state)
	enumerate = func(x state) {
		if x.complete() {
			m := x.metrics(s)
			if x.now > s.Deadline {
				return
			}
			if err := Verify(s, x.steps, m); err != nil {
				t.Fatal(err)
			}
			key := func(m Metrics) []int64 { return []int64{*m.Cost, int64(m.Minutes), int64(m.Repeat), int64(m.Moves)} }
			if best == nil || slices.Compare(key(m), key(*best)) < 0 {
				best = &m
			}
			return
		}
		try := func(d decision) {
			if y, err := x.apply(s, d, predicted); err == nil {
				enumerate(y)
			}
		}
		var oldIDs []int
		for i, n := range x.nodes {
			switch n.phase {
			case old:
				oldIDs = append(oldIDs, i)
			case unused:
				try(decision{kind: "provision", nodes: []int{i}})
			case active:
				try(decision{kind: "retire", nodes: []int{i}})
			}
		}
		if x.pending() {
			try(decision{kind: "settle"})
			return
		}
		for mask := 1; mask < 1<<len(oldIDs); mask++ {
			if bits.OnesCount(uint(mask)) > s.MaxParallel {
				continue
			}
			var batch []int
			for j, id := range oldIDs {
				if mask&(1<<j) > 0 {
					batch = append(batch, id)
				}
			}
			try(decision{kind: "replace", nodes: batch})
		}
	}
	enumerate(start)
	return best
}

func TestExhaustiveReference(t *testing.T) {
	for _, name := range []string{"protected", "released", "recycle", "window"} {
		for _, deadline := range []int{14, 16, 27} {
			s := fixture(t, name)
			s.Deadline = deadline
			want := exhaustive(t, s)
			r := solve(t, s, "cost")
			if (r.Metrics == nil) != (want == nil) {
				t.Fatalf("%s/%d feasibility differs", name, deadline)
			}
			if want != nil && (*r.Metrics.Cost != *want.Cost || r.Metrics.Minutes != want.Minutes || r.Metrics.Repeat != want.Repeat || r.Metrics.Moves != want.Moves || *r.Gap != 0) {
				t.Fatalf("%s/%d got %+v expected %+v", name, deadline, r.Metrics, want)
			}
		}
	}
}

func TestBillingAndBound(t *testing.T) {
	s := fixture(t, "recycle")
	r := solve(t, s, "cost")
	if r.Metrics == nil || *r.Metrics.Cost != 140 || r.Metrics.Minutes != 19 || r.Metrics.Usage[0].Billed != 20 || r.Metrics.Repeat != 1 {
		t.Fatalf("billing or moves: %+v", r)
	}
	limited, err := Solve(t.Context(), s, "cost", 10)
	if err != nil || limited.Status != "verified-incumbent" || limited.Bound > 140 || limited.Gap == nil || *limited.Gap != *limited.Metrics.Cost-limited.Bound {
		t.Fatalf("bad incumbent %+v %v", limited, err)
	}
	if err := Verify(s, limited.Steps, *limited.Metrics); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stopped, err := Solve(ctx, s, "cost", 500)
	if err != nil || stopped.Status != "limit-no-incumbent" || stopped.Metrics != nil {
		t.Fatal("cancelled solve claimed completion")
	}
	s.Nodes[3].Rent.Price = nil
	unknown := solve(t, s, "cost")
	if unknown.Metrics == nil || unknown.Metrics.Cost != nil || unknown.Objective != "extraNodeMinutes" || unknown.Metrics.Usage[0].Zone != "east" {
		t.Fatal("incomplete prices must not produce currency")
	}
}

func TestHardConstraints(t *testing.T) {
	for _, name := range []string{"budget", "consent", "cpu", "memory", "slots", "volume", "quota"} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t, "released")
			switch name {
			case "budget":
				s.Minimum["api"] = 1
			case "consent":
				s.Nodes[0].Consent = false
			case "cpu":
				s.Nodes[1].CPU = 49
			case "memory":
				s.Nodes[1].Memory = 15
			case "slots":
				s.Nodes[1].Slots = 1
				s.Pods = append(s.Pods, Pod{Name: "second", Node: "worker2", Group: "api", CPU: 1, Memory: 1, Ready: 1})
			case "volume":
				s.Pods[0].Zone = "east"
				s.Pods[0].Claim = "disk"
				s.Nodes[1].Zone = "west"
			case "quota":
				s = fixture(t, "recycle")
				s.Quota = 0
			}
			if r := solve(t, s, "cost"); r.Metrics != nil {
				t.Fatalf("unsafe recommendation %+v", r)
			}
		})
	}
}

func TestPendingAndReplayTampering(t *testing.T) {
	s := fixture(t, "released")
	s.Pods[0].Pending = 3
	r := solve(t, s, "cost")
	if r.Metrics == nil || r.Metrics.Minutes != 6 {
		t.Fatalf("pending clock %+v", r)
	}
	altered := *r.Metrics
	altered.Extra++
	if err := Verify(s, r.Steps, altered); err == nil {
		t.Fatal("accepted altered capacity accounting")
	}
	r.Steps[2].To = "worker"
	if err := Verify(s, r.Steps, *r.Metrics); err == nil {
		t.Fatal("accepted cordoned destination")
	}
	s = fixture(t, "recycle")
	r = solve(t, s, "cost")
	index := slices.IndexFunc(r.Steps, func(ev Step) bool { return ev.Action == "detach" })
	if index < 0 {
		t.Fatal("missing volume handoff")
	}
	if err := Verify(s, slices.Delete(r.Steps, index, index+1), *r.Metrics); err == nil {
		t.Fatal("accepted missing release")
	}
	s.Pods[1].Claim = s.Pods[0].Claim
	if _, err := Solve(t.Context(), s, "cost", 200); err == nil {
		t.Fatal("accepted duplicate attachment")
	}
}

func TestManagedOrders(t *testing.T) {
	s := fixture(t, "gke-order")
	r := solve(t, s, "cost")
	if r.Metrics != nil || r.Sensitive != 1 || r.Witness.Passed != 1 || r.Witness.Failed != 1 {
		t.Fatal("unsafe favorable order")
	}
	s.Deadline = 12
	if r := solve(t, s, "cost"); r.Metrics == nil || r.Metrics.Minutes != 12 || len(r.Steps) != 0 || len(r.Controls) != 1 {
		t.Fatalf("invalid managed schedule %+v", r)
	}
	limited, err := Solve(t.Context(), s, "cost", 1)
	if err != nil || limited.Metrics != nil || limited.Status != "limit-no-incumbent" {
		t.Fatal("partially tested policy accepted")
	}
	r = solve(t, fixture(t, "aks-blocked"), "cost")
	if r.Metrics != nil || r.Reasons["cordoned but unupgraded pool workers: budget blocks api"] != 2 {
		t.Fatal("cordon counted as upgrade")
	}
}

func TestRiskChangesDecision(t *testing.T) {
	s := fixture(t, "window")
	fast := solve(t, s, "fastest")
	robust := solve(t, s, "resilience")
	if fast.Metrics.Minutes != 15 || fast.Metrics.Extra == 0 || robust.Metrics.Minutes != 16 || robust.Metrics.Extra != 0 || robust.Risk.Failed != 0 {
		t.Fatal("expected a slower plan that avoids provisioning risk")
	}
	s.Faults = Faults{}
	if r := solve(t, s, "resilience"); r.Metrics.Minutes != 15 {
		t.Fatal("risk-free choice should minimize makespan")
	}
}

func TestObservedReplan(t *testing.T) {
	s := fixture(t, "recycle")
	failed := Observation{Action: "provision", Targets: []string{"economy"}, Elapsed: 4, Failed: true, Arrival: true}
	r, err := Replan(t.Context(), s, []Observation{failed}, "cost", 2000)
	if err != nil || r.Resumed != 4 || r.Metrics == nil || r.Metrics.Usage[0].Name != "fast" || r.Metrics.Minutes != 22 {
		t.Fatalf("unexpected recovery %+v %v", r, err)
	}
	s = fixture(t, "window")
	batch := Observation{Action: "replace", Targets: []string{"a"}, Elapsed: 9, Delay: map[string]int{"api-0": 3}}
	r, err = Replan(t.Context(), s, []Observation{batch}, "cost", 2000)
	if err != nil || r.Metrics == nil || r.Steps[0].At != 9 {
		t.Fatalf("did not incorporate observed delay %+v %v", r, err)
	}
	batch.Destinations = map[string]string{"api-0": "b"}
	if _, err := Replan(t.Context(), s, []Observation{batch}, "cost", 2000); err == nil {
		t.Fatal("accepted overcommit")
	}
}

func TestMatchedTrials(t *testing.T) {
	s := fixture(t, "recycle")
	var a []Trial
	for i := range 2 {
		rows, err := Compare(t.Context(), s, 3, 2, 2000)
		if err != nil || len(rows) != 10 {
			t.Fatal(err)
		}
		for j := range rows {
			rows[j].SolveMicros = 0
			if rows[j].FalseSafe != 0 {
				t.Fatal(rows[j])
			}
		}
		if i > 0 && !reflect.DeepEqual(a, rows) {
			t.Fatal("seed drift")
		}
		a = rows
	}
	if !a[3].Miss || a[3].Replans == 0 || !a[8].Completed {
		t.Fatal("miss or recovery did not reproduce")
	}
}
