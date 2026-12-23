// Package planner schedules maintenance on a finite, normalized snapshot.
// It has no cluster client. Minute zero is the snapshot observation time.
package planner

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// Snapshot contains allocatable capacity after system and DaemonSet reservations.
// A nil price anywhere switches the whole comparison to node-minutes.
type Snapshot struct {
	Mode        string         `json:"mode"`
	Deadline    int            `json:"deadline"`
	MaxParallel int            `json:"maxParallel"`
	Quota       int            `json:"extraQuota"`
	Nodes       []Node         `json:"nodes"`
	Pods        []Pod          `json:"pods"`
	Minimum     map[string]int `json:"minimumReady"`
	Policies    []Policy       `json:"allowedPolicies,omitempty"`
	Faults      Faults         `json:"faults,omitempty"`
}

// Node is an existing machine or one optional single-use rental slot.
type Node struct {
	Name    string  `json:"name"`
	Pool    string  `json:"pool"`
	Zone    string  `json:"zone"`
	Machine string  `json:"machine"`
	CPU     int     `json:"milliCPU"`
	Memory  int     `json:"memoryMiB"`
	Slots   int     `json:"slots"`
	Upgrade bool    `json:"upgrade"`
	Consent bool    `json:"consent"`
	Replace int     `json:"replaceMinutes,omitempty"`
	Rent    *Rental `json:"rental,omitempty"`
}

// Rental bills from request to retirement, including startup and drain.
type Rental struct {
	Start     int  `json:"startMinutes"`
	Increment int  `json:"billingMinutes"`
	Price     *int `json:"microUSDPerMinute,omitempty"`
}

// Pod denotes a logical replica. Zone is a hard selector and also the
// attachment zone for a single-writer volume. Empty node means pending.
type Pod struct {
	Name    string `json:"name"`
	Group   string `json:"group"`
	Node    string `json:"node"`
	CPU     int    `json:"milliCPU"`
	Memory  int    `json:"memoryMiB"`
	Ready   int    `json:"readyMinutes"`
	Pending int    `json:"readyIn,omitempty"`
	Zone    string `json:"zone,omitempty"`
	Claim   string `json:"volume,omitempty"`
	Detach  int    `json:"detachMinutes,omitempty"`
}

// Policy describes a permitted managed-pool operation. Surge slots are
// selected in inventory order within the pool.
type Policy struct {
	Pool        string `json:"pool"`
	Start       int    `json:"earliestMinute"`
	Surge       int    `json:"surge"`
	Unavailable int    `json:"maxUnavailable"`
	Blocked     string `json:"onBlocked,omitempty"`
}

// Faults defines independent, reproducible simulation draws in percent.
type Faults struct {
	Failure int  `json:"provisionFailurePercent"`
	Delay   int  `json:"maxReadyDelay"`
	Demand  int  `json:"demandPercent"`
	Arrival int  `json:"arrivalMinute"`
	Extra   *Pod `json:"extraPod,omitempty"`
}

var identifier = regexp.MustCompile("^[a-z0-9][a-z0-9.-]{0,62}$")

func valid(v, min, max int) bool { return min <= v && v <= max }

func (s Snapshot) priced() bool {
	for _, n := range s.Nodes {
		if n.Rent != nil && n.Rent.Price == nil {
			return false
		}
	}
	return true
}

func (s Snapshot) validate() error {
	if !slices.Contains([]string{"operator", "gke", "aks"}, s.Mode) ||
		!valid(s.Deadline, 1, 10080) || !valid(s.Quota, 0, 8) || !valid(s.MaxParallel, 1, 8) ||
		!valid(len(s.Nodes), 1, 32) || len(s.Pods) > 256 || len(s.Policies) > 12 {
		return errors.New("check mode, deadline (1..10080), parallelism (1..8), extra quota (0..8), nodes (1..32), pods (<=256) and policies (<=12)")
	}
	names := map[string]bool{}
	pools := map[string]int{}
	offers := map[string]int{}
	total := 0
	for _, n := range s.Nodes {
		if names[n.Name] || !identifier.MatchString(n.Name) || !identifier.MatchString(n.Zone) || !identifier.MatchString(n.Pool) || !identifier.MatchString(n.Machine) ||
			!valid(n.CPU, 1, 10000000) || !valid(n.Memory, 1, 100000000) || !valid(n.Slots, 1, 10000) {
			return fmt.Errorf("invalid or duplicate node %q, check identifiers and allocatable resources", n.Name)
		}
		names[n.Name] = true
		if n.Upgrade {
			if n.Rent != nil || !valid(n.Replace, 1, 1440) {
				return fmt.Errorf("invalid upgrade for %s", n.Name)
			}
			pools[n.Pool]++
			total++
		}
		if r := n.Rent; r != nil {
			if !valid(r.Start, 1, 1440) || !valid(r.Increment, 1, 1440) || (r.Price != nil && !valid(*r.Price, 0, 100000000)) {
				return fmt.Errorf("invalid rental for %s", n.Name)
			}
			offers[n.Pool]++
		}
	}
	if total == 0 {
		return errors.New("no nodes marked for upgrade")
	}
	if s.Mode == "operator" && len(s.Policies) > 0 {
		return errors.New("allowedPolicies is for managed mode only")
	}
	if s.Mode != "operator" {
		if total > 6 {
			return errors.New("managed order enumeration supports up to six upgrade targets")
		}
		seen := map[string]bool{}
		for _, p := range s.Policies {
			if pools[p.Pool] == 0 || !valid(p.Start, 0, s.Deadline) || !valid(p.Surge, 0, min(s.Quota, offers[p.Pool])) ||
				!valid(p.Unavailable, 0, s.MaxParallel) || !valid(p.Unavailable+p.Surge, 1, s.MaxParallel) ||
				(s.Mode == "aks" && p.Blocked != "cordon" && p.Blocked != "fail") || (s.Mode == "gke" && p.Blocked != "") {
				return fmt.Errorf("invalid controls for pool %q, check surge inventory and drain behavior", p.Pool)
			}
			seen[p.Pool] = true
		}
		if len(seen) != len(pools) {
			return errors.New("provide permitted controls for every target pool")
		}
	}
	f := s.Faults
	if !valid(f.Failure, 0, 100) || !valid(f.Delay, 0, 1440) || !valid(f.Demand, 0, 100) ||
		!valid(f.Arrival, 0, 10080) || (f.Demand > 0 && f.Extra == nil) || (f.Extra != nil && (f.Extra.Node != "" || f.Extra.Pending != 0)) {
		return errors.New("invalid fault range or extraPod, use a pending arrival without a node")
	}
	pods := slices.Clone(s.Pods)
	if f.Extra != nil {
		pods = append(pods, *f.Extra)
	}
	used, claims := map[string]bool{}, map[string]bool{}
	for _, p := range pods {
		_, hasBudget := s.Minimum[p.Group]
		if used[p.Name] || !identifier.MatchString(p.Name) || !identifier.MatchString(p.Group) || !hasBudget ||
			(p.Zone != "" && !identifier.MatchString(p.Zone)) || !valid(p.CPU, 1, 10000000) || !valid(p.Memory, 1, 100000000) ||
			!valid(p.Ready, 1, 1440) || !valid(p.Pending, 0, 1440) || !valid(p.Detach, 0, 1440) ||
			(p.Node == "" && p.Pending != 0) || (p.Claim == "" && p.Detach > 0) {
			return fmt.Errorf("invalid pod %q, check identifiers, requests, budget and timers", p.Name)
		}
		if p.Claim != "" {
			if !identifier.MatchString(p.Claim) || p.Zone == "" || claims[p.Claim] {
				return fmt.Errorf("volume %q requires one owner and a zone", p.Claim)
			}
			claims[p.Claim] = true
		}
		used[p.Name] = true
	}
	for g, v := range s.Minimum {
		if !identifier.MatchString(g) || !valid(v, 0, len(s.Pods)) {
			return fmt.Errorf("invalid minimumReady for %q", g)
		}
	}
	return nil
}
