package planner

import (
	"context"
	"fmt"
	"slices"
)

// Managed exposes only pool-level controls and aggregate order sensitivity.
// Metrics are from the lexicographically worst verified internal permutation.
type Managed struct {
	Controls  []Policy     `json:"controls,omitempty"`
	Policies  int          `json:"fullyTestedPolicies"`
	Orders    int          `json:"ordersTested"`
	Sensitive int          `json:"orderDependentPolicies"`
	Witness   *Sensitivity `json:"orderDependentExample,omitempty"`
}

// Sensitivity identifies controls rejected because some orders fail.
type Sensitivity struct {
	Controls []Policy `json:"controls"`
	Passed   int      `json:"passed"`
	Failed   int      `json:"failed"`
}

func managed(ctx context.Context, s Snapshot, initial state, strategy string, limit int) Result {
	r := newResult(s, initial, strategy)
	r.Managed = &Managed{}
	byPool := map[string][]int{}
	for i, n := range initial.nodes {
		if n.phase == old {
			byPool[n.Pool] = append(byPool[n.Pool], i)
		}
	}
	stopped := false
	var choose func([]Policy, map[string]bool)
	choose = func(controls []Policy, used map[string]bool) {
		if stopped || ctx.Err() != nil {
			stopped = true
			return
		}
		if len(controls) < len(byPool) {
			for _, p := range s.Policies {
				if used[p.Pool] {
					continue
				}
				used[p.Pool] = true
				choose(append(controls, p), used)
				delete(used, p.Pool)
				if stopped {
					return
				}
			}
			return
		}
		passed, failed := 0, 0
		var worst Metrics
		var enumerate func(int, [][]int)
		enumerate = func(i int, orders [][]int) {
			if stopped {
				return
			}
			if i < len(controls) {
				permutations(slices.Clone(byPool[controls[i].Pool]), func(order []int) {
					enumerate(i+1, append(orders, order))
				})
				return
			}
			if ctx.Err() != nil || r.Explored >= limit {
				stopped = true
				return
			}
			r.Orders++
			r.Explored++
			x, err := runPools(s, initial, controls, orders)
			if err == nil {
				err = x.check(s, initial)
			}
			if err != nil {
				failed++
				r.reject(err.Error())
				return
			}
			m := x.metrics(s)
			a, b := score(m, strategy), score(worst, strategy)
			if passed == 0 || slices.Compare(a[:], b[:]) > 0 {
				worst = m
			}
			passed++
		}
		enumerate(0, nil)
		if stopped {
			return
		}
		r.Policies++
		if failed > 0 {
			if passed > 0 {
				r.Sensitive++
				if r.Witness == nil {
					r.Witness = &Sensitivity{slices.Clone(controls), passed, failed}
				}
			}
			return
		}
		if better(worst, r) {
			r.Metrics = &worst
			r.Controls = slices.Clone(controls)
		}
	}
	choose(nil, map[string]bool{})
	r.finish(stopped)
	return r
}

func permutations(ids []int, visit func([]int)) {
	var permute func(int)
	permute = func(i int) {
		if i == len(ids) {
			visit(ids)
			return
		}
		for j := i; j < len(ids); j++ {
			ids[i], ids[j] = ids[j], ids[i]
			permute(i + 1)
			ids[i], ids[j] = ids[j], ids[i]
		}
	}
	permute(0)
}

func runPools(s Snapshot, x state, controls []Policy, orders [][]int) (state, error) {
	apply := func(d decision) error { var err error; x, err = x.apply(s, d, predicted); return err }
	for i, p := range controls {
		if err := apply(decision{kind: "window", until: p.Start}); err != nil {
			return x, err
		}
		var rented []int
		for j, n := range x.nodes {
			if len(rented) < p.Surge && n.Pool == p.Pool && n.phase == unused {
				if err := apply(decision{kind: "provision", nodes: []int{j}}); err != nil {
					return x, err
				}
				rented = append(rented, j)
			}
		}
		if x.pending() {
			if err := apply(decision{kind: "settle"}); err != nil {
				return x, err
			}
		}
		for batch := range slices.Chunk(orders[i], p.Surge+p.Unavailable) {
			if err := apply(decision{kind: "replace", nodes: batch}); err != nil {
				if p.Blocked == "cordon" {
					return x, fmt.Errorf("cordoned but unupgraded pool %s: %w", p.Pool, err)
				}
				return x, fmt.Errorf("pool %s stopped: %w", p.Pool, err)
			}
		}
		for _, id := range rented {
			if err := apply(decision{kind: "retire", nodes: []int{id}}); err != nil {
				return x, err
			}
		}
	}
	return x, nil
}
