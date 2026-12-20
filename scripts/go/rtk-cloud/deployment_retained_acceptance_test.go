package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	for _, stage := range []string{"deployment.post-deploy", deploymentplan.LegacyOwnershipTimeout, deploymentplan.OwnershipDeadline, deploymentplan.OwnershipReadTimeout} {
		t.Run(stage, func(t *testing.T) { isolatedRetainedCommand(t, stage) })
	}
}

func isolatedRetainedCommand(t *testing.T, stage string) {
	c := fenceDiagnosticFixture(t)
	cfg, store := c.Configuration, c.Store
	stack := cfg.Values["CLOUD_STACK_NAME"]
	obj := deploymentplan.Object{"apiVersion": "v1", "kind": "Service", "metadata": deploymentplan.Object{"name": "original", "namespace": stack + "-platform", "uid": "original", "resourceVersion": "1", "labels": deploymentplan.Object{"rtk.realtek.com/stack": stack}}, "spec": deploymentplan.Object{"type": "ClusterIP"}}
	c.Release = environmentRelease{Schema: "rtk-cloud.release/v1", Environment: "dev", Stack: stack, WorkspaceRevision: strings.Repeat("a", 40), Images: map[string]environmentReleaseImage{"LKE_REDIS_IMAGE": {Reference: "docker.io/library/redis@sha256:" + strings.Repeat("b", 64)}}}
	count := 1
	if stage == deploymentplan.LegacyOwnershipTimeout {
		count = 399
	}
	var objects []deploymentplan.Object
	var definitions []deploymentplan.Definition
	for i := 0; i < count; i++ {
		o := deploymentplan.Clone(obj)
		name := fmt.Sprintf("service-%03d", i)
		deploymentplan.Map(o["metadata"])["name"] = name
		deploymentplan.Map(o["metadata"])["uid"] = name
		objects = append(objects, o)
		c.Bindings.Owners[deploymentplan.ID(o)] = name
		definitions = append(definitions, deploymentplan.Definition{Object: deploymentplan.Projection(o), Phase: "configuration", Retain: true})
	}
	obj = objects[0]
	if stage == "deployment.post-deploy" {
		c.Bindings.Owners["Namespace//"+stack+"-video-cloud"] = "original-lease-ns"
	}
	in := c.Plan.Inputs
	in.ReleaseSHA256 = deploymentplan.Digest(c.Release)
	in.BindingsSHA256 = deploymentplan.Digest(c.Bindings)
	p, err := deploymentplan.Compile(in, definitions, objects)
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
	_, report, failed := writeFailedRetainedReport(t, c)
	dir := filepath.Join(store.Root, "deployment", "rollback", sha)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	j := deploymentplan.Journal{PlanSHA256: sha, AcceptanceStarted: true, Owners: map[string]string{}, Failed: stage}
	for _, r := range p.Resources {
		j.Completed = append(j.Completed, r.ID)
		j.Owners[r.ID] = c.Bindings.Owners[r.ID]
	}
	var logSHA string
	last := &failed.Gates[len(failed.Gates)-1]
	last.ID = stage
	if stage == deploymentplan.LegacyOwnershipTimeout {
		j.Failed = ""
		last.ID = "deployment.access.resource"
		last.Cause = "cannot read the selected resource [KUBE_TIMEOUT] (" + p.Resources[303].ID + ")"
		report, logSHA = syntheticOwnershipLog(t, c.Store, failed)
	} else if err := writeUnifiedDeploymentReport(report, failed); err != nil {
		t.Fatal(err)
	}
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
 elif k=="Namespace":
  assert a[2]=="video-cloud-dev-video-cloud"
  uid="replacement" if (root/"replaced").exists() else "original-lease-ns"
  print(json.dumps({"kind":"Namespace","apiVersion":"v1","metadata":{"name":a[2],"uid":uid}}))
 elif k=="Service":sys.exit(4) # already covered by the full inventory
 elif k=="namespace":
  with (root/"inventories").open("a") as log:log.write("1")
  print(json.dumps({"items":[{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"video-cloud-dev-platform","uid":"ns"}}]}))
 elif k.startswith("deployment,"):print(json.dumps({"items":json.loads((root/"service").read_text())}))
 elif k.startswith("clusterrole,") or k=="validatingwebhookconfiguration":print('{"items":[]}')
 else:sys.exit(2)
elif a[0]=="create":
 obj=json.load(sys.stdin)
 assert obj["kind"]=="Lease"
 (root/"admission").touch()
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
	if logSHA != "" {
		if runRetainedAcceptanceWithCheck(append(args, "--check-only"), nil) == nil {
			t.Fatal("unreviewed log")
		}
		args = append(args, "--failed-log-sha256", logSHA)
	}
	if err := runRetainedAcceptanceWithCheck(append(args, "--check-only"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fake, "inventories")); !os.IsNotExist(err) {
		t.Fatal("local check contacted cluster")
	}
	if stage == "deployment.post-deploy" {
		flag := filepath.Join(fake, "replaced")
		if err := os.WriteFile(flag, nil, 0600); err != nil {
			t.Fatal(err)
		}
		var blocker *deploymentplan.Blocker
		if err := runRetainedAcceptanceWithCheck(args, nil); !errors.As(err, &blocker) || blocker.ID != "deployment.ownership.drift" {
			t.Fatalf("namespace replacement accepted: %v", err)
		}
		for _, name := range []string{"admission", "inventories"} {
			if _, err := os.Stat(filepath.Join(fake, name)); !os.IsNotExist(err) {
				t.Fatalf("unexpected %s before ownership verification", name)
			}
		}
		if err := os.Remove(flag); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	for _, mode := range []string{"health-failed", "drift", "pass"} {
		pass := mode == "pass"
		writeSyntheticPreflightJSON(t, filepath.Join(fake, "service"), objects)
		if err := os.WriteFile(filepath.Join(fake, "inventories"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		err := runRetainedAcceptanceWithCheck(args, func(ctx context.Context, target *compiledEnvironmentDeployment, live []deploymentplan.Object) error {
			if len(live) != count+1 || deploymentplan.ID(live[1]) != target.Plan.Resources[0].ID {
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
				writeSyntheticPreflightJSON(t, filepath.Join(fake, "service"), append([]deploymentplan.Object{changed}, objects[1:]...))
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
		// Only completed readiness passes collect inventory.
		want := 2
		if mode == "health-failed" {
			want = 1
		}
		if raw, readErr := os.ReadFile(filepath.Join(fake, "inventories")); readErr != nil || len(raw) != want {
			t.Fatalf("%s: inventories=%d, want %d: %v", mode, len(raw), want, readErr)
		}
		paths, _ := filepath.Glob(filepath.Join(store.Root, "deployment", "recovery", "acceptance-*", "verification.json"))
		if (len(paths) == 1) != pass {
			t.Fatal("unexpected receipt count", len(paths))
		}
		if pass {
			var receipt retainedAcceptanceReceipt
			if err := readEnvironmentPreflightJSON(paths[0], &receipt); err != nil || receipt.OriginalLog != logSHA || receipt.Count != count || !receipt.Accepted || !receipt.Completed || receipt.Plan != sha || receipt.Journal != deploymentplan.Digest(j) {
				t.Fatal("receipt did not round trip", err)
			}
			if data, err := os.ReadFile(filepath.Join(dir, "journal.json")); err != nil || environmentPreflightBytesSHA256(data) != receipt.Journal {
				t.Fatal("original journal modified")
			}
		}
		if _, err := os.Stat(filepath.Join(fake, "lease")); !os.IsNotExist(err) || checkLocalExecutionFence(store.Root) != nil {
			t.Fatal("execution locks remain")
		}
	}
	if calls != 3 {
		t.Fatal("unexpected health calls", calls)
	}
}

func syntheticOwnershipLog(t *testing.T, store secretStore, r unifiedDeploymentReport) (string, string) {
	t.Helper()
	log, err := openEnvironmentProgressLog(store.Environment, "upgrade")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(log, "started_at=%s environment=dev action=upgrade\n", r.ExecutionAdmittedAt.Format(time.RFC3339))
	for _, stage := range []string{"[OK] deployment.execution.verification", "[OK] deployment.execution.acceptance", "[OK] deployment.execution.verification", "[FAIL] deployment.execution.ownership", "[OK] deployment.execution.cleanup", "[FAIL] deployment.execution"} {
		fmt.Fprintf(log, "%s elapsed=1s\n", stage)
	}
	fmt.Fprintf(log, "report=%s\n", raw)
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	path := log.file.Name()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, environmentPreflightBytesSHA256(data)
}

func TestOwnershipLogCannotReplaceFailureEvidence(t *testing.T) {
	c, _, r := failedRetainedReport(t)
	last := &r.Gates[len(r.Gates)-1]
	last.ID = "deployment.access.resource"
	last.Cause = "cannot read the selected resource [KUBE_TIMEOUT] (" + c.Plan.Resources[0].ID + ")"
	path, _ := syntheticOwnershipLog(t, c.Store, r)
	load := func() error {
		_, _, err := retainedAcceptanceSource(c.Configuration, c.Store, c.Plan.SHA256(), path)
		return err
	}
	if err := load(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{"[OK] deployment.execution.acceptance", "[FAIL] deployment.execution.acceptance"},
		{"[OK] deployment.execution.verification", "[SKIP] deployment.execution.verification"},
		{"[FAIL] deployment.execution.ownership", "[FAIL] deployment.execution.lease"},
		{"[OK] deployment.execution.cleanup", "[FAIL] deployment.execution.cleanup"},
		{"report=", "report={}\nreport="}, {"KUBE_TIMEOUT", "KUBE_FORBIDDEN"}, {"[KUBE_TIMEOUT] (", "[KUBE_TIMEOUT] (unknown"},
	} {
		corrupted := bytes.Replace(raw, []byte(change[0]), []byte(change[1]), 1)
		if err := os.WriteFile(path, corrupted, 0600); err != nil {
			t.Fatal(err)
		}
		if load() == nil {
			t.Fatal("accepted changed log", change)
		}
	}
}
