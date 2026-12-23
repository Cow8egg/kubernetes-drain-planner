# Verification record

Measured 23 December 2026 on Darwin arm64 with Go 1.27.5. Inputs are synthetic. The host also ran other workloads, so solve times are illustrative. No cloud account, prices or production traffic were sampled.

## Kubernetes eviction and placement

Run `bash ci/kind.sh` from the repository root with Docker, kind v0.33.0, kubectl, Go and Python 3. The run used kubectl v1.38.0 locally and a Kubernetes v1.37.0 control plane with two worker nodes. The script creates an isolated cluster with a random name and private configuration, then removes both on exit. Docker access is required only for this test. Never run privileged tests against untrusted changes.

| Check | Observation |
| --- | --- |
| [Protected fixture](../examples/protected.json), minAvailable 1 | No plan. The API denied the eviction with TooManyRequests and the Pod remained Ready. |
| [Released fixture](../examples/released.json), minAvailable 0 | The planner predicted worker2. The policy/v1 eviction returned 201, the original disappeared and a new Pod was scheduled on worker2. |
| Delayed readiness | ContainersReady became True while Ready remained False. Setting the disposable readiness gate restored Ready and the healthy count returned to one. |
| Worker replacement boundary | The drained worker stopped. Its Node object was removed. Restarting the worker resulted in a new Node UID and Ready condition. The replacement Pod remained Ready. |

Both eviction decisions matched, including one approved placement. This checks a single replica with one eligible destination. It exercises the real scheduler, deployment controller, budget controller and eviction API. The workload runs the pause image already bundled in the pinned node image. The test re-registers the same worker container. It cannot validate a provider image upgrade, cloud billing, volume timing, the synthetic duration estimates or a larger false-safe rate.

The kind node image is an external test fixture. A Trivy 0.77.0 scan of the pinned arm64 image on 23 December 2026 reported 387 high and seven critical package findings. These counts include repeated dependencies across bundled binaries. Never reuse this test node as a production base. Use a disposable engine without access to production credentials. The planner itself runs without Docker.

## Exhaustive comparison and failure cases

`go test ./planner -run TestExhaustiveReference -count=1` runs four fixtures against deadlines of 14, 16 and 27 minutes. The reference enumerates source bit masks and all single-slot transitions with no pruning. It shares transition semantics and Kubernetes filters, with independent enumeration, scoring and event replay. All 12 comparisons agreed on feasibility and the objective tuple where feasible. Common errors in shared assumptions remain possible.

The [GKE order test](../examples/gke-order.json) admitted one internal order and missed the deadline by two minutes in the other. The planner withheld the recommendation. In the [two-pool variant](../examples/gke-sequence.json), the empty pool had to go first to finish in ten minutes. The [AKS test](../examples/aks-blocked.json) reported both cordoned outcomes as incomplete.

## Held-out maintenance trials

From the repository root, run the matched comparison with Python 3 and Go.

```sh
GOMAXPROCS=4 go run . -timeout 2m -compare 100 -seed 1 examples/recycle.json | python3 evidence/summary.py
```

All policies see the same 27-minute window, prices, capacity, placements and logical event draws. The workload has two replicas pinned to the east zone, one attached volume and one minimum healthy replica. Each offer has a 20% failure probability. Per-replica readiness delay is uniform over zero through three additional minutes. A 150-millicore pod arrives with probability 40% at the first checkpoint at or after minute five.

Each draw uses a separate PCG stream keyed by seed and logical event. Resilience ranks nominally verified sequences on training seeds −1 through −16. A stress draw counts as failed when the fixed sequence cannot finish, including service delays, failed provisioning and unplaceable demand. The score allows waiting for readiness and settling extra demand. It assumes no rescue by a subsequent solve. This small panel is a design input, with no calibrated probability guarantee.

Evaluation uses seeds 1–100. After a timing change, failed provision or demand arrival, each policy discards stale actions and plans again from the observed state. Serial drains in inventory order. Largest-free chooses the most unused millicores first. Both rent on demand. Fixed surge tunes rental count, initial inventory offset and batch width against nominal cost before evaluation. It chose one economy rental and width one. The solver may change order, batch size and the time of each rental action.

| Policy | False safe | Overrun | Halt | Done | Replans | Finish min | Extra node-min | Moves | µUSD | Solve ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Serial | 0 | 17 | 32 | 51 | 190 | 25.14 | 25.12 | 3.00 | 542.65 | 0.46 |
| Largest free | 0 | 17 | 32 | 51 | 217 | 25.14 | 21.12 | 3.00 | 458.33 | 0.57 |
| Fixed surge | 0 | 15 | 64 | 21 | 160 | 26.43 | 26.24 | 3.00 | 218.81 | 0.33 |
| Cost | 0 | 14 | 12 | 74 | 211 | 24.04 | 23.28 | 3.04 | 234.93 | 7.89 |
| Resilience | 0 | 4 | 3 | 93 | 204 | 22.34 | 22.22 | 3.01 | 439.78 | 110.33 |

A false safe is an issued action that violates a modeled hard constraint during application or independent observed-prefix replay. An overrun crosses the deadline during a batch. A halt means the policy withheld a continuation at or before the deadline. Both count as unfinished maintenance. Replans are totals across all trials. Mean finish, usage, moves and cost cover only successful runs, which differ between policies. Solve time averages cumulative planning and replanning per trial, excluding one-time tuning and initial build time. Raw JSON retains partial usage on failures.

Resilience completed 19 more operations per 100 than the cost objective. It also spent more per successful operation and took more planning time. The comparison does not imply a cost saving across matched completions. Seed 3 illustrates a stale prediction in cost mode. The planned 19-minute schedule ran to minute 28 despite replanning. Seed 13 recovered from the failed economy request and finished at minute 26. In seed 15 both offers failed and cost mode halted.

## Negative checks

Run `python3 ci/mutate.py` from the repository root. Each case copies only the Go module files, planner package and examples to a private temporary directory. The harness requires an assertion failure in the named test and rejects compilation or test-discovery failures. The unchanged package runs once more at the end.

| Temporary defect | Test that failed |
| --- | --- |
| Allow an eviction at the minimum healthy count | HardConstraints/budget |
| Accept a destination without testing resource fit | HardConstraints/cpu |
| Round rental duration down | BillingAndBound |
| Accept a policy with only one passing internal order | ManagedOrders |
| Discard all failed stress draws | RiskChangesDecision |
| Treat failed provisioning as success | ObservedReplan |
| Trust altered usage totals during replay | PendingAndReplayTampering |

All seven changes were detected. The unmodified package passed afterward.

A separate CLI review removed each of the 11 non-wait actions from the 19-minute schedule in turn. Replay rejected all 11 versions and a separate change to the reported bill. Wait entries are explanatory when subsequent timestamps already prove the required delay. A one-state expansion limit returned no incumbent. The observation example resumed at minute four.
