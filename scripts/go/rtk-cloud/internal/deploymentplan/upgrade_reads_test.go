package deploymentplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// No kubeconfig, live manifests, identities or environment store. Exercise
// the executor against an in-memory cluster and a private temporary journal.
type replayBackend struct {
	memoryBackend
	fast                 bool
	probe                retainedProbe
	calls, leases, waits atomic.Int32
	elapsed              map[string]time.Duration
	counts               map[string]int32
	start                time.Time
	initial              int32
}

func (b *replayBackend) UpgradeReadBackend() Backend {
	if b.fast {
		return b
	}
	return nil
}
func (b *replayBackend) RetainedCheckConcurrency() int { return MaxCheckConcurrency }
func (b *replayBackend) DeploymentReady(o Object) bool {
	return b.fast && o["kind"] == "Deployment" && o["status"] != nil
}
func (b *replayBackend) query() {
	b.calls.Add(1)
	b.probe.pause()
}
func (b *replayBackend) Read(ctx context.Context, id string) (Object, error) {
	b.query()
	return b.memoryBackend.Read(ctx, id)
}
func (b *replayBackend) Wait(ctx context.Context, r Resource) error {
	switch r.Desired["kind"] {
	case "Deployment", "StatefulSet", "DaemonSet", "PersistentVolumeClaim", "Job":
		b.query()
		b.waits.Add(1)
	}
	return b.memoryBackend.Wait(ctx, r)
}
func (b *replayBackend) Write(ctx context.Context, action string, o Object, dry bool) (Object, error) {
	b.query()
	v, err := b.memoryBackend.Write(ctx, action, o, dry)
	if !dry && err == nil {
		b.objects[ID(o)]["status"] = Object{"readyReplicas": float64(1)}
	}
	return v, err
}

type replayLease struct {
	ExecutionLease
	b *replayBackend
}

func (b *replayBackend) AcquireExecution(ctx context.Context, p *Plan) (ExecutionLease, error) {
	l, err := b.memoryBackend.AcquireExecution(ctx, p)
	return replayLease{l, b}, err
}
func (l replayLease) Check(ctx context.Context) error {
	l.b.leases.Add(1)
	l.b.query()
	return l.ExecutionLease.Check(ctx)
}
func (b *replayBackend) ExecutionProgress(_ context.Context, _, _ string) {
	b.start = time.Now()
	b.initial = b.calls.Load()
}
func (b *replayBackend) ExecutionProgressResult(_ context.Context, phase, step string, _ bool) {
	b.elapsed[phase+"."+step] += time.Since(b.start)
	b.counts[phase+"."+step] += b.calls.Load() - b.initial
}

type replayRow struct {
	Phase, Kind  string
	Update       bool
	Dependencies []int
}

func replayShape() []replayRow {
	var rows []replayRow
	group := func(phase, kind string, n int) {
		for range n {
			rows = append(rows, replayRow{Phase: phase, Kind: kind})
		}
	}
	group("namespace", "Namespace", 11)
	group("storage", "PersistentVolumeClaim", 13)
	group("bootstrap", "Role", 86)
	group("configuration", "ConfigMap", 232)
	group("configuration", "Deployment", 2)
	group("configuration", "StatefulSet", 2)
	group("migration", "Job", 1)
	group("workload", "CronJob", 1)
	group("workload", "DaemonSet", 1)
	group("workload", "Deployment", 42)
	group("workload", "StatefulSet", 3)
	group("routing", "Ingress", 5)
	for i := 372; i <= 390; i++ {
		rows[i].Update = i != 373
	}
	rows[372].Dependencies = []int{371}
	for _, i := range []int{373, 374, 375, 376, 377, 378, 381, 383, 385, 386, 389, 390} {
		rows[i].Dependencies = []int{371, 372}
	}
	rows[393].Dependencies = []int{392}
	rows[398].Dependencies = []int{359}
	return rows
}

func TestUpgradeReadReplay399(t *testing.T) {
	rows := replayShape()
	// Optional anonymized phase/kind/index data for reproducing a recorded
	// dependency graph. Never pass actual resource bodies or identifiers.
	if raw := os.Getenv("RTK_TEST_UPGRADE_SHAPE"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &rows); err != nil {
			t.Fatal(err)
		}
	}
	if len(rows) != 399 {
		t.Fatal(len(rows))
	}
	var baseline time.Duration
	var oldCalls int32
	for _, fast := range []bool{false, true} {
		root := t.TempDir()
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			b := &replayBackend{fast: fast, elapsed: map[string]time.Duration{}, counts: map[string]int32{}}
			b.objects = map[string]Object{}
			b.probe.delay = 709364666 * time.Nanosecond // median from 5099 kubectl probes
			p := &Plan{Version: 2, Inputs: Inputs{Stack: "video-cloud-dev", Environment: "dev", Operation: "upgrade"}}
			var ids []string
			for i, row := range rows {
				name := fmt.Sprintf("unit-%03d", i)
				desired := Object{"kind": row.Kind, "metadata": Object{"name": name, "namespace": "unit"}, "spec": Object{"replicas": float64(1)}}
				live := Clone(desired)
				Map(live["metadata"])["uid"] = name
				Map(live["metadata"])["resourceVersion"] = "1"
				live["status"] = Object{"readyReplicas": float64(1)}
				r := Resource{ID: ID(desired), Phase: row.Phase, Action: "retain", UID: name, Desired: desired}
				if row.Update {
					r.Action = "update"
					Map(live["spec"])["replicas"] = float64(2)
				}
				r.Baseline = Projection(live)
				for _, j := range row.Dependencies {
					r.Dependencies = append(r.Dependencies, ids[j])
				}
				b.objects[r.ID] = live
				ids = append(ids, r.ID)
				p.Resources = append(p.Resources, r)
			}
			sha := p.SHA256()
			ok := func(context.Context, *Plan) error { return nil }
			inventory := func(context.Context, *Plan) (map[string]Object, error) { return b.objects, nil }
			if err := p.ExecuteUpgrade(t.Context(), b, sha, root, ok, inventory, ok); err != nil {
				t.Fatal(err)
			}
			var j Journal
			if err := json.Unmarshal(retainedEvidenceBytes(t, root, sha)[1], &j); err != nil || !j.Accepted || !slices.Equal(j.Completed, ids) || len(j.Owners) != 399 || len(b.written) != 18 || b.leaseHeld {
				t.Fatal("incomplete or unordered execution", err)
			}
			var elapsed time.Duration
			var queries int32
			for k, v := range b.elapsed {
				if len(k) > 6 && k[len(k)-6:] == ".apply" {
					elapsed += v
					queries += b.counts[k]
				}
			}
			t.Logf("optimized=%v apply=%v calls=%d lease=%d waits=%d peak=%d stages=%v counts=%v", fast, elapsed, queries, b.leases.Load(), b.waits.Load(), b.probe.peak.Load(), b.elapsed, b.counts)
			if !fast {
				baseline = elapsed
				oldCalls = queries
			} else if elapsed >= baseline || queries >= oldCalls || b.probe.peak.Load() > MaxCheckConcurrency || b.probe.active.Load() != 0 || b.leases.Load() < 399 {
				t.Fatal("missing speedup or safety checks")
			}
		})
	}
}

func TestUpgradeWaveBoundaries(t *testing.T) {
	rs := []Resource{{ID: "a", Phase: "configuration", Action: "retain"}, {ID: "b", Phase: "configuration", Action: "retain"}}
	for _, change := range []func(*Resource){
		func(r *Resource) { r.Dependencies = []string{"a"} },
		func(r *Resource) { r.Action = "update" },
		func(r *Resource) { r.Phase = "workload" },
		func(r *Resource) { r.Desired = Object{"kind": "Job"} },
	} {
		wave := slices.Clone(rs)
		change(&wave[1])
		if len(passiveWave(wave, 12)) != 1 {
			t.Fatal("batch crossed a boundary")
		}
	}
}

type lostReadLease struct {
	ExecutionLease
	checks atomic.Int32
}

func (l *lostReadLease) Check(context.Context) error {
	if l.checks.Add(1) >= 2 {
		return errors.New("lost")
	}
	return nil
}
func TestUpgradeWaveLostLease(t *testing.T) {
	p, _, b := retainedChecksFixture()
	if reads, _, err := readRetains(t.Context(), b, &lostReadLease{}, p.Resources[80:82]); err == nil || reads != nil || b.active.Load() != 0 {
		t.Fatal("lost Lease or leaked workers")
	}
}

func TestUpgradeReadGroupCancellation(t *testing.T) {
	p, _, _ := retainedChecksFixture()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var active atomic.Int32
	id, err := readGroup(ctx, p.Resources, 4, func(Resource) error {
		active.Add(1)
		defer active.Add(-1)
		cancel()
		return ctx.Err()
	})
	if id == "" || !errors.Is(err, context.Canceled) || active.Load() != 0 {
		t.Fatal("cancellation lost or worker still running", id, err)
	}
}

func TestUpgradeReadinessStillFenced(t *testing.T) {
	p, j, fixture := retainedChecksFixture()
	r := p.Resources[0]
	live := fixture.live[r.ID]
	live["status"] = Object{"ready": true}
	for _, mode := range []string{"ready", "owner", "status", "spec", "native", "lease"} {
		t.Run(mode, func(t *testing.T) {
			before, after := Clone(live), Clone(live)
			b := &replayBackend{fast: true}
			b.objects = map[string]Object{r.ID: after}
			switch mode {
			case "owner":
				Map(after["metadata"])["uid"] = "replacement"
			case "status":
				delete(after, "status")
			case "spec":
				after["spec"] = Object{"replicas": float64(3)}
			case "native":
				delete(before, "status")
				b.failWait = true
			}
			checks := 0
			err := waitRecordedWorkloadReadiness(t.Context(), b, r, j.Owners[r.ID], before, func(context.Context) error {
				checks++
				if mode == "lease" && checks == 2 {
					return errors.New("lost")
				}
				return nil
			})
			if (err == nil) != (mode == "ready") || (b.waits.Load() == 1) != (mode == "native") || (mode != "native" && checks != 2) {
				t.Fatal(err, b.waits.Load(), checks)
			}
		})
	}
}
