# Kubernetes Drain Planner

A maintenance window forces a choice between renting temporary workers and waiting for upgraded capacity to come back. In the [three-worker example](examples/recycle.json), allowing three more minutes cut the incremental bill from **400 to 140 micro-USD** at synthetic rates. The cheaper schedule moved one replica twice.

| Deadline | Verified finish | Temporary capacity | Rounded bill |
| --- | ---: | --- | ---: |
| 15 min | No complete schedule | — | — |
| 16 min | 16 min | fast, 16 node-min | 400 µUSD |
| 19 min | 19 min | economy, 19 node-min | 140 µUSD |

The executable reads local JSON and prints a decision. It has no cluster credentials, cloud client or execution mode. The [live eviction drill](evidence/results.md) checked a protected and a permitted drain on a separate three-node kind cluster.

## Try it

Install Go 1.27.5. The first build fetches the Kubernetes scheduler packages and can take several minutes.

```sh
go run . examples/recycle.json
```

Look for `optimal-in-model`, `lowerBound: 140` and `gap: 0`. The schedule rents in the east zone, replaces b and c together, places the volume owner on the upgraded b, and releases the rental after a has returned. Each step names the prerequisite to check.

```text
snapshot ──► placement filters ──► candidate batches ──► independent replay ──► JSON
                    ▲                   │
 observed batches ──┘                   └── scenario scoring for resilience
```

## Decisions

* **Cost** minimizes incremental billing by the deadline. Missing prices switch the entire comparison to extra node-minutes, with usage by machine and zone.
* **Resilience** minimizes failed schedules in 16 fixed stress scenarios. It accounts for demand, startup failures and readiness delays before choosing a plan. The fastest schedule in [window.json](examples/window.json) finished in 15 minutes. Resilience chose 16 minutes and avoided the rental. See the [held-out comparison](evidence/results.md) for what happened under different draws.
* **Managed pools** expose permitted pool controls. A sequence must work for every enumerated internal order. The GKE and AKS modes are models, with no cloud-provider validation.

The planner reuses Kubernetes 1.37 resource and node selector filters. It applies deterministic scoring to the surviving destinations. A successful filter pass alone cannot establish that the real scheduler will make the same choice. Check live readiness, budget, volume attachment and placement before proceeding. Feed observed differences into the next solve.

## Operating guide

[Commands and model](MODEL.md) covers the input contract, replay, observed failures, cost bounds and exclusions. [Evidence](evidence/results.md) includes failure injection, checks against enumeration and the real cluster procedure. Run `bash ci/check.sh` for the offline suite.

A blocked placement usually means insufficient free requests in the required zone. Inspect `rejections`, the candidate rental slots and the effective minimum healthy count. For `limit-no-incumbent`, reduce the scope or increase the time and expansion budgets. A stopped search cannot establish impossibility.

The CLI leaves no application state. Delete any redirected reports you created when finished. The Go toolchain retains its normal module and build caches. The optional kind test removes its own cluster and private configuration on exit.

[MIT license](LICENSE)
