package planner

import "fmt"

// Risk measures how often the fixed sequence cannot complete under the
// training draws. The score does not assume future replanning succeeds.
type Risk struct {
	Samples int `json:"trainingScenarios"`
	Failed  int `json:"failedScenarios"`
}

const training = 16

func readyDelay(f Faults, seed int) func(replica) int {
	return func(p replica) int { return draw(seed, fmt.Sprintf("ready/%s/%d", p.Name, p.moves), f.Delay) }
}

// Training uses negative seeds. Holdout comparisons require nonnegative seeds.
// All candidates see the same offer, replica and arrival draws.
func stress(s Snapshot, start state, path []decision, seed int) bool {
	x := start
	f := s.Faults
	delay := readyDelay(f, seed)
	arrival := len(x.pods) == len(s.Pods) && (x.now == 0 || x.now < f.Arrival) && draw(seed, "arrival", 99) < f.Demand
	for i := 0; i <= len(path); i++ {
		if x.now > s.Deadline {
			return false
		}
		if arrival && x.now >= f.Arrival {
			arrival = false
			x = x.clone()
			x.pods = append(x.pods, replica{Pod: *f.Extra})
			if err := x.settle(delay); err != nil {
				return false
			}
		}
		if i == len(path) {
			break
		}
		d := path[i]
		if d.kind == "provision" && draw(seed, "failure/"+x.nodes[d.nodes[0]].Name, 99) < f.Failure {
			return false
		}
		var err error
		x, err = x.apply(s, d, delay)
		if err != nil {
			return false
		}
	}
	return x.complete() && x.now <= s.Deadline
}
