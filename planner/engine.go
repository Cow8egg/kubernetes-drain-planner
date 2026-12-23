package planner

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Step is a predicted transition. All prerequisites must be observed before
// proceeding. Only operator mode publishes node-level recommendations.
type Step struct {
	At       int      `json:"minute"`
	Action   string   `json:"action"`
	Targets  []string `json:"targets"`
	To       string   `json:"destination,omitempty"`
	Requires string   `json:"requires"`
}

// Usage itemizes incremental capacity, including overlapping startup.
type Usage struct {
	Name    string `json:"name"`
	Zone    string `json:"zone"`
	Machine string `json:"machine"`
	Minutes int    `json:"minutes"`
	Billed  int    `json:"billedMinutes"`
}

// Metrics includes all replica moves. The first placement of a pending pod
// is not a move. Cost is omitted for incomplete price inventories.
type Metrics struct {
	Minutes int     `json:"minutes"`
	Extra   int     `json:"extraNodeMinutes"`
	Moves   int     `json:"moves"`
	Repeat  int     `json:"repeatMoves"`
	Cost    *int64  `json:"microUSD,omitempty"`
	Usage   []Usage `json:"rentals,omitempty"`
}

type phase uint8

const (
	unused phase = iota
	old
	current
	active
	retired
	failed
)

type machine struct {
	Node
	phase       phase
	start, stop int
}
type replica struct {
	Pod
	due, moves int
}
type state struct {
	now   int
	nodes []machine
	pods  []replica
	steps []Step
}
type decision struct {
	kind  string
	nodes []int
	until int
}

func (x state) clone() state {
	x.nodes = slices.Clone(x.nodes)
	x.pods = slices.Clone(x.pods)
	x.steps = slices.Clip(x.steps)
	return x
}

func (x *state) record(action, pre, to string, names ...string) {
	x.steps = append(x.steps, Step{x.now, action, names, to, pre})
}

func (x *state) wait(t int, names ...string) {
	if t > x.now {
		x.now = t
		x.record("wait", "observe completion and required readiness before continuing", "", names...)
	}
}

func (x state) metrics(s Snapshot) Metrics {
	var m Metrics
	m.Minutes = x.now
	var cost int64
	for _, n := range x.nodes {
		if n.phase != active && n.phase != retired {
			continue
		}
		dt := x.now - n.start
		if n.phase == retired {
			dt = n.stop - n.start
		}
		q := n.Rent.Increment
		billed := (dt + q - 1) / q * q
		m.Usage = append(m.Usage, Usage{n.Name, n.Zone, n.Machine, dt, billed})
		m.Extra += dt
		if n.Rent.Price != nil {
			cost += int64(billed) * int64(*n.Rent.Price)
		}
	}
	for _, p := range x.pods {
		m.Moves += p.moves
		m.Repeat += max(0, p.moves-1)
	}
	if s.priced() {
		m.Cost = &cost
	}
	return m
}

func (x state) hosts(p Pod, n machine) bool {
	if n.phase != current && n.phase != old && n.phase != active {
		return false
	}
	var residents []Pod
	for _, q := range x.pods {
		if q.Node == n.Name {
			residents = append(residents, q.Pod)
		}
	}
	return fits(n.Node, residents, p)
}

// Prefer permanent capacity that will not drain again. Inventory order
// breaks ties. The actual scheduler can break ties differently.
func (x state) destination(p Pod, excluded []string) string {
	for _, stage := range []phase{current, old, active} {
		for _, n := range x.nodes {
			if n.phase == stage && !slices.Contains(excluded, n.Name) && x.hosts(p, n) {
				return n.Name
			}
		}
	}
	return ""
}

func initial(s Snapshot) (state, error) {
	var x state
	for _, n := range s.Nodes {
		stage := current
		if n.Upgrade {
			stage = old
		}
		if n.Rent != nil {
			stage = unused
		}
		x.nodes = append(x.nodes, machine{Node: n, phase: stage})
	}
	ready := map[string]int{}
	for _, p := range s.Pods {
		if p.Node == "" {
			continue
		}
		index := slices.IndexFunc(x.nodes, func(n machine) bool { return n.Name == p.Node })
		if index < 0 || !x.hosts(p, x.nodes[index]) {
			return x, fmt.Errorf("initial placement invalid for %s on %s", p.Name, p.Node)
		}
		x.pods = append(x.pods, replica{Pod: p, due: p.Pending})
		if p.Pending == 0 {
			ready[p.Group]++
		}
	}
	for g, v := range s.Minimum {
		if ready[g] < v {
			return x, fmt.Errorf("minimumReady already violated for %s", g)
		}
	}
	for _, p := range s.Pods {
		if p.Node == "" {
			x.pods = append(x.pods, replica{Pod: p})
		}
	}
	return x, nil
}

func (x state) pending() bool {
	return slices.ContainsFunc(x.pods, func(p replica) bool { return p.Node == "" || p.due > x.now })
}

func (x state) complete() bool {
	return !x.pending() && !slices.ContainsFunc(x.nodes, func(n machine) bool { return n.phase == old || n.phase == active })
}

func (x state) activeCount() int {
	count := 0
	for _, n := range x.nodes {
		if n.phase == active {
			count++
		}
	}
	return count
}

func (x state) budget(group string) (int, int) {
	ready, next := 0, 0
	for _, p := range x.pods {
		if p.Group != group || p.Node == "" {
			continue
		}
		if p.due <= x.now {
			ready++
		} else if next == 0 || p.due < next {
			next = p.due
		}
	}
	return ready, next
}

func (x *state) settle(delay func(replica) int) error {
	end := x.now
	var names []string
	for i, p := range x.pods {
		if p.Node == "" {
			to := x.destination(p.Pod, nil)
			if to == "" {
				return fmt.Errorf("no placement for pending pod %s", p.Name)
			}
			x.record("place", "scheduler confirms fit", to, p.Name)
			x.pods[i].Node = to
			x.pods[i].due = x.now + p.Ready + delay(p)
		}
		end = max(end, x.pods[i].due)
		if x.pods[i].due > x.now {
			names = append(names, p.Name)
		}
	}
	x.wait(end, names...)
	return nil
}

// apply commits to a copy. Failed preflight never leaks a partial drain.
// A wave begins with all sources cordoned. Evictions can overlap only
// while their disruption budgets have spare healthy replicas.
func (x state) apply(s Snapshot, d decision, delay func(replica) int) (state, error) {
	y := x.clone()
	if d.kind == "window" {
		y.wait(d.until, "maintenance-window")
		return y, nil
	}
	if d.kind == "settle" {
		err := y.settle(delay)
		return y, err
	}
	if len(d.nodes) == 0 || len(d.nodes) > s.MaxParallel {
		return x, errors.New("invalid batch width")
	}
	if d.kind == "provision" {
		n := &y.nodes[d.nodes[0]]
		if len(d.nodes) != 1 || n.phase != unused || y.activeCount() >= s.Quota {
			return x, errors.New("quota or rental slot unavailable")
		}
		n.phase = active
		n.start = y.now
		y.record("provision", "quota and offer still available", "", n.Name)
		y.wait(y.now+n.Rent.Start, n.Name)
		return y, nil
	}
	if x.pending() {
		return x, errors.New("pending readiness blocks drain")
	}
	var names []string
	duration := 0
	for _, i := range d.nodes {
		n := y.nodes[i]
		if (d.kind == "replace" && n.phase != old) || (d.kind == "retire" && (n.phase != active || len(d.nodes) != 1)) || slices.Contains(names, n.Name) {
			return x, errors.New("invalid source generation")
		}
		if !n.Consent {
			return x, fmt.Errorf("consent missing for %s", n.Name)
		}
		if d.kind == "replace" {
			duration = max(duration, n.Replace)
		}
		names = append(names, n.Name)
	}
	y.record("cordon", "operator consent and ready destinations", "", names...)
	end := y.now
	var waiting []string
	for i, p := range y.pods {
		if !slices.Contains(names, p.Node) {
			continue
		}
		count, next := y.budget(p.Group)
		if count <= s.Minimum[p.Group] {
			if next == 0 {
				return x, fmt.Errorf("budget blocks %s", p.Group)
			}
			y.wait(next, p.Group)
		}
		to := y.destination(p.Pod, names)
		if to == "" {
			return x, fmt.Errorf("placement blocked for %s draining %s", p.Name, strings.Join(names, ","))
		}
		y.record("evict", fmt.Sprintf("%s has > %d ready and destination fits", p.Group, s.Minimum[p.Group]), to, p.Name)
		if p.Claim != "" {
			y.record("detach", "old attachment released before binding", "", p.Claim)
			y.wait(y.now+p.Detach, p.Claim)
		}
		y.pods[i].Node = to
		y.pods[i].moves++
		y.pods[i].due = y.now + p.Ready + delay(y.pods[i])
		end = max(end, y.pods[i].due)
		waiting = append(waiting, p.Name)
	}
	y.wait(end, waiting...)
	y.record(d.kind, "sources empty and all workloads ready", "", names...)
	y.wait(y.now+duration, names...)
	for _, i := range d.nodes {
		if d.kind == "replace" {
			y.nodes[i].phase = current
		} else {
			y.nodes[i].phase = retired
			y.nodes[i].stop = y.now
		}
	}
	return y, nil
}

func predicted(replica) int { return 0 }
