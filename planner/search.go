package planner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
)

// Result reports a verified incumbent when available. Bound and Gap refer to
// the primary objective only. Closure covers the documented finite model.
type Result struct {
	Resumed   int            `json:"resumedAt,omitempty"`
	Status    string         `json:"status"`
	Strategy  string         `json:"strategy"`
	Objective string         `json:"objective"`
	Bound     int64          `json:"lowerBound"`
	Gap       *int64         `json:"gap,omitempty"`
	Explored  int            `json:"explored"`
	Reasons   map[string]int `json:"rejections,omitempty"`
	Metrics   *Metrics       `json:"metrics,omitempty"`
	Steps     []Step         `json:"steps,omitempty"`
	*Managed  `json:"managed,omitempty"`
	Risk      *Risk `json:"risk,omitempty"`
	path      []decision
}

func (r *Result) reject(reason string) {
	if len(r.Reasons) < 20 || r.Reasons[reason] > 0 {
		r.Reasons[reason]++
	} else {
		r.Reasons["other"]++
	}
}

func expense(m Metrics) int64 {
	if m.Cost != nil {
		return *m.Cost
	}
	return int64(m.Extra)
}

func score(m Metrics, strategy string) [4]int64 {
	if strategy == "resilience" || strategy == "fastest" {
		return [4]int64{int64(m.Minutes), int64(m.Repeat), expense(m), int64(m.Moves)}
	}
	return [4]int64{expense(m), int64(m.Minutes), int64(m.Repeat), int64(m.Moves)}
}

func better(m Metrics, r Result) bool {
	if r.Metrics == nil {
		return true
	}
	left, right := score(m, r.Strategy), score(*r.Metrics, r.Strategy)
	return slices.Compare(left[:], right[:]) < 0
}

// Remaining replacement work cannot run on more than MaxParallel lanes.
// Already billed usage, elapsed time and moves never decrease.
func optimistic(s Snapshot, x state) Metrics {
	longest, total := 0, 0
	for _, n := range x.nodes {
		if n.phase == old {
			longest = max(longest, n.Replace)
			total += n.Replace
		}
	}
	m := x.metrics(s)
	m.Minutes += max(longest, (total+s.MaxParallel-1)/s.MaxParallel)
	return m
}

func newResult(s Snapshot, x state, strategy string) Result {
	objective := "microUSD"
	if !s.priced() {
		objective = "extraNodeMinutes"
	}
	r := Result{Strategy: strategy, Objective: objective, Status: "no-complete-schedule", Reasons: map[string]int{}, Bound: score(optimistic(s, x), strategy)[0]}
	if strategy == "resilience" {
		r.Objective = "failedScenarios"
		r.Bound = 0
	} else if strategy == "fastest" {
		r.Objective = "minutes"
	}
	return r
}

func (r *Result) finish(stop bool) {
	if stop {
		r.Status = "limit-no-incumbent"
	}
	if r.Metrics == nil {
		return
	}
	upper := score(*r.Metrics, r.Strategy)[0]
	if r.Risk != nil {
		upper = int64(r.Risk.Failed)
	}
	if stop {
		r.Status = "verified-incumbent"
	} else {
		r.Status = "optimal-in-model"
		r.Bound = upper
	}
	gap := upper - r.Bound
	r.Gap = &gap
}

// Solve searches until the context or expansion budget is exhausted. Only
// completed, independently replayed solutions are returned as recommendations.
func Solve(ctx context.Context, s Snapshot, strategy string, limit int) (Result, error) {
	if err := s.validate(); err != nil {
		return Result{}, err
	}
	if strategy != "cost" && strategy != "resilience" && strategy != "fastest" {
		return Result{}, errors.New("strategy must be cost, fastest or resilience")
	}
	x, err := initial(s)
	if err != nil {
		return Result{}, err
	}
	if s.Mode != "operator" {
		if strategy == "resilience" {
			return Result{}, errors.New("scenario scoring requires operator mode")
		}
		return managed(ctx, s, x, strategy, limit), nil
	}
	return search(ctx, s, x, strategy, limit), nil
}

func search(ctx context.Context, s Snapshot, start state, strategy string, limit int) Result {
	r := newResult(s, start, strategy)
	stopped := false
	var walk func(state, []decision)
	walk = func(x state, path []decision) {
		if ctx.Err() != nil || r.Explored >= limit {
			stopped = true
			return
		}
		r.Explored++
		bound := optimistic(s, x)
		if bound.Minutes > s.Deadline {
			r.reject("deadline")
			return
		}
		if (r.Risk == nil || r.Risk.Failed == 0) && !better(bound, r) {
			return
		}
		if x.complete() {
			plan := x.steps[len(start.steps):]
			if err := replay(s, start, plan, bound); err != nil {
				r.reject("replay: " + err.Error())
				return
			}
			if strategy == "resilience" {
				risk := Risk{Samples: training}
				for seed := -1; seed >= -training; seed-- {
					if ctx.Err() != nil {
						stopped = true
						return
					}
					if !stress(s, start, path, seed) {
						risk.Failed++
					}
					if r.Risk != nil && (risk.Failed > r.Risk.Failed || (risk.Failed == r.Risk.Failed && !better(bound, r))) {
						return
					}
				}
				r.Risk = &risk
			}
			r.Metrics = &bound
			r.Steps = plan
			r.path = slices.Clone(path)
			return
		}
		eachDecision(s, x, func(d decision) bool {
			if ctx.Err() != nil || r.Explored >= limit {
				stopped = true
				return false
			}
			y, err := x.apply(s, d, predicted)
			if err != nil {
				r.reject(err.Error())
			} else {
				walk(y, append(path, d))
			}
			return !stopped
		})
	}
	walk(start, nil)
	r.finish(stopped)
	return r
}

func eachDecision(s Snapshot, x state, visit func(decision) bool) {
	var targets, offers []int
	if x.pending() {
		if !visit(decision{kind: "settle"}) {
			return
		}
	} else {
		for i, n := range x.nodes {
			if n.phase == active && !visit(decision{kind: "retire", nodes: []int{i}}) {
				return
			}
			if n.phase == old {
				targets = append(targets, i)
			}
		}
		var subsets func([]int, int, int) bool
		subsets = func(batch []int, at, width int) bool {
			if width == 0 {
				return visit(decision{kind: "replace", nodes: slices.Clone(batch)})
			}
			for i := at; i <= len(targets)-width; i++ {
				if !subsets(append(batch, targets[i]), i+1, width-1) {
					return false
				}
			}
			return true
		}
		for width := min(s.MaxParallel, len(targets)); width > 0; width-- {
			if !subsets(nil, 0, width) {
				return
			}
		}
	}
	if x.activeCount() >= s.Quota {
		return
	}
	for i, n := range x.nodes {
		if n.phase == unused {
			offers = append(offers, i)
		}
	}
	slices.SortStableFunc(offers, func(i, j int) int { return cmp.Compare(x.nodes[i].Rent.Start, x.nodes[j].Rent.Start) })
	for _, i := range offers {
		if !visit(decision{kind: "provision", nodes: []int{i}}) {
			return
		}
	}
}

func (x state) check(s Snapshot, start state) error {
	if !x.complete() {
		return errors.New("incomplete operation")
	}
	if x.now > s.Deadline {
		return fmt.Errorf("deadline missed by %d", x.now-s.Deadline)
	}
	return replay(s, start, x.steps[len(start.steps):], x.metrics(s))
}
