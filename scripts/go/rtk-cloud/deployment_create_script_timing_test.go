package main

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// The journal can contain nested stages and entries from before this resume.
// Only closed intervals overlapping the measured command are attributable.
func writeIsolatedResumeTiming(out io.Writer, entries []environmentCreateJournalEntry, start, end time.Time) {
	type interval struct{ from, to time.Time }
	var all []interval
	phases := make(map[string][]interval)
	for _, entry := range entries {
		from, to := entry.StartedAt, entry.CompletedAt
		if from.IsZero() || to.IsZero() || entry.Phase == "" {
			continue
		}
		if from.Before(start) {
			from = start
		}
		if to.After(end) {
			to = end
		}
		if !from.Before(to) {
			continue
		}
		span := interval{from, to}
		all = append(all, span)
		phases[entry.Phase] = append(phases[entry.Phase], span)
	}
	covered := func(spans []interval) time.Duration {
		sort.Slice(spans, func(i, j int) bool { return spans[i].from.Before(spans[j].from) })
		var total time.Duration
		last := start
		for _, span := range spans {
			if !span.to.After(last) {
				continue
			}
			if span.from.After(last) {
				last = span.from
			}
			total += span.to.Sub(last)
			last = span.to
		}
		return total
	}
	type phaseTime struct {
		name    string
		elapsed time.Duration
	}
	var ranked []phaseTime
	for name, spans := range phases {
		ranked = append(ranked, phaseTime{name, covered(spans)})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].elapsed == ranked[j].elapsed {
			return ranked[i].name < ranked[j].name
		}
		return ranked[i].elapsed > ranked[j].elapsed
	})
	fmt.Fprintf(out, "isolated resume wall=%s outside completed journal entries=%s", end.Sub(start), end.Sub(start)-covered(all))
	for _, p := range ranked[:min(3, len(ranked))] {
		fmt.Fprintf(out, "\n  %s elapsed=%s journal entries=%d", p.name, p.elapsed, len(phases[p.name]))
	}
}

func TestIsolatedResumeTimingClipsAndMergesJournalIntervals(t *testing.T) {
	start := time.Unix(100, 0)
	entry := func(phase string, from, to int) environmentCreateJournalEntry {
		return environmentCreateJournalEntry{Phase: phase, StartedAt: start.Add(time.Duration(from) * time.Second), CompletedAt: start.Add(time.Duration(to) * time.Second)}
	}
	open := entry("pending", 0, 15)
	open.CompletedAt = time.Time{}
	entries := []environmentCreateJournalEntry{entry("workload", 5, 9), entry("workload", -2, 6), entry("handoff", 7, 11), entry("routing", 14, 20), entry("old", -5, -1), entry("small", 6, 7), open}
	var out strings.Builder
	writeIsolatedResumeTiming(&out, entries, start, start.Add(15*time.Second))
	want := []string{"isolated resume wall=15s outside completed journal entries=3s", "  workload elapsed=9s journal entries=2", "  handoff elapsed=4s journal entries=1", "  routing elapsed=1s journal entries=1"}
	if !slices.Equal(strings.Split(out.String(), "\n"), want) {
		t.Fatal(out.String())
	}
}
