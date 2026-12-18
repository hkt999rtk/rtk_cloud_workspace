package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Produce the actual failure report through the normal admission and report
// writers. Only the cluster and the health result are simulated.
func failedRetainedReport(t *testing.T) (*compiledEnvironmentDeployment, string, unifiedDeploymentReport) {
	t.Helper()
	c, q, now := completePreflightProofFixture(t, "dev")
	proof, err := saveEnvironmentPreflightProof(c, q, now)
	if err != nil {
		t.Fatal(err)
	}
	c.Proof = proof
	return writeFailedRetainedReport(t, c)
}

func writeFailedRetainedReport(t *testing.T, c *compiledEnvironmentDeployment) (*compiledEnvironmentDeployment, string, unifiedDeploymentReport) {
	t.Helper()
	path := filepath.Join(c.Store.Root, "deployment", "reports", "failed.json")
	deps := unifiedDeploymentDependencies{
		LiveChecks: func(*compiledEnvironmentDeployment) map[string]deploymentplan.GateCheck {
			return fixtureLiveChecks(map[string]int{})
		},
		Execute: func(ctx context.Context, c *compiledEnvironmentDeployment, _ string, recheck func(context.Context, *deploymentplan.Plan) error, accept func(context.Context, *compiledEnvironmentDeployment) error) error {
			if err := recheck(ctx, c.Plan); err != nil {
				return err
			}
			return accept(ctx, c)
		},
		Accept: func(context.Context, *compiledEnvironmentDeployment) error {
			return &deploymentplan.Blocker{ID: "deployment.post-deploy", Cause: "synthetic health failure"}
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	summary := c.Plan.Summary()
	r := unifiedDeploymentReport{Schema: "rtk-cloud.deployment-report/v2", Scope: "existing-environment-update", Environment: "dev", Operation: "upgrade", Plan: &summary}
	if executeQualifiedEnvironmentDeployment(ctx, c, unifiedDeploymentOptions{PlanSHA256: c.Plan.SHA256(), Report: path}, io.Discard, io.Discard, deps, &r) == nil || len(r.Gates) != 12 || r.Gates[11].ID != "deployment.post-deploy" {
		t.Fatal("failed report not produced", r.Gates)
	}
	return c, path, r
}

func TestRetainedAcceptanceOriginalAdmission(t *testing.T) {
	c, path, r := failedRetainedReport(t)
	load := func() error {
		_, _, err := retainedAcceptanceSource(c.Configuration, c.Store, c.Plan.SHA256(), path)
		return err
	}
	if err := load(); err != nil {
		t.Fatal(err)
	}
	if _, err := loadEnvironmentPreflightProof(c.Configuration, c.Store, "upgrade", c.Plan.SHA256(), c.Proof.ValidUntil); err == nil {
		t.Fatal("expired proof authorized deployment")
	}
	for _, mode := range []string{"other-env", "other-plan", "changed-proof", "late-admission", "failed-recheck", "missing-recheck", "accepted", "symlink", "invalidated"} {
		t.Run(mode, func(t *testing.T) {
			bad := r
			bad.Gates = append([]deploymentplan.GateResult(nil), r.Gates...)
			switch mode {
			case "other-env":
				bad.Environment = "staging"
			case "other-plan":
				s := *r.Plan
				s.PlanSHA256 = deploymentplan.Digest("other")
				bad.Plan = &s
			case "changed-proof":
				bad.QualificationSHA256 = deploymentplan.Digest("wrong")
			case "late-admission":
				bad.ExecutionAdmittedAt = r.EvidenceValidUntil
			case "failed-recheck":
				bad.Gates[7].Status = "FAIL"
			case "missing-recheck":
				bad.Gates = bad.Gates[1:]
			case "accepted":
				bad.Completed = true
			case "symlink":
				if err := os.Rename(path, path+".bak"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".bak", path); err != nil {
					t.Fatal(err)
				}
				if load() == nil {
					t.Fatal("followed report symlink")
				}
				return
			case "invalidated":
				if err := invalidateEnvironmentPreflightProof(c.Configuration); err != nil {
					t.Fatal(err)
				}
			}
			// Simulate a foreign/corrupt report in the dev store without selecting another environment.
			writeSyntheticPreflightJSON(t, path, bad)
			if load() == nil {
				t.Fatal("unbound acceptance report")
			}
		})
	}
}

func TestRetainedAcceptanceReceipt(t *testing.T) {
	c, path, r := failedRetainedReport(t)
	a, digest, err := retainedAcceptanceSource(c.Configuration, c.Store, c.Plan.SHA256(), path)
	if err != nil {
		t.Fatal(err)
	}
	receipt := retainedAcceptanceReceipt{Environment: "dev", Plan: a.Plan.SHA256(), Qualification: r.QualificationSHA256, Journal: deploymentplan.Digest("failed"), Report: digest, Count: len(a.Plan.Resources)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := publishRetainedAcceptance(ctx, c.Store, receipt); !errors.Is(err, context.Canceled) {
		t.Fatal("published after cancellation")
	}
	out, err := publishRetainedAcceptance(t.Context(), c.Store, receipt)
	if err != nil {
		t.Fatal(err)
	}
	var saved retainedAcceptanceReceipt
	if readEnvironmentPreflightJSON(out, &saved) != nil || !saved.Completed || !saved.Accepted || saved.Report != digest || saved.Journal != receipt.Journal || saved.VerifiedAt.IsZero() {
		t.Fatal("missing acceptance evidence")
	}
	raw, err := os.ReadFile(path)
	if err != nil || environmentPreflightBytesSHA256(raw) != digest {
		t.Fatal("failed report changed")
	}
	if err := os.Rename(filepath.Join(c.Store.Root, "deployment", "recovery"), filepath.Join(c.Store.Root, "deployment", "archived")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Store.Root, "deployment", "recovery"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := publishRetainedAcceptance(t.Context(), c.Store, receipt); err == nil {
		t.Fatal("unwritable recovery accepted")
	}
}

func TestRetainedAcceptanceCommandScope(t *testing.T) {
	makeIsolatedTestSecretStore(t, "dev")
	args := []string{"--environment", "dev", "--confirm", "video-cloud-dev", "--failed-report", "fail.json", "--plan-sha256", strings.Repeat("a", 64), "--journal-sha256", strings.Repeat("b", 64)}
	for _, extra := range [][]string{{"--environment", "prod"}, {"--confirm", "video-cloud-staging"}, {"--timeout", "0s"}, {"--journal-sha256", ""}, {"--plan-sha256", "bad"}, {"extra"}} {
		if err := runDeployment(append([]string{"resume-acceptance"}, append(args, extra...)...)); err == nil || !strings.Contains(err.Error(), "resume-acceptance requires") {
			t.Fatalf("unsafe invocation: %v", err)
		}
	}
}

func TestRetainedAcceptanceHistoricalProofIsNotDeploymentAdmission(t *testing.T) {
	c, path, r := failedRetainedReport(t)
	a, err := readEnvironmentPreflightActive(c.Store)
	if err != nil {
		t.Fatal(err)
	}
	p := *c.Proof
	p.CheckerSHA256 = deploymentplan.Digest("previous checker binary")
	ago := func(d time.Time) time.Time { return d.Add(-2 * time.Hour) }
	p.QualifiedAt = ago(p.QualifiedAt)
	p.ValidUntil = ago(p.ValidUntil)
	p.PKICheckedAt = ago(p.PKICheckedAt)
	p.PKIVerifiedUntil = ago(p.PKIVerifiedUntil)
	for i := range p.ReleaseProofs {
		p.ReleaseProofs[i].ObservedAt = ago(p.ReleaseProofs[i].ObservedAt)
	}
	a.ProofSHA256 = p.SHA256()
	root := filepath.Join(c.Store.Root, "deployment", "preflight")
	writeSyntheticPreflightJSON(t, filepath.Join(root, a.Artifact, "proof.json"), p)
	writeSyntheticPreflightJSON(t, filepath.Join(root, "active.json"), a)
	*r.ExecutionAdmittedAt = ago(*r.ExecutionAdmittedAt)
	*r.ExecutionDeadline = ago(*r.ExecutionDeadline)
	setUnifiedPreflightEvidenceReport(&r, &p, true)
	if err := writeUnifiedDeploymentReport(path, r); err != nil {
		t.Fatal(err)
	}
	if _, _, err := retainedAcceptanceSource(c.Configuration, c.Store, c.Plan.SHA256(), path); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{*r.ExecutionAdmittedAt, time.Now()} {
		if _, err := loadEnvironmentPreflightProof(c.Configuration, c.Store, "upgrade", c.Plan.SHA256(), at); err == nil {
			t.Fatal("different checker admitted deployment")
		}
	}
}

// Exercise the CLI, frozen input/source checks, actual Lease protocol and
// receipt together. Only kubectl, Git and the terminal health probe are fake.
func TestRetainedAcceptanceIsolatedCommand(t *testing.T) {
	c := fenceDiagnosticFixture(t)
	cfg, store := c.Configuration, c.Store
	stack := cfg.Values["CLOUD_STACK_NAME"]
	obj := deploymentplan.Object{"apiVersion": "v1", "kind": "Service", "metadata": deploymentplan.Object{"name": "original", "namespace": stack + "-platform", "uid": "original", "resourceVersion": "1", "labels": deploymentplan.Object{"rtk.realtek.com/stack": stack}}, "spec": deploymentplan.Object{"type": "ClusterIP"}}
	c.Release = environmentRelease{Schema: "rtk-cloud.release/v1", Environment: "dev", Stack: stack, WorkspaceRevision: strings.Repeat("a", 40), Images: map[string]environmentReleaseImage{"LKE_REDIS_IMAGE": {Reference: "docker.io/library/redis@sha256:" + strings.Repeat("b", 64)}}}
	c.Bindings.Owners[deploymentplan.ID(obj)] = "original"
	in := c.Plan.Inputs
	in.ReleaseSHA256 = deploymentplan.Digest(c.Release)
	in.BindingsSHA256 = deploymentplan.Digest(c.Bindings)
	p, err := deploymentplan.Compile(in, []deploymentplan.Definition{{Object: deploymentplan.Projection(obj), Phase: "configuration", Retain: true}}, []deploymentplan.Object{obj})
	if err != nil {
		t.Fatal(err)
	}
	c.Plan = p
	window, err := environmentPKIValidityWindow(cfg.Values)
	if err != nil {
		t.Fatal(err)
	}
	c.PKICheckedAt = time.Now().UTC().Add(-time.Second)
	c.PKIVerifiedUntil = c.PKICheckedAt.Add(time.Duration(window) * time.Second)
	c.PreflightGeneration, err = invalidateEnvironmentPreflightProofWithToken(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishEnvironmentPreflightBindings(cfg, c, "NO-GO"); err != nil {
		t.Fatal(err)
	}
	sha := p.SHA256()
	q := deploymentplan.Qualification{Decision: "GO", PlanSHA256: sha}
	for _, id := range deploymentplan.RequiredGateIDs(false)[:6] {
		q.Gates = append(q.Gates, deploymentplan.GateResult{ID: id, Status: "PASS", Required: true, EvidenceSHA256: sha})
	}
	c.Proof, err = saveEnvironmentPreflightProof(c, q, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	_, report, _ := writeFailedRetainedReport(t, c)
	dir := filepath.Join(store.Root, "deployment", "rollback", sha)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	j := deploymentplan.Journal{PlanSHA256: sha, AcceptanceStarted: true, Completed: []string{deploymentplan.ID(obj)}, Owners: c.Bindings.Owners, Failed: "deployment.post-deploy"}
	writeSyntheticPreflightJSON(t, filepath.Join(dir, "plan.json"), p)
	writeSyntheticPreflightJSON(t, filepath.Join(dir, "journal.json"), j)
	fake := t.TempDir()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	stub := "#!" + python + "\n" + `import json,sys
from pathlib import Path
root=Path(__file__).parent
lease=root/"lease"
a=sys.argv[4:]
if a[0]=="get":
 k=a[1]
 if k=="Lease":
  if lease.exists(): print(lease.read_text())
 elif k=="Service":sys.exit(4) # already covered by the full inventory
 elif k=="namespace":
  with (root/"inventories").open("a") as log:log.write("1")
  print(json.dumps({"items":[{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"video-cloud-dev-platform","uid":"ns"}}]}))
 elif k.startswith("deployment,"):print(json.dumps({"items":[json.loads((root/"service").read_text())]}))
 elif k.startswith("clusterrole,") or k=="validatingwebhookconfiguration":print('{"items":[]}')
 else:sys.exit(2)
elif a[0]=="create":
 obj=json.load(sys.stdin)
 assert obj["kind"]=="Lease"
 obj["metadata"].update(uid="lease-owner",resourceVersion="9")
 if "--dry-run=server" not in a:lease.write_text(json.dumps(obj))
 print(json.dumps(obj))
elif a[0]=="delete":
 assert a[1].endswith("/leases/rtk-deployment-execution")
 assert json.load(sys.stdin)["preconditions"]=={"uid":"lease-owner","resourceVersion":"9"}
 lease.unlink()
 print("{}")
else:sys.exit(3)
`
	if err := os.WriteFile(filepath.Join(fake, "kubectl"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, "git"), []byte("#!/bin/sh\necho "+c.Release.WorkspaceRevision+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fake+string(os.PathListSeparator)+os.Getenv("PATH"))
	args := []string{"--environment", "dev", "--workspace", cfg.Workspace, "--confirm", stack, "--plan-sha256", sha, "--journal-sha256", deploymentplan.Digest(j), "--failed-report", report}
	calls := 0
	for _, mode := range []string{"health-failed", "drift", "pass"} {
		pass := mode == "pass"
		writeSyntheticPreflightJSON(t, filepath.Join(fake, "service"), obj)
		if err := os.WriteFile(filepath.Join(fake, "inventories"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		err := runRetainedAcceptanceWithCheck(args, func(ctx context.Context, target *compiledEnvironmentDeployment, live []deploymentplan.Object) error {
			if len(live) != 2 || deploymentplan.ID(live[1]) != target.Plan.Resources[0].ID {
				t.Fatal("missing same-phase workload collection")
			}
			calls++
			if target.Proof != nil || target.Plan.SHA256() != sha {
				t.Fatal("changed target or deployment authority granted")
			}
			if _, err := os.Stat(filepath.Join(fake, "lease")); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "health-failed":
				// This Service-only fixture must fail actual workload acceptance
				// without listing the same inventory a second time.
				return target.Backend.checkTargetWorkloads(ctx, target.Plan, live)
			case "drift":
				changed := deploymentplan.Clone(obj)
				deploymentplan.Map(changed["spec"])["type"] = "NodePort"
				writeSyntheticPreflightJSON(t, filepath.Join(fake, "service"), changed)
			}
			return nil
		})
		if (err == nil) != pass {
			t.Fatalf("%s: %v", mode, err)
		}
		if mode == "drift" {
			var blocker *deploymentplan.Blocker
			if !errors.As(err, &blocker) || blocker.ID != "deployment.drift" || blocker.Resource != deploymentplan.ID(obj) {
				t.Fatalf("wrong drift rejection: %v", err)
			}
		}
		// One qualification plus one inventory per completed readiness pass.
		want := 3
		if mode == "health-failed" {
			want = 2
		}
		if raw, readErr := os.ReadFile(filepath.Join(fake, "inventories")); readErr != nil || len(raw) != want {
			t.Fatalf("%s: inventories=%d, want %d: %v", mode, len(raw), want, readErr)
		}
		paths, _ := filepath.Glob(filepath.Join(store.Root, "deployment", "recovery", "acceptance-*", "verification.json"))
		if (len(paths) == 1) != pass {
			t.Fatal("unexpected receipt count", len(paths))
		}
		if _, err := os.Stat(filepath.Join(fake, "lease")); !os.IsNotExist(err) || checkLocalExecutionFence(store.Root) != nil {
			t.Fatal("execution locks remain")
		}
	}
	if calls != 3 {
		t.Fatal("unexpected health calls", calls)
	}
}
