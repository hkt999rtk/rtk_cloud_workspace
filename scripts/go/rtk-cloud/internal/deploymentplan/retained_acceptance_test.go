package deploymentplan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResumeRetainedAcceptance(t *testing.T) {
	for _, mode := range []string{"399", "missing", "not-started", "partial", "owner", "replaced", "changed", "late-drift", "health-failed", "cleanup", "lost-lease", "cancel", "in-flight", "wrong-step", "already-accepted", "unreviewed", "journal-changed", "inputs", "normal-execution", "update", "order"} {
		t.Run(mode, func(t *testing.T) {
			p, b, root, j := acceptedRetainedFixture(t, "dev")
			j.Accepted = false
			j.Failed = "deployment.post-deploy"
			original := p.Resources[0]
			if mode == "399" || mode == "order" {
				for i := 1; i < 399; i++ {
					name := fmt.Sprintf("app-%03d", i)
					r := original
					r.UID = name
					r.Desired = Clone(original.Desired)
					r.Baseline = Clone(original.Baseline)
					Map(r.Desired["metadata"])["name"] = name
					r.ID = ID(r.Desired)
					live := Clone(b.objects[original.ID])
					Map(live["metadata"])["name"] = name
					Map(live["metadata"])["uid"] = name
					r.Baseline = Projection(live)
					b.objects[r.ID] = live
					p.Resources = append(p.Resources, r)
					j.Completed = append(j.Completed, r.ID)
					j.Owners[r.ID] = r.UID
				}
			}
			if mode == "update" {
				p.Resources[0].Action = "update"
			}
			sha := p.SHA256()
			dir := filepath.Join(root, "deployment", "rollback", sha)
			if j.PlanSHA256 != sha {
				j.PlanSHA256 = sha
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := writeExclusiveJSON(filepath.Join(dir, "plan.json"), p); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "not-started":
				j.AcceptanceStarted = false
			case "order":
				j.Completed[0], j.Completed[1] = j.Completed[1], j.Completed[0]
			case "partial":
				j.Completed = nil
			case "owner":
				j.Owners[original.ID] = "foreign"
			case "changed":
				b.drift = true
			case "replaced":
				Map(b.objects[original.ID]["metadata"])["uid"] = "foreign"
			case "cleanup":
				b.releaseErr = errors.New("release")
			case "lost-lease":
				b.leaseErr = errors.New("lease")
			case "in-flight":
				j.InFlight = original.ID
			case "wrong-step":
				j.Failed = original.ID
			case "already-accepted":
				j.Accepted = true
				j.Failed = ""
			}
			if err := saveJournal(dir, j); err != nil {
				t.Fatal(err)
			}
			before := retainedEvidenceBytes(t, root, sha)
			jsha := Digest(j)
			if mode == "unreviewed" {
				jsha = Digest("other")
			}
			if mode == "missing" {
				if err := os.Remove(filepath.Join(dir, "journal.json")); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			check := func(context.Context, *Plan) error {
				if mode == "inputs" {
					return errors.New("identity changed")
				}
				return nil
			}
			accept := func(context.Context, *Plan) error {
				calls++
				switch mode {
				case "health-failed":
					return errors.New("probe failed")
				case "late-drift":
					b.drift = true
				case "journal-changed":
					j.Failed = "changed"
					return saveJournal(dir, j)
				case "cancel":
					cancel()
				}
				return nil
			}
			var err error
			if mode == "normal-execution" {
				err = p.Execute(ctx, b, sha, root, check, check, accept)
			} else {
				err = p.ResumeRetainedAcceptance(ctx, b, sha, RetainedFailure{jsha, "deployment.post-deploy"}, root, check, func(ctx context.Context, plan *Plan) (map[string]Object, error) { return nil, check(ctx, plan) }, accept)
			}
			if (err == nil) != (mode == "399") {
				t.Fatalf("outcome: %v", err)
			}
			want := 0
			switch mode {
			case "399", "health-failed", "late-drift", "cleanup", "journal-changed", "cancel":
				want = 1
			}
			if calls != want || len(b.written) != 0 || len(b.dry) != 0 {
				t.Fatalf("health calls %d writes %d dry %d err %v", calls, len(b.written), len(b.dry), err)
			}
			if mode == "399" && (len(b.waits) != 798 || len(b.reads) != 798) {
				t.Fatalf("incomplete verification %d %d", len(b.waits), len(b.reads))
			}
			if mode != "missing" && mode != "journal-changed" && !reflect.DeepEqual(before, retainedEvidenceBytes(t, root, sha)) {
				t.Fatal("overwrote the original evidence")
			}
		})
	}
}

func TestRetainedAcceptanceFreshInventory(t *testing.T) {
	for _, mode := range []string{"pass", "missing", "pre-owner", "post-owner", "post-baseline", "post-error"} {
		t.Run(mode, func(t *testing.T) {
			p, b, root, j := acceptedRetainedFixture(t, "dev")
			j.Accepted = false
			j.Failed = "deployment.post-deploy"
			sha := p.SHA256()
			if err := saveJournal(filepath.Join(root, "deployment", "rollback", sha), j); err != nil {
				t.Fatal(err)
			}
			id := p.Resources[0].ID
			fences, accepted := 0, false
			qualified := false
			qualify := func(context.Context, *Plan) error {
				if qualified || b.leaseHeld || len(b.waits) != 0 {
					t.Fatal("qualification must precede the Lease")
				}
				qualified = true
				return nil
			}
			inventory := func(context.Context, *Plan) (map[string]Object, error) {
				fences++
				if !qualified || !b.leaseHeld || len(b.waits) != fences || accepted != (fences == 2) {
					t.Fatalf("fence %d waits=%d accepted=%v", fences, len(b.waits), accepted)
				}
				obj := Clone(b.objects[id])
				if mode == "pre-owner" && fences == 1 || mode == "post-owner" && fences == 2 {
					Map(obj["metadata"])["uid"] = "replaced"
				}
				if mode == "post-baseline" && fences == 2 {
					Map(obj["metadata"])["annotations"] = map[string]any{"unplanned": "true"}
				}
				if mode == "post-error" && fences == 2 {
					return nil, errors.New("inventory unavailable")
				}
				if mode == "missing" {
					return map[string]Object{}, nil
				}
				return map[string]Object{id: obj}, nil
			}
			accept := func(context.Context, *Plan) error {
				if fences != 1 || accepted {
					t.Fatal("missing pre-acceptance verification")
				}
				accepted = true
				return nil
			}
			err := p.ResumeRetainedAcceptance(t.Context(), b, sha, RetainedFailure{Digest(j), "deployment.post-deploy"}, root, qualify, inventory, accept)
			wantFences, wantGets := 2, 0
			if mode == "pre-owner" {
				wantFences = 1
			}
			if mode == "missing" {
				wantGets = 2
			}
			if (err == nil) != (mode == "pass" || mode == "missing") || fences != wantFences || len(b.reads) != wantGets || accepted != (mode != "pre-owner") {
				t.Fatalf("err=%v fences=%d gets=%d accepted=%v", err, fences, len(b.reads), accepted)
			}
			if err != nil && mode != "post-error" {
				var blocker *Blocker
				if !errors.As(err, &blocker) || blocker.ID != "deployment.drift" || blocker.Resource != id {
					t.Fatal(err)
				}
			}
		})
	}
}
