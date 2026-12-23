package planner

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"time"
)

// Trial records actual consumed capacity even when an operation is stopped.
// FalseSafe counts proposed schedules that fail independent replay, including
// the observed prefix checks. Abstentions are reported separately.
type Trial struct {
	Seed         int      `json:"seed"`
	Policy       string   `json:"policy"`
	FalseSafe    int      `json:"falseSafe"`
	Miss         bool     `json:"deadlineMiss"`
	Completed    bool     `json:"completed"`
	Halt         string   `json:"halt,omitempty"`
	Replans      int      `json:"replans"`
	Observations []string `json:"observations,omitempty"`
	SolveMicros  int64    `json:"solveMicroseconds"`
	Metrics      Metrics  `json:"observed"`
}

type fixed struct{ count, width, offset int }

func baseline(s Snapshot, start state, name string, f fixed) ([]decision, bool) {
	var path []decision
	x := start
	push := func(d decision) bool {
		next, err := x.apply(s, d, predicted)
		if err != nil {
			return false
		}
		path = append(path, d)
		x = next
		return true
	}
	rent := func() bool {
		for j := range x.nodes {
			i := (j + f.offset) % len(x.nodes)
			n := x.nodes[i]
			if n.phase == unused {
				return push(decision{kind: "provision", nodes: []int{i}})
			}
		}
		return false
	}
	if name == "fixed-surge" {
		for x.activeCount() < f.count {
			if !rent() {
				return nil, false
			}
		}
	}
	for !x.complete() {
		var ids []int
		for i, n := range x.nodes {
			if n.phase == old {
				ids = append(ids, i)
			}
		}
		var d decision
		switch {
		case x.pending():
			d.kind = "settle"
		case len(ids) == 0:
			id := slices.IndexFunc(x.nodes, func(n machine) bool { return n.phase == active })
			d = decision{kind: "retire", nodes: []int{id}}
		default:
			if name == "largest-free" {
				free := func(i int) int {
					v := x.nodes[i].CPU
					for _, p := range x.pods {
						if p.Node == x.nodes[i].Name {
							v -= p.CPU
						}
					}
					return v
				}
				slices.SortStableFunc(ids, func(a, b int) int { return free(b) - free(a) })
			}
			d = decision{kind: "replace", nodes: ids[:min(f.width, len(ids))]}
		}
		if !push(d) && (name == "fixed-surge" || !rent()) {
			return nil, false
		}
	}
	return path, x.check(s, start) == nil
}

// Tune on the nominal workload only. Trial outcomes are never used to pick
// the integer surge and batch width.
func tune(s Snapshot, x state) fixed {
	choice := fixed{width: 1}
	r := newResult(s, x, "cost")
	for n := 0; n <= s.Quota; n++ {
		for offset, node := range x.nodes {
			if (n == 0 && offset != 0) || (n > 0 && node.phase != unused) {
				continue
			}
			for width := 1; width <= s.MaxParallel; width++ {
				candidate := fixed{n, width, offset}
				path, ok := baseline(s, x, "fixed-surge", candidate)
				if !ok {
					continue
				}
				y := x
				for _, d := range path {
					y, _ = y.apply(s, d, predicted)
				}
				m := y.metrics(s)
				if better(m, r) {
					r.Metrics = &m
					choice = candidate
				}
			}
		}
	}
	return choice
}

func draw(seed int, key string, maxInclusive int) int {
	h := fnv.New64a()
	h.Write([]byte(key))
	return rand.New(rand.NewPCG(uint64(seed), h.Sum64())).IntN(maxInclusive + 1)
}

func trial(ctx context.Context, s Snapshot, start state, policy string, f fixed, seed, limit int) Trial {
	t := Trial{Policy: policy, Seed: seed}
	x := start
	effects := s.Faults
	arrival := draw(seed, "arrival", 99) < effects.Demand
	delay := readyDelay(effects, seed)
	var path []decision
	planned := false
	for {
		if arrival && x.now >= effects.Arrival {
			arrival = false
			x.pods = append(slices.Clone(x.pods), replica{Pod: *effects.Extra})
			t.Observations = append(t.Observations, fmt.Sprintf("minute %d: demand arrived", x.now))
			path = nil
		}
		if x.now > s.Deadline {
			t.Miss = true
			t.Halt = "deadline"
			break
		}
		if x.complete() {
			t.Completed = true
			break
		}
		if len(path) == 0 {
			if planned {
				t.Replans++
			}
			planned = true
			started := time.Now()
			if policy == "cost" || policy == "resilience" {
				r := search(ctx, s, x, policy, limit)
				path = r.path
				if len(path) == 0 {
					t.Halt = r.Status
				}
			} else {
				candidate, ok := baseline(s, x, policy, f)
				if ok {
					path = candidate
				} else {
					t.Halt = "baseline cannot complete within constraints"
				}
			}
			t.SolveMicros += time.Since(started).Microseconds()
			if len(path) == 0 {
				break
			}
		}
		d := path[0]
		path = path[1:]
		if d.kind == "provision" {
			n := x.nodes[d.nodes[0]]
			if draw(seed, "failure/"+n.Name, 99) < effects.Failure {
				x = x.clone()
				x.now += n.Rent.Start
				x.nodes[d.nodes[0]].phase = failed
				t.Observations = append(t.Observations, fmt.Sprintf("minute %d: %s failed", x.now, n.Name))
				path = nil
				continue
			}
		}
		expected, err := x.apply(s, d, predicted)
		if err != nil {
			t.FalseSafe++
			t.Halt = err.Error()
			break
		}
		observed, err := x.apply(s, d, delay)
		if err != nil {
			t.FalseSafe++
			t.Halt = err.Error()
			break
		}
		if err := auditPrefix(s, x, observed, delay); err != nil {
			t.FalseSafe++
			t.Halt = err.Error()
			break
		}
		if observed.now != expected.now || !slices.Equal(observed.pods, expected.pods) {
			t.Observations = append(t.Observations, fmt.Sprintf("minute %d: changed readiness, predicted finish %d", observed.now, expected.now))
			path = nil
		}
		x = observed
	}
	t.Metrics = x.metrics(s)
	if policy == "fixed-surge" {
		t.Policy = fmt.Sprintf("fixed-surge-%d-width-%d-offset-%d", f.count, f.width, f.offset)
	}
	return t
}

// Compare runs matched trials. Shocks are keyed by seed and logical event,
// so changing execution order does not change a replica's delay draw.
func Compare(ctx context.Context, s Snapshot, seed, runs, limit int) ([]Trial, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	if s.Mode != "operator" || !valid(runs, 1, 1000) || !valid(seed, 0, 1000000000) {
		return nil, errors.New("comparison needs operator mode, seed 0..1000000000 and 1..1000 trials")
	}
	start, err := initial(s)
	if err != nil {
		return nil, err
	}
	best := tune(s, start)
	var trials []Trial
	for offset := range runs {
		for _, name := range []string{"serial", "largest-free", "fixed-surge", "cost", "resilience"} {
			f := fixed{width: 1}
			if name == "fixed-surge" {
				f = best
			}
			trials = append(trials, trial(ctx, s, start, name, f, seed+offset, limit))
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}
	return trials, nil
}
