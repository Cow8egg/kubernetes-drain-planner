// Command drain-planner produces JSON decisions from a normalized snapshot.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	strictjson "sigs.k8s.io/json"

	"github.com/Cow8egg/kubernetes-drain-planner/planner"
)

func read(name string, dst any) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	const maxSize = 2 << 20
	b, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return err
	}
	if len(b) > maxSize {
		return errors.New("input exceeds 2 MiB")
	}
	// A repeated budget or consent flag makes a snapshot ambiguous.
	problems, err := strictjson.UnmarshalStrict(b, dst)
	if err != nil {
		return err
	}
	if len(problems) != 0 {
		return problems[0]
	}
	return nil
}

func run() (int, error) {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: drain-planner [flags] snapshot.json\nExample: drain-planner -strategy cost examples/recycle.json\nExit 0 report or verified plan, 1 no schedule, 2 invalid input or failed verification.")
		flag.PrintDefaults()
	}
	strategy := flag.String("strategy", "cost", "objective: cost, fastest or resilience")
	limit := flag.Int("limit", 25000, "maximum state expansions per solve")
	timeout := flag.Duration("timeout", 30*time.Second, "overall search time budget")
	compare := flag.Int("compare", 0, "matched stochastic trials (1..1000), operator only")
	seed := flag.Int("seed", 1, "first comparison seed")
	deadlines := flag.String("deadlines", "", "comma-separated alternative deadlines in minutes")
	observed := flag.String("observe", "", "replan from a JSON array of observed batches")
	verify := flag.String("verify", "", "independently replay an operator result JSON")
	flag.Parse()
	if (*observed != "" && (*verify != "" || *compare != 0 || *deadlines != "")) || flag.NArg() != 1 || *limit < 1 || *limit > 10000000 || *timeout <= 0 || *compare < 0 ||
		(*compare != 0 && (*verify != "" || *deadlines != "")) || (*verify != "" && *deadlines != "") {
		flag.Usage()
		return 2, errors.New("check bounds and select one operation")
	}
	var s planner.Snapshot
	if err := read(flag.Arg(0), &s); err != nil {
		return 2, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if *verify != "" {
		var r planner.Result
		if err := read(*verify, &r); err != nil {
			return 2, err
		}
		if r.Metrics == nil {
			return 2, errors.New("result has no schedule")
		}
		if err := planner.Verify(s, r.Steps, *r.Metrics); err != nil {
			return 2, err
		}
		return 0, encoder.Encode(map[string]bool{"verified": true})
	}
	if *compare != 0 {
		trials, err := planner.Compare(ctx, s, *seed, *compare, *limit)
		if err != nil {
			return 2, err
		}
		return 0, encoder.Encode(trials)
	}
	if *deadlines != "" {
		parts := strings.Split(*deadlines, ",")
		if len(parts) > 32 {
			return 2, errors.New("choose up to 32 deadlines")
		}
		frontier := map[string]planner.Result{}
		for _, d := range parts {
			n, err := strconv.Atoi(d)
			if err != nil {
				return 2, err
			}
			s.Deadline = n
			r, err := planner.Solve(ctx, s, *strategy, *limit)
			if err != nil {
				return 2, err
			}
			frontier[d] = r
		}
		return 0, encoder.Encode(frontier)
	}
	var r planner.Result
	var err error
	if *observed != "" {
		var events []planner.Observation
		if err := read(*observed, &events); err != nil {
			return 2, err
		}
		r, err = planner.Replan(ctx, s, events, *strategy, *limit)
	} else {
		r, err = planner.Solve(ctx, s, *strategy, *limit)
	}
	if err != nil {
		return 2, err
	}
	if err := encoder.Encode(r); err != nil {
		return 2, err
	}
	if r.Metrics == nil {
		return 1, nil
	}
	return 0, nil
}

func main() {
	code, err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 2
	}
	os.Exit(code)
}
