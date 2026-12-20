package deploymentplan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

// Compare the three normal upgrade passes. Both paths pay for the post-health
// inventory and the same PVC waits. The serial adapter exposes no parallelism.
func upgradeChecks399(t testing.TB, mode string) *retainedProbe {
	t.Helper()
	p, j, b := retainedChecksFixture()
	p.Operation = "upgrade"
	ctx := t.Context()
	var backend Backend = b
	if mode == "serial" {
		backend = struct{ Backend }{b}
	}
	if err := p.Verify(ctx, backend); err != nil {
		t.Fatal(err)
	}
	inventory := func(context.Context, *Plan) (map[string]Object, error) {
		time.Sleep(b.delay)
		return b.live, nil
	}
	var snapshot PhaseFence
	if mode == "parallel-inventory" {
		snapshot = inventory
	} else {
		_, _ = inventory(ctx, p)
	}
	if err := p.verify(ctx, backend, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := p.verifyOwners(ctx, backend, j); err != nil {
		t.Fatal(err)
	}
	return b
}

func BenchmarkUpgradeVerification399(b *testing.B) {
	for _, mode := range []string{"serial", "parallel", "parallel-inventory"} {
		b.Run(mode, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				probe := upgradeChecks399(b, mode)
				b.ReportMetric(float64(probe.gets.Load()), "GET/op")
				b.ReportMetric(float64(probe.waits.Load()), "wait/op")
				b.ReportMetric(float64(probe.peak.Load()), "peak")
			}
		})
	}
}

func TestUpgradeVerification399(t *testing.T) {
	b := upgradeChecks399(t, "parallel-inventory")
	if b.gets.Load() != 798 || b.waits.Load() != 26 || b.peak.Load() < 2 || b.peak.Load() > MaxCheckConcurrency || b.active.Load() != 0 {
		t.Fatal("unbounded or missing upgrade checks", b.gets.Load(), b.waits.Load(), b.peak.Load())
	}
	for _, mode := range []string{"missing", "first", "last", "baseline", "drift-after-health", "owner-after-snapshot", "cancel", "fence-error"} {
		t.Run(mode, func(t *testing.T) {
			p, j, b := retainedChecksFixture()
			p.Operation = "upgrade"
			b.delay = 0
			first, last := p.Resources[0].ID, p.Resources[398].ID
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "first" || mode == "last" {
				id := first
				if mode == "last" {
					id = last
				}
				Map(b.live[id]["metadata"])["uid"] = "replacement"
				var failure *Blocker
				if err := p.Verify(ctx, b); !errors.As(err, &failure) || failure.Resource != id {
					t.Fatal("missed drift", err)
				}
				return
			}
			snapshot := func(context.Context, *Plan) (map[string]Object, error) {
				if b.waits.Load() != 13 || b.active.Load() != 0 {
					t.Fatal("inventory before all PVC waits")
				}
				switch mode {
				case "cancel":
					cancel()
				case "fence-error":
					return nil, errors.New("configuration changed")
				case "missing":
					return map[string]Object{first: b.live[first]}, nil
				case "drift-after-health":
					Map(b.live[last]["metadata"])["uid"] = "replacement"
				case "baseline":
					b.live[last]["data"] = map[string]any{"unexpected": "changed"}
				}
				return b.live, nil
			}
			err := p.verify(ctx, b, snapshot)
			switch mode {
			case "missing":
				if err != nil || b.gets.Load() != 398 {
					t.Fatal("missing inventory IDs must be resolved", err, b.gets.Load())
				}
			case "owner-after-snapshot":
				if err != nil {
					t.Fatal(err)
				}
				Map(b.live[last]["metadata"])["uid"] = "replacement"
				var failure *Blocker
				if err = p.verifyOwners(ctx, b, j); !errors.As(err, &failure) || failure.ID != "deployment.ownership" || failure.Resource != last {
					t.Fatal("missed late replacement", err)
				}
			default:
				if err == nil {
					t.Fatal("invalid verification accepted")
				}
			}
		})
	}
}

type upgradeProbe struct {
	*retainedRevalidationBackend
	final   bool
	failure string
}

func (b *upgradeProbe) Read(ctx context.Context, id string) (Object, error) {
	if b.final && b.failure != "" {
		return nil, &Blocker{ID: "deployment.access.resource", Resource: id, Code: b.failure, Cause: "resource read failed"}
	}
	return b.retainedRevalidationBackend.Read(ctx, id)
}

func TestUpgradeOwnerTimeoutRecovery(t *testing.T) {
	for _, mode := range []string{"deadline", "KUBE_TIMEOUT", "KUBE_FORBIDDEN", "changed", "pass"} {
		t.Run(mode, func(t *testing.T) {
			p, base, _, _ := acceptedRetainedFixture(t, "dev")
			b := &upgradeProbe{retainedRevalidationBackend: base}
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			id := p.Resources[0].ID
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			b.progressHook = func(_, step string) {
				if step != "ownership" {
					return
				}
				b.final = true
				switch mode {
				case "deadline":
					<-ctx.Done()
				case "KUBE_TIMEOUT", "KUBE_FORBIDDEN":
					b.failure = mode
				case "changed":
					Map(b.objects[id]["metadata"])["uid"] = "new"
				}
			}
			fences := 0
			inventory := func(context.Context, *Plan) (map[string]Object, error) { fences++; return b.snapshot(), nil }
			ok := func(context.Context, *Plan) error { return nil }
			sha := p.SHA256()
			err := p.ExecuteUpgrade(ctx, b, sha, root, ok, inventory, ok)
			if (err == nil) != (mode == "pass") || !b.final || fences != 2 || b.leaseHeld || len(b.written) > 0 {
				t.Fatalf("unexpected result %v final=%v fences=%d", err, b.final, fences)
			}
			raw := retainedEvidenceBytes(t, root, sha)[1]
			var j Journal
			if json.Unmarshal(raw, &j) != nil || !j.AcceptanceStarted || j.Accepted != (mode == "pass") {
				t.Fatal("invalid journal")
			}
			stage := map[string]string{"deadline": OwnershipDeadline, "KUBE_TIMEOUT": OwnershipReadTimeout}[mode]
			if j.Failed != stage {
				t.Fatalf("stage %q, want %q", j.Failed, stage)
			}
			if stage == "" {
				return
			}
			var blocker *Blocker
			if !errors.As(err, &blocker) || blocker.ID != stage {
				t.Fatal(err)
			}
			if p.CheckRetainedAcceptance(sha, root, RetainedFailure{Digest(j), "deployment.post-deploy"}) == nil {
				t.Fatal("accepted mismatched stage")
			}
			b.failure = ""
			if err := p.ResumeRetainedAcceptance(t.Context(), b, sha, RetainedFailure{Digest(j), stage}, root, ok, inventory, ok); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(retainedEvidenceBytes(t, root, sha)[1], raw) || len(b.written) > 0 || b.leaseHeld {
				t.Fatal("replayed or changed failed attempt")
			}
		})
	}
}

func TestAcceptedUpgradeRequiresTwoFreshInventories(t *testing.T) {
	for _, drift := range []bool{false, true} {
		p, b, root, _ := acceptedRetainedFixture(t, "dev")
		sha := p.SHA256()
		before := retainedEvidenceBytes(t, root, sha)
		checks, health := 0, 0
		inventory := func(context.Context, *Plan) (map[string]Object, error) {
			checks++
			if len(b.waits) != checks {
				t.Fatal("snapshot before readiness")
			}
			return b.snapshot(), nil
		}
		err := p.ExecuteUpgrade(t.Context(), b, sha, root, func(context.Context, *Plan) error { return nil }, inventory, func(context.Context, *Plan) error {
			health++
			if drift {
				Map(b.objects[p.Resources[0].ID]["metadata"])["uid"] = "replaced"
			}
			return nil
		})
		after := retainedEvidenceBytes(t, root, sha)
		if (err != nil) != drift || checks != 2 || health != 1 || len(b.written) != 0 || b.leaseHeld || !bytes.Equal(before[1], after[1]) {
			t.Fatal("invalid retained upgrade outcome", err, checks, health)
		}
	}
}
