package main

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
)

// maxSlowdown is how much p95 time to first audio may grow over the first step
// before the server counts as full.
const maxSlowdown = 1.2

// stepResult is what one number of concurrent calls did to the server.
type stepResult struct {
	calls, established int
	turns              []turnResult
	serverCPU          float64 // cores in use, averaged over the measurement
	callerCPU          float64 // the same for the load generator
	memory             int64   // peak, bytes
	goroutines         int     // peak
}

func (r stepResult) failed() int {
	n := 0
	for _, t := range r.turns {
		if t.err != nil {
			n++
		}
	}
	return n
}

func (r stepResult) gaps() int {
	n := 0
	for _, t := range r.turns {
		n += t.gaps
	}
	return n
}

// firstAudio is the p-th percentile of time to first audio, or 0 when no turn
// got a reply.
func (r stepResult) firstAudio(p float64) time.Duration {
	var all []time.Duration
	for _, t := range r.turns {
		if t.err == nil {
			all = append(all, t.firstAudio)
		}
	}
	return percentile(all, p)
}

// percentile uses the nearest-rank method.
func percentile(values []time.Duration, p float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	return sorted[max(int(math.Ceil(p/100*float64(len(sorted))))-1, 0)]
}

// held reports whether the server kept up with a step, compared with the first.
func (r stepResult) held(first stepResult) bool {
	return r.established == r.calls && len(r.turns) > 0 && r.failed() == 0 &&
		float64(r.firstAudio(95)) <= maxSlowdown*float64(first.firstAudio(95))
}

// capacity is the last step before the first one the server did not keep up
// with, or 0 when it never did.
func capacity(steps []stepResult) int {
	calls := 0
	for _, s := range steps {
		if !s.held(steps[0]) {
			break
		}
		calls = s.calls
	}
	return calls
}

// printReport writes the steps as a Markdown table, ready to paste into docs.
func printReport(w io.Writer, steps []stepResult) error {
	rows := [][]string{{"calls", "connected", "turns", "failed", "p50 ms", "p95 ms", "p99 ms", "gaps",
		"CPU cores", "RSS MB", "goroutines", "generator cores"}}
	for _, s := range steps {
		rows = append(rows, []string{
			fmt.Sprint(s.calls), fmt.Sprint(s.established), fmt.Sprint(len(s.turns)), fmt.Sprint(s.failed()),
			fmt.Sprint(s.firstAudio(50).Milliseconds()),
			fmt.Sprint(s.firstAudio(95).Milliseconds()),
			fmt.Sprint(s.firstAudio(99).Milliseconds()),
			fmt.Sprint(s.gaps()), fmt.Sprintf("%.2f", s.serverCPU), fmt.Sprint(s.memory >> 20),
			fmt.Sprint(s.goroutines), fmt.Sprintf("%.2f", s.callerCPU),
		})
	}
	var out strings.Builder
	for i, row := range rows {
		for column, cell := range row {
			fmt.Fprintf(&out, "| %*s ", len(rows[0][column]), cell)
		}
		out.WriteString("|\n")
		if i == 0 {
			for _, title := range row {
				out.WriteString("|" + strings.Repeat("-", len(title)+1) + ":")
			}
			out.WriteString("|\n")
		}
	}
	_, err := io.WriteString(w, out.String())
	return err
}
