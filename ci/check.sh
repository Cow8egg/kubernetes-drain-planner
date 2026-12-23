#!/usr/bin/env bash
# Run from the repository root with Go 1.27.5.
set -euo pipefail
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
test -z "$(gofmt -l main*.go planner)"
go mod verify
go mod tidy -diff
go vet ./...
go test -count=1 ./...
go build -o "$scratch/planner" .
"$scratch/planner" examples/recycle.json > "$scratch/decision"
"$scratch/planner" -verify "$scratch/decision" examples/recycle.json
"$scratch/planner" -observe examples/observations.json examples/recycle.json > "$scratch/resumed"
grep -q '"resumedAt": 4' "$scratch/resumed"
"$scratch/planner" -strategy resilience examples/window.json > "$scratch/risk"
grep -q '"failedScenarios": 0' "$scratch/risk"
for blocked in protected gke-order aks-blocked; do
  code=0
  "$scratch/planner" "examples/$blocked.json" > "$scratch/negative" || code=$?
  test "$code" = 1
  grep -q '"no-complete-schedule"' "$scratch/negative"
done
