package planner

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Observation records a completed batch at a reconciliation boundary.
// Each report includes actual elapsed time and any departures from the
// predicted scheduler and workload readiness. Destinations use replica names.
type Observation struct {
	Action       string            `json:"action"`
	Targets      []string          `json:"targets"`
	Elapsed      int               `json:"elapsedMinutes"`
	Failed       bool              `json:"provisionFailed,omitempty"`
	Delay        map[string]int    `json:"extraReadyMinutes,omitempty"`
	Destinations map[string]string `json:"destinations,omitempty"`
	Arrival      bool              `json:"extraPodArrived,omitempty"`
}

func reconcile(s Snapshot, x state, o Observation) (state, error) {
	if !valid(o.Elapsed, 1, 10080) || !slices.Contains([]string{"provision", "replace", "retire", "settle"}, o.Action) {
		return x, errors.New("report a known action and positive elapsed minutes")
	}
	d := decision{kind: o.Action}
	for _, name := range o.Targets {
		id := slices.IndexFunc(x.nodes, func(n machine) bool { return n.Name == name })
		if id < 0 {
			return x, fmt.Errorf("unknown node %q", name)
		}
		d.nodes = append(d.nodes, id)
	}
	if d.kind == "settle" && (!x.pending() || len(o.Targets) > 0) {
		return x, errors.New("settle needs a pending workload and no targets")
	}
	if o.Failed && (o.Action != "provision" || len(o.Targets) != 1) {
		return x, errors.New("failure requires a single provisioning attempt")
	}
	for _, lag := range o.Delay {
		if !valid(lag, 0, 1440) {
			return x, errors.New("invalid extra readiness delay")
		}
	}
	delay := func(p replica) int { return o.Delay[p.Name] }
	y, err := x.apply(s, d, delay)
	if err != nil {
		return x, err
	}
	if o.Failed {
		if len(o.Destinations)+len(o.Delay) > 0 {
			return x, errors.New("failed provisioning cannot relocate pods")
		}
		y = x.clone()
		y.nodes[d.nodes[0]].phase = failed
		y.now += o.Elapsed
	} else {
		if y.now > x.now+o.Elapsed {
			return x, errors.New("elapsed time cannot satisfy the reported prerequisites")
		}
		moved := map[string]bool{}
		for j := len(x.steps); j < len(y.steps); j++ {
			ev := &y.steps[j]
			if ev.Action != "evict" && ev.Action != "place" {
				continue
			}
			pod := ev.Targets[0]
			moved[pod] = true
			if to, ok := o.Destinations[pod]; ok {
				ev.To = to
				i := slices.IndexFunc(y.pods, func(p replica) bool { return p.Name == pod })
				y.pods[i].Node = to
			}
		}
		for pod := range o.Delay {
			if !moved[pod] {
				return x, fmt.Errorf("no readiness transition for %s", pod)
			}
		}
		for pod := range o.Destinations {
			if !moved[pod] {
				return x, fmt.Errorf("no scheduler transition for %s", pod)
			}
		}
		// Retirement ends billing only at the observed release time.
		if o.Action == "retire" {
			y.nodes[d.nodes[0]].stop = x.now + o.Elapsed
			y.steps[len(y.steps)-1].At = x.now + o.Elapsed
		}
		y.wait(x.now+o.Elapsed, "observed-completion")
		if err := auditPrefix(s, x, y, delay); err != nil {
			return x, err
		}
	}
	if o.Arrival {
		if s.Faults.Extra == nil || len(y.pods) != len(s.Pods) {
			return x, errors.New("arrival must reference one new extraPod")
		}
		y.pods = append(y.pods, replica{Pod: *s.Faults.Extra})
	}
	return y, nil
}

// Replan reconstructs observed state, validates each completed batch and
// solves the remaining operation. Metrics include sunk cost and elapsed time.
func Replan(ctx context.Context, s Snapshot, observations []Observation, strategy string, limit int) (Result, error) {
	if err := s.validate(); err != nil {
		return Result{}, err
	}
	if s.Mode != "operator" || !slices.Contains([]string{"cost", "resilience", "fastest"}, strategy) || !valid(len(observations), 1, 100) {
		return Result{}, errors.New("replanning requires operator mode, a valid strategy and 1..100 observed batches")
	}
	x, err := initial(s)
	if err != nil {
		return Result{}, err
	}
	for i, o := range observations {
		x, err = reconcile(s, x, o)
		if err != nil {
			return Result{}, fmt.Errorf("observation %d: %w", i+1, err)
		}
	}
	r := search(ctx, s, x, strategy, limit)
	r.Resumed = x.now
	return r, nil
}
