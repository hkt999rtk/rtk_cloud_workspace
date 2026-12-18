package deploymentplan

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

type retainedProbe struct {
	Backend
	live                      map[string]Object
	delay                     time.Duration
	active, peak, gets, waits atomic.Int32
}

func (*retainedProbe) RetainedCheckConcurrency() int { return MaxCheckConcurrency * 2 }

func (b *retainedProbe) pause() {
	n := b.active.Add(1)
	for peak := b.peak.Load(); n > peak && !b.peak.CompareAndSwap(peak, n); peak = b.peak.Load() {
	}
	time.Sleep(b.delay)
	b.active.Add(-1)
}

func (b *retainedProbe) Read(_ context.Context, id string) (Object, error) {
	b.gets.Add(1)
	b.pause()
	return b.live[id], nil
}

func (b *retainedProbe) Wait(_ context.Context, r Resource) error {
	switch r.Desired["kind"] {
	case "Deployment", "StatefulSet", "DaemonSet", "Job", "PersistentVolumeClaim":
		b.waits.Add(1)
		b.pause()
	}
	return nil
}

// Two drift passes only. Each simulated GET, readiness call and inventory
// takes one millisecond. No cluster, execution journal or health checks.
func retainedChecksFixture() (*Plan, Journal, *retainedProbe) {
	p := &Plan{}
	j := Journal{Owners: map[string]string{}}
	backend := &retainedProbe{live: map[string]Object{}, delay: time.Millisecond}
	for _, group := range []struct {
		kind  string
		count int
	}{
		{"Deployment", 44}, {"StatefulSet", 5}, {"DaemonSet", 1}, {"Job", 1}, {"PersistentVolumeClaim", 13}, {"ConfigMap", 335},
	} {
		for i := 0; i < group.count; i++ {
			name := fmt.Sprintf("app-%03d", len(p.Resources))
			desired := Object{"kind": group.kind, "metadata": map[string]any{"namespace": "test", "name": name}}
			live := Clone(desired)
			Map(live["metadata"])["uid"] = name
			r := Resource{ID: ID(desired), UID: name, Action: "retain", Desired: desired, Baseline: Projection(live)}
			p.Resources = append(p.Resources, r)
			j.Owners[r.ID] = name
			backend.live[r.ID] = live
		}
	}
	return p, j, backend
}

func BenchmarkRetainedChecks399(b *testing.B) {
	for _, mode := range []string{"serial", "parallel", "parallel-inventory"} {
		b.Run(mode, func(b *testing.B) {
			p, j, backend := retainedChecksFixture()
			ctx := b.Context()
			b.ResetTimer()
			for i := 0; i < b.N*2; i++ {
				if mode == "serial" {
					time.Sleep(backend.delay)
					if err := p.verifyJournalTarget(ctx, backend, j); err != nil {
						b.Fatal(err)
					}
					continue
				}
				if err := p.waitRetained(ctx, backend); err != nil {
					b.Fatal(err)
				}
				time.Sleep(backend.delay)
				var observed map[string]Object
				if mode == "parallel-inventory" {
					observed = backend.live
				}
				if err := p.checkRetained(ctx, backend, j, observed); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(backend.gets.Load())/float64(b.N), "GET/op")
			b.ReportMetric(float64(backend.waits.Load())/float64(b.N), "wait/op")
			b.ReportMetric(float64(backend.peak.Load()), "peak")
		})
	}
}

func TestRetainedChecks399(t *testing.T) {
	p, j, b := retainedChecksFixture()
	ctx := t.Context()
	if err := p.waitRetained(ctx, b); err != nil {
		t.Fatal(err)
	}
	if b.waits.Load() != 64 || b.peak.Load() <= 1 || b.peak.Load() > MaxCheckConcurrency || b.active.Load() != 0 {
		t.Fatalf("waits=%d peak=%d active=%d", b.waits.Load(), b.peak.Load(), b.active.Load())
	}
	if err := p.checkRetained(ctx, b, j, b.live); err != nil || b.gets.Load() != 0 {
		t.Fatalf("covered: %v, GET=%d", err, b.gets.Load())
	}
	b.peak.Store(0)
	if err := p.checkRetained(ctx, b, j, nil); err != nil || b.gets.Load() != 399 || b.peak.Load() <= 1 || b.peak.Load() > MaxCheckConcurrency || b.active.Load() != 0 {
		t.Fatalf("fallback: %v GET=%d peak=%d active=%d", err, b.gets.Load(), b.peak.Load(), b.active.Load())
	}
	first, last := p.Resources[0].ID, p.Resources[len(p.Resources)-1].ID
	for _, id := range []string{first, last} {
		observed := map[string]Object{}
		for k, v := range b.live {
			observed[k] = v
		}
		observed[id] = nil
		var blocker *Blocker
		if err := p.checkRetained(ctx, b, j, observed); !errors.As(err, &blocker) || blocker.ID != "deployment.drift" || blocker.Resource != id || b.gets.Load() != 399 {
			t.Fatalf("masked drift %s: %v", id, err)
		}
	}
}

func TestRetainedChecksJoin(t *testing.T) {
	p, _, _ := retainedChecksFixture()
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		started := make(chan struct{}, len(p.Resources))
		release := make(chan struct{})
		done := make(chan error, 1)
		var active atomic.Int32
		first := errors.New("first")
		go func() {
			done <- p.parallelChecks(ctx, 2, func(r Resource) error {
				active.Add(1)
				defer active.Add(-1)
				started <- struct{}{}
				if r.ID == p.Resources[0].ID {
					<-release
					return first
				}
				return errors.New("second")
			}, nil)
		}()
		<-started
		<-started
		want := first
		if cancelled {
			cancel()
			want = context.Canceled
		}
		close(release)
		err := <-done
		cancel()
		if !errors.Is(err, want) || active.Load() != 0 || len(started) != 0 {
			t.Fatalf("cancel=%v: %v, active=%d, extra dispatches=%d", cancelled, err, active.Load(), len(started))
		}
	}
}
