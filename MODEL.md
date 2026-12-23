# Planning contract

## Input and commands

Build with `go build -o drain-planner .`. Commands below run from the project root. Add `-h` to see the defaults.

```sh
./drain-planner -deadlines 15,16,19,27 examples/recycle.json
./drain-planner -strategy fastest examples/window.json
./drain-planner -strategy resilience examples/window.json
./drain-planner -observe examples/observations.json examples/recycle.json
./drain-planner -observe examples/delayed.json examples/window.json
./drain-planner -limit 10 examples/recycle.json
```

Exit 0 means the single recommendation verified or the requested report completed. Exit 1 means no single recommendation was returned. Exit 2 indicates invalid input, interrupted comparison, failed verification or another error. The Go tool wraps exit codes, so call the built executable when inspecting status codes. For multiple deadlines inspect each individual result. The total timeout applies to the whole command.

A saved operator decision can be checked in another process. Keep reports private and outside the checkout.

```sh
report=$(mktemp)
./drain-planner examples/recycle.json > "$report"
./drain-planner -verify "$report" examples/recycle.json
rm "$report"
```

Verification reconstructs action legality, readiness barriers, generation, volume handoffs, actual resource fit, terminal conditions and accounting. It checks feasibility of the schedule from minute zero. It does not certify metadata such as prose, search optimality, risk estimates or the origin of the input. Resumed decisions are audited internally against their reconstructed starting state.

## Normalize capacity first

Start with [recycle.json](examples/recycle.json). All times are integer minutes. Keep inputs below 2 MiB. The decoder rejects duplicate keys, unknown or incorrectly capitalized fields and extra JSON documents. Supply unique field names and use the exact spelling shown in the examples. Remove secrets and customer identifiers before export. The command performs no network calls. Standard output includes the supplied identifiers.

| Field | Meaning |
| --- | --- |
| mode, deadline | operator, gke or aks. Deadline spans 1 through 10,080 minutes after observation. |
| maxParallel, extraQuota | 1–8 simultaneous replacements and 0–8 simultaneous rental slots across the inventory. |
| nodes | At most 32 entries. Supply name, pool, zone, machine, milliCPU, memoryMiB and slots. Subtract system and DaemonSet overhead first. |
| upgrade, replaceMinutes | Existing node requiring in-place generation replacement, with positive downtime. An existing node without upgrade remains available. |
| consent | Required to drain a node, including an active rental. Missing consent blocks the transition. |
| rental | Single-use capacity offer with startMinutes, billingMinutes and optional microUSDPerMinute. Supply separate offers for repeated rental opportunities. |
| pods | Up to 256 logical replicas with name, group, node, milliCPU, memoryMiB and positive readyMinutes. Empty node means pending. readyIn describes a bound replica still starting. |
| zone, volume, detachMinutes | Optional hard zone selection. A volume has one owner and a required zone. Its detach completes before rebinding and the readiness timer starts after release. |
| minimumReady | One effective absolute minimum per group. Include a zero where disruptions are unrestricted. A snapshot already below its minimum is rejected. |
| faults | Optional provisionFailurePercent, maxReadyDelay, demandPercent, arrivalMinute and one extraPod to admit. See [the stress protocol](evidence/results.md). |

The engine binds pending replicas or waits for initial readiness before draining. An operator wave cordons a subset of old workers, attempts evictions in replica order, waits until the group has disruption headroom before each eviction, and replaces the sources together after readiness returns. The slowest replacement sets the batch duration. Provisioning and retirement are individual actions. Retirement also drains its occupants. Final state requires every target upgraded, every replica Ready and every rental released.

The model invokes upstream NodeResourcesFit and required node affinity for each candidate and during replay. It prefers current permanent nodes, then old nodes, then rentals in inventory order. The order of pods and nodes therefore matters. Only use snapshots expressible with these constraints. Unsupported behavior includes overlapping disruption budgets, unhealthy eviction exceptions, taints, custom scoring, inter-pod affinity, changing storage topology, preemption, runtime webhooks and external scheduler state. Do not silently drop such constraints.

## Bounds and billing

All candidates share the same deadline and baseline inventory. Existing workers remain billed throughout the common horizon, including in-place downtime. Each rental overlaps this baseline from the start request to observed release, including startup, waits and final drain. Round each duration up separately to a whole billing quantum, then multiply by its own rate. Failed provisioning consumes elapsed time and the offer slot, with no successful allocation charge. Taxes, network fees and additional provider charges are excluded. A provider charging simultaneously for an extra replacement machine requires an explicit rental in this model.

Operator search enumerates all admissible subsets up to maxParallel, rental starts, retirements and readiness barriers. The finite action space has no arbitrary idle periods, alternate tie scoring, partial replacement waves or concurrent provision requests. Cost ties use makespan, repeated moves and total moves. Fastest minimizes makespan first. Resilience ranks scenario failures, makespan, repeated moves, expense and total moves. Each feasible contender must survive event replay.

Branch-and-bound uses accrued charges or capacity and the larger of longest remaining replacement and total remaining work divided by parallelism, rounded up. Future costs, moves and elapsed time cannot decrease. Scenario failures have a zero lower bound until measured for a candidate. Early rejection stops scoring a candidate when failures already rule out improvement. No constraint violation earns a monetary penalty or a feasible nomination.

A completed search reports optimality only inside these assumptions. On interruption the primary lower bound remains the conservative root relaxation. The absolute gap equals the verified incumbent objective less that bound. A zero primary gap on interruption can leave tie-breakers unresolved. With a 10-state limit the recycling fixture returned a verified 240 µUSD incumbent and a 240 µUSD gap. The default limits are 25,000 expansions and 30 seconds. Cancellation is cooperative between expansions and scenario evaluations.

## Reconciliation

Collect completed batches in chronological order from the original snapshot. Each observation is a full provision, settle, replacement wave or retirement. Include targets and actual elapsedMinutes for the entire batch. Use extraReadyMinutes per replica for positive delays and destinations for observed binding differences. A settle has no targets. Supply provisionFailed for a failed startup and extraPodArrived for the single declared demand change. Validate in-flight readiness locally and wait until a boundary is observed. Partial waves and faster-than-modeled prerequisites require a fresh normalized snapshot.

The [startup example](examples/observations.json) consumes four minutes and the economy offer, then admits the pending extra pod. The revised plan uses the fast slot and finishes at minute 22. The [delay example](examples/delayed.json) includes a three-minute late replica. The next wave begins no earlier than minute nine. Invalid reported placement or impossible timing aborts reconciliation. Output contains the remaining actions and cumulative accounting.

## Managed modes

Supply allowedPolicies for each target pool, with earliestMinute, surge and maxUnavailable. For AKS also set onBlocked to fail or cordon. Search permutes the pool sequence, chooses one permitted policy per pool and checks every internal ordering of at most six total targets. The first matching surge slots in inventory order are provisioned at the pool boundary. Wave width equals surge plus maxUnavailable, capped by validation against maxParallel. Release surge capacity before the next pool. This approximation keeps a node-count floor. Explicit placement and readiness checks still apply to every wave.

Only fully tested policies with no failed order can win. The reported metrics come from the worst order under the selected objective. Partially successful policies are flagged with a witness. Cordon records an unupgraded node as an incomplete operation, with no automatic force deletion. The model stops at the first blocker. It does not reproduce subsequent provider retries. Cost and fastest are available here. Stochastic comparisons and event reconciliation require operator mode.
