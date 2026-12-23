package planner

import (
	"errors"
	"fmt"
	"reflect"
)

// replay consumes the public event stream without calling apply, destination,
// budget or metrics. It independently checks placement, timing and accounting.
func replay(s Snapshot, start state, plan []Step, expected Metrics) error {
	return audit(s, start, plan, expected, true, predicted)
}

func auditPrefix(s Snapshot, start, end state, delay func(replica) int) error {
	return audit(s, start, end.steps[len(start.steps):], end.metrics(s), false, delay)
}

func audit(s Snapshot, start state, plan []Step, expected Metrics, complete bool, delay func(replica) int) error {
	machines := map[string]machine{}
	pods := map[string]replica{}
	cordoned := map[string]bool{}
	live, now, barrier := 0, start.now, start.now
	for _, n := range start.nodes {
		machines[n.Name] = n
		if n.phase == active {
			live++
		}
	}
	for _, p := range start.pods {
		pods[p.Name] = p
	}
	ready := func(group string) int {
		count := 0
		for _, p := range pods {
			if p.Node != "" && p.due <= now && (group == "" || p.Group == group) {
				count++
			}
		}
		return count
	}
	detached := ""
	for _, ev := range plan {
		if ev.At < now || len(ev.Targets) == 0 {
			return errors.New("missing target or reversed clock")
		}
		now = ev.At
		if ev.Action == "wait" {
			continue
		}
		if (now < barrier && ev.Action != "detach") || (detached != "" && ev.Action != "detach") {
			return errors.New("early transition")
		}
		id := ev.Targets[0]
		switch ev.Action {
		case "provision":
			n, ok := machines[id]
			if !ok || n.phase != unused || live >= s.Quota || len(ev.Targets) != 1 || len(cordoned) > 0 {
				return errors.New("illegal rental")
			}
			live++
			n.start = now
			n.phase = active
			machines[id] = n
			barrier = now + n.Rent.Start
		case "cordon":
			if len(ev.Targets) > s.MaxParallel || len(cordoned) > 0 || ready("") != len(pods) {
				return errors.New("batch not ready")
			}
			for _, name := range ev.Targets {
				n := machines[name]
				if !n.Consent || (n.phase != old && n.phase != active) || cordoned[name] {
					return errors.New("invalid cordon")
				}
				cordoned[name] = true
			}
		case "evict", "place":
			p, ok := pods[id]
			if !ok || len(ev.Targets) != 1 {
				return errors.New("unknown replica")
			}
			if ev.Action == "evict" {
				if !cordoned[p.Node] || p.due > now || ready(p.Group) <= s.Minimum[p.Group] {
					return fmt.Errorf("disallowed eviction of %s", id)
				}
				p.moves++
				detached = p.Claim
				barrier = now + p.Detach
				p.due = barrier + p.Ready + delay(p)
			} else {
				if p.Node != "" || len(cordoned) > 0 {
					return errors.New("unexpected placement")
				}
				p.due = now + p.Ready + delay(p)
			}
			n := machines[ev.To]
			if cordoned[ev.To] || (n.phase != active && n.phase != current && n.phase != old) {
				return errors.New("destination unavailable")
			}
			var other []Pod
			for _, r := range pods {
				if r.Node == ev.To {
					other = append(other, r.Pod)
				}
			}
			if !fits(n.Node, other, p.Pod) {
				return fmt.Errorf("scheduler rejected %s on %s", id, ev.To)
			}
			p.Node = ev.To
			pods[id] = p
		case "detach":
			if detached == "" || id != detached || len(ev.Targets) != 1 {
				return errors.New("invalid volume release")
			}
			detached = ""
		case "replace", "retire":
			if ready("") != len(pods) || len(ev.Targets) != len(cordoned) {
				return errors.New("incomplete drain")
			}
			for _, name := range ev.Targets {
				n := machines[name]
				if !cordoned[name] {
					return errors.New("missing cordon")
				}
				for _, p := range pods {
					if p.Node == name {
						return errors.New("occupied source")
					}
				}
				delete(cordoned, name)
				if ev.Action == "replace" {
					if n.phase != old {
						return errors.New("wrong generation")
					}
					n.phase = current
					barrier = max(barrier, now+n.Replace)
				} else {
					if n.phase != active || len(ev.Targets) != 1 {
						return errors.New("invalid retirement")
					}
					n.phase = retired
					n.stop = now
					live--
				}
				machines[name] = n
			}
		default:
			return errors.New("unknown action")
		}
	}
	if len(cordoned) > 0 || now < barrier || detached != "" || (complete && (live != 0 || now > s.Deadline || ready("") != len(pods))) {
		return errors.New("terminal conditions failed")
	}
	var cost int64
	m := Metrics{Minutes: now}
	for _, v := range start.nodes {
		n := machines[v.Name]
		if complete && n.phase == old {
			return errors.New("upgrade missing")
		}
		if n.phase != retired && n.phase != active {
			continue
		}
		duration := n.stop - n.start
		if n.phase == active {
			duration = now - n.start
		}
		quantum := n.Rent.Increment
		bill := duration / quantum * quantum
		if bill < duration {
			bill += quantum
		}
		m.Extra += duration
		m.Usage = append(m.Usage, Usage{n.Name, n.Zone, n.Machine, duration, bill})
		if n.Rent.Price != nil {
			cost += int64(bill) * int64(*n.Rent.Price)
		}
	}
	if s.priced() {
		m.Cost = &cost
	}
	for _, p := range pods {
		m.Moves += p.moves
		if p.moves >= 2 {
			m.Repeat += p.moves - 1
		}
	}
	if !reflect.DeepEqual(expected, m) {
		return errors.New("billing or moves differ")
	}
	return nil
}

// Verify checks a predicted operator schedule against the original snapshot.
func Verify(s Snapshot, plan []Step, expected Metrics) error {
	if err := s.validate(); err != nil {
		return err
	}
	if s.Mode != "operator" {
		return errors.New("node schedules require operator mode")
	}
	x, err := initial(s)
	if err != nil {
		return err
	}
	return replay(s, x, plan, expected)
}
