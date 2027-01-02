package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const applicationRenewalPrefix = "service-session-original-key-renewal-"

// A pending request only selects further read-only checks. It never proves
// that the signing container did not run.
func applicationPendingReview(j environmentCreateJournal) string {
	n := len(j.Entries)
	if n < 15 {
		return ""
	}
	p, r, x := j.Entries[n-3], j.Entries[n-2], j.Entries[n-1]
	review := strings.TrimPrefix(x.Phase, applicationRenewalPrefix)
	if !environmentPreflightDigest.MatchString(review) || x.Phase != applicationRenewalPrefix+review || x.Key != "kubernetes/"+x.Phase || x.State != "pending" || len(x.Receipt) != 0 || !x.CompletedAt.IsZero() || x.StartedAt.Before(r.CompletedAt) || !environmentPreflightDigest.MatchString(x.IntentSHA256) {
		return ""
	}
	return applicationRenewalReview(j, p, r, review)
}

func applicationRenewalReview(j environmentCreateJournal, p, r environmentCreateJournalEntry, review string) string {
	n := len(j.Entries)
	for _, entry := range []environmentCreateJournalEntry{p, r} {
		if entry.Phase != "bootstrap" || entry.State != "completed" || entry.StartedAt.IsZero() || entry.CompletedAt.Before(entry.StartedAt) || activeTransportJournalDigest(jsonRawObject(entry.Receipt)) != entry.IntentSHA256 {
			return ""
		}
	}
	if p.StartedAt.Before(j.Entries[n-4].CompletedAt) || r.StartedAt.Before(p.CompletedAt) {
		return ""
	}
	name := strings.TrimPrefix(p.Key, "openbao-policy-")
	sid := strings.TrimPrefix(name, "rtk-"+j.Environment+"-service-bootstrap-")
	role := "pki-service-bootstrap-" + j.Environment
	expected := deploymentplan.Object{"role": role, "namespace": j.Stack + "-video-cloud", "service_accounts": []string{"pki-service-bootstrap"}, "policies": []string{name}, "audience": "openbao", "ttl": "15m", "no_default_policy": true}
	policy := jsonRawObject(p.Receipt)
	if p.Key != "openbao-policy-rtk-"+j.Environment+"-service-bootstrap-"+sid || !environmentBootstrapOwnerUUID.MatchString(sid) || policy["environment"] != j.Environment || policy["policy"] != name || !environmentPreflightDigest.MatchString(deploymentplan.String(policy["policy_sha256"])) || deploymentplan.Digest(expected) != r.IntentSHA256 || r.Key != "openbao-role-"+role+"-"+r.IntentSHA256[:12] {
		return ""
	}
	for _, prev := range j.Entries[:n-3] {
		if prev.Key == p.Key || prev.Key == r.Key || strings.HasPrefix(prev.Key, "kubernetes/"+applicationRenewalPrefix) {
			return ""
		}
	}
	return review
}

type applicationFailedJob struct {
	Plan, Journal, UID string
}

func renewalBlock(reason string) error {
	return &deploymentplan.Blocker{ID: "deployment.create.bootstrap.renewal", Resource: "pki-service-bootstrap", Cause: reason, Next: "retain the original Job, claim, key and journal; verify the terminal owner and native issuance outcome before another qualification"}
}

func applicationDeadlineFailed(job deploymentplan.Object) bool {
	if !serviceSessionJobFailed(job) || deploymentplan.Map(job["metadata"])["deletionTimestamp"] != nil {
		return false
	}
	status := deploymentplan.Map(job["status"])
	if status["ready"] != nil && status["ready"] != float64(0) || status["completionTime"] != nil {
		return false
	}
	for _, raw := range certIssuerObjectList(status["conditions"]) {
		c := deploymentplan.Map(raw)
		if c["status"] != "True" || c["reason"] != "DeadlineExceeded" || c["type"] != "Failed" && c["type"] != "FailureTarget" {
			return false
		}
	}
	for _, raw := range deploymentplan.Map(status["uncountedTerminatedPods"]) {
		if len(certIssuerObjectList(raw)) != 0 {
			return false
		}
	}
	return true
}

func (a *applicationSessionRenewal) failedSource(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime) (applicationFailedJob, error) {
	var f applicationFailedJob
	r, e, b := &a.recovery, runtime.Execution, runtime.Backend
	stage := applicationRenewalPrefix + r.Review
	source, err := readEnvironmentCreateStageInput(e.Store, e, stage)
	if err != nil || source == nil || len(source.Resources) != 1 {
		return f, renewalBlock("missing immutable original renewal plan")
	}
	j, ok, err := readEnvironmentCreateStageProgress(e.Store, e, stage, source)
	s := source.Resources[0]
	uid := j.Owners[s.ID]
	if err != nil || !ok || source.Environment != cfg.Environment || s.ID != deploymentplan.ID(a.original.Object) || j.Accepted || j.InFlight != "" || j.Failed != s.ID || len(j.Owners) != 1 || !environmentBootstrapOwnerUUID.MatchString(uid) || s.Action != "create" || s.UID != "" || deploymentplan.Digest(s.Desired) != deploymentplan.Digest(a.original.Object) {
		return f, renewalBlock("original renewal intent, lease, Job or failed journal changed")
	}
	job, err := b.Read(ctx, s.ID)
	if err != nil {
		return f, err
	}
	if deploymentplan.Map(job["metadata"])["uid"] != uid || !deploymentplan.Matches(s.Desired, job) || !applicationDeadlineFailed(job) {
		return f, renewalBlock("original Job is not the same terminal DeadlineExceeded owner")
	}
	// The exact init script must mkdir this directory on the original claim
	// before the signer can start. Missing Pods, logs or session rows alone
	// cannot establish that no certificate was issued.
	pod := environmentPKIPod(s.Desired)
	init := certIssuerObjectList(pod["initContainers"])
	if len(init) != 1 {
		return f, renewalBlock("missing original renewal initializer")
	}
	mount := managedNamedField(deploymentplan.Map(init[0])["volumeMounts"], "bootstrap-state")
	if mount["mountPath"] != "/run/pki-bootstrap" || mount["subPath"] != nil || mount["subPathExpr"] != nil {
		return f, renewalBlock("unverified initializer claim mount")
	}
	auth := *r
	auth.Intent = r.RenewedIntent
	if err := verifyServiceSessionAuthentication(ctx, cfg, e.Store, e, b, &auth); err != nil {
		return f, err
	}
	return applicationFailedJob{source.SHA256(), deploymentplan.Digest(j), uid}, nil
}

// Only emit the fixed marker after a successful listing and absence checks.
const renewalDirectoryAbsent = `test ! -L "$1"
cd "$1"
test -r . && test -x . || exit 1
entries=$(ls -A1 .) || exit 1
case "$entries" in *"$2"*) exit 1;; esac
test ! -e "$2" && test ! -L "$2" && printf absent`

func (a *applicationSessionRenewal) proveUnissued(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime) error {
	r, e, b := &a.recovery, runtime.Execution, runtime.Backend
	sid := r.RenewedIntent.SessionID
	if a.mount.PodName == "" || !environmentBootstrapOwnerUUID.MatchString(a.mount.PodUID) || !environmentBootstrapOwnerUUID.MatchString(sid) || !environmentPreflightDigest.MatchString(r.Review) || r.RenewedCertPath != "/run/pki-bootstrap/renew-"+r.Review[:12]+"/bootstrap.crt" {
		return renewalBlock("invalid original renewal target")
	}
	if a.expiredForward != nil {
		if err := checkRegistrationJobAbsent(ctx, e.Journal.Stack, r.Review, b.Read); err != nil {
			return err
		}
	}
	query := "SELECT json_build_object('absent',NOT EXISTS (SELECT 1 FROM pki_deployment_bootstrap_sessions WHERE environment='" + cfg.Environment + "' AND session_id='" + sid + "'))"
	raw, err := readEnvironmentCreateRegistryJSON(ctx, cfg, runtime, query)
	var result struct {
		Absent bool `json:"absent"`
	}
	if err != nil || decodeEnvironmentJSON(raw, &result) != nil || !result.Absent {
		return renewalBlock("successor session exists or its absence is uncertain")
	}
	// Fail closed on command, permission or directory-listing errors. Only
	// the fixed success marker leaves the reader, never directory contents.
	raw, err = b.command(ctx, nil, "--namespace", r.Ceremony.BootstrapCredentialNamespace, "exec", "pod/"+a.mount.PodName, "--container", "custody", "--", "/bin/sh", "-ec", renewalDirectoryAbsent, "inspect-renewal", "/run/pki-bootstrap", filepath.Base(filepath.Dir(r.RenewedCertPath)))
	if err != nil || string(raw) != "absent" {
		return renewalBlock("renewal directory present or original custody unavailable")
	}
	base := filepath.Join(e.Store.Root, "deployment/create", e.Journal.PlanSHA256, "bootstrap/service/session-renewal", r.Review)
	if _, err := os.Lstat(filepath.Join(base, "observed.json")); !errors.Is(err, os.ErrNotExist) {
		return renewalBlock("successor observation already exists or is unreadable")
	}
	if a.failed != nil {
		if validateEnvironmentPreflightDirectories(e.Store, base) != nil {
			return renewalBlock("unverified renewal evidence directory")
		}
		raw, err = readBoundedEnvironmentFile(filepath.Join(base, "intent.json"), true)
		if err != nil || !bytes.Equal(raw, mustProviderRecoveryJSON(r.RenewedIntent)) {
			return renewalBlock("original renewal session intent changed")
		}
	}
	return e.Check(ctx)
}

func (a *applicationSessionRenewal) preparePlacement(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime) error {
	e := runtime.Execution
	m, err := a.observeMount(ctx, runtime)
	if err != nil {
		return err
	}
	a.mount = m
	review := applicationPendingReview(e.Journal)
	if review != "" {
		if review != a.recovery.Review || e.Journal.Entries[len(e.Journal.Entries)-3].Key != "openbao-policy-rtk-"+cfg.Environment+"-service-bootstrap-"+a.recovery.RenewedIntent.SessionID {
			return renewalBlock("renewal no longer matches the original eight ACKs, key and review")
		}
		f, err := a.failedSource(ctx, cfg, runtime)
		if err != nil {
			return err
		}
		a.failed = &f
	}
	if err := a.proveUnissued(ctx, cfg, runtime); err != nil {
		return err
	}
	a.definition = a.original
	a.definition.Object = deploymentplan.Clone(a.original.Object)
	if a.failed != nil {
		meta := deploymentplan.Map(a.definition.Object["metadata"])
		meta["name"] = deploymentplan.String(meta["name"]) + "-rwo"
	}
	return a.mount.pin(a.definition.Object)
}

func (a *applicationSessionRenewal) recheckPlacement(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime) error {
	m, err := a.observeMount(ctx, runtime)
	if err != nil {
		return err
	}
	if m != a.mount {
		return mountBlock("claim, reader or node changed after qualification")
	}
	if a.failed != nil {
		f, err := a.failedSource(ctx, cfg, runtime)
		if err != nil {
			return err
		}
		if f != *a.failed {
			return renewalBlock("failed source changed after qualification")
		}
	}
	if a.prior != nil {
		old, _, err := readManagedSessionState(ctx, cfg, runtime, a.source.Session)
		if err != nil {
			return err
		}
		if err := a.checkOriginal(old, time.Now().UTC(), true); err != nil {
			return err
		}
		if err := a.verifyFactory(ctx, cfg, runtime, false, false); err != nil {
			return err
		}
	}
	if err := a.verifyExpiredProduct(ctx, cfg, runtime, false, false); err != nil {
		return err
	}
	return a.proveUnissued(ctx, cfg, runtime)
}

func (a *applicationSessionRenewal) completeForward(ctx context.Context, e *environmentCreateExecution, app *createApplicationResume, accepted *deploymentplan.Plan) error {
	if err := app.check(ctx, e); err != nil {
		return err
	}
	if app.count < 1 || app.count >= len(e.Journal.Entries) || applicationPendingReview(environmentCreateJournal{Entries: e.Journal.Entries[:app.count], Environment: e.Journal.Environment, Stack: e.Journal.Stack}) != a.recovery.Review {
		return renewalBlock("original pending entry moved")
	}
	key := e.Journal.Entries[app.count-1].Key
	receipt := applicationForwardReceipt(*a.failed, a.stage(), accepted.SHA256(), a.recovery.RenewedIntent.SessionID, a.mount.Node)
	stage := e.Journal.Entries[app.count-1].Phase
	source, err := readEnvironmentCreateStageInput(e.Store, e, stage)
	if err != nil || source == nil {
		return renewalBlock("missing original failed child")
	}
	j, ok, err := readEnvironmentCreateStageProgress(e.Store, e, stage, source)
	if err != nil || !ok || verifyApplicationForwardReceipt(e.Store, e, stage, source, j, receipt) != nil {
		return renewalBlock("forward child did not close the original request")
	}
	if err := e.RecordReceipt(key, mustProviderRecoveryJSON(receipt)); err != nil {
		return err
	}
	if err := e.CompleteEntry(key, time.Now().UTC()); err != nil {
		return err
	}
	app.prefixSHA = deploymentplan.Digest(e.Journal.Entries[:app.count])
	return app.check(ctx, e)
}

// This receipt records a failed child followed by a different accepted Job.
// Returning the literal failed journal prevents readers treating it as a success.
const applicationForwardSchema = "rtk-cloud.application-renewal-forward/v1"

func applicationForwardReceipt(source applicationFailedJob, stage, plan, session, node string) deploymentplan.Object {
	return deploymentplan.Object{
		"schema": applicationForwardSchema, "original_failed_plan_sha256": source.Plan,
		"original_failed_journal_sha256": source.Journal, "original_job_uid": source.UID,
		"actual_qualified_forward_stage": "kubernetes/" + stage, "actual_qualified_forward_plan_sha256": plan,
		"renewed_session_id": session, "node": node,
	}
}

func verifyApplicationForwardReceipt(store secretStore, e *environmentCreateExecution, stage string, p *deploymentplan.Plan, j deploymentplan.Journal, receipt deploymentplan.Object) error {
	bad := func() error { return renewalBlock("failed renewal receipt does not match its accepted successor") }
	review := strings.TrimPrefix(stage, applicationRenewalPrefix)
	if stage != applicationRenewalPrefix+review || !environmentPreflightDigest.MatchString(review) || len(p.Resources) != 1 || j.Accepted || j.Failed != p.Resources[0].ID || !environmentBootstrapOwnerUUID.MatchString(j.Owners[j.Failed]) {
		return bad()
	}
	target := stage + "-rwo"
	next, _, err := managedTransportPostAcceptedStage(store, e, "kubernetes/"+target)
	if err != nil || len(next.Resources) != 1 || next.Resources[0].Action != "create" {
		return bad()
	}
	if child, ok, err := readEnvironmentCreateStageProgress(store, e, target, next); err != nil || !ok || !child.Accepted {
		return bad()
	}
	expected := deploymentplan.Clone(p.Resources[0].Desired)
	if expected["kind"] != "Job" || p.Resources[0].Action != "create" || p.Resources[0].ID != "Job/"+e.Journal.Stack+"-video-cloud/pki-bootstrap-renew-"+review[:12] {
		return bad()
	}
	container := certIssuerObjectList(environmentPKIPod(expected)["containers"])
	if len(container) != 1 {
		return bad()
	}
	sid := mqttFoundationEnv(deploymentplan.Map(container[0]), "PKI_BOOTSTRAP_SESSION_ID")
	node := deploymentplan.String(receipt["node"])
	src := applicationFailedJob{p.SHA256(), deploymentplan.Digest(j), j.Owners[j.Failed]}
	if !environmentBootstrapOwnerUUID.MatchString(sid) || deploymentplan.Digest(receipt) != deploymentplan.Digest(applicationForwardReceipt(src, target, next.SHA256(), sid, node)) {
		return bad()
	}
	meta := deploymentplan.Map(expected["metadata"])
	meta["name"] = deploymentplan.String(meta["name"]) + "-rwo"
	if (applicationMount{Node: node}).pin(expected) != nil || deploymentplan.Digest(expected) != deploymentplan.Digest(next.Resources[0].Desired) {
		return bad()
	}
	return nil
}
