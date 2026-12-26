package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

type exportCleanupKey struct{}

func checkExportRetirementStage(e *environmentCreateExecution, stage string, p *deploymentplan.Plan) error {
	return checkExportRetirementJournal(e.Journal, stage, p)
}

func checkExportRetirementJournal(j environmentCreateJournal, stage string, p *deploymentplan.Plan) error {
	bad := func() error {
		return createProviderRecoveryBlock("cleanup requires the exact two original retirement intents and recorded child Lease")
	}
	n := len(j.Entries)
	if n < 3 || !environmentPreflightDigest.MatchString(j.PlanSHA256) || p == nil || len(p.Resources) != 1 || p.Environment != j.Environment || p.Stack != j.Stack || !j.CompletedAt.IsZero() {
		return bad()
	}
	r := p.Resources[0]
	name := strings.TrimPrefix(stage, "retire-")
	if stage != "retire-"+name || (name != "pki-export-video-cloud-api-pki-"+j.PlanSHA256[:12] && name != "pki-export-video-cloud-api-app-pki-"+j.PlanSHA256[:12]) || r.ID != "Deployment/"+j.Stack+"-video-cloud/"+name || r.Action != "retire" || r.Phase != "retirement" || !environmentBootstrapOwnerUUID.MatchString(r.UID) {
		return bad()
	}
	outer, child := j.Entries[n-2], j.Entries[n-1]
	intent, err := environmentCreateKubernetesStageIntent(p)
	if err != nil || child.Key != "kubernetes/"+stage || child.Phase != stage || !openBaoFirstIntentMatches(&child, intent) || outer.Key != stage || outer.Phase != "bootstrap" || !openBaoFirstIntentMatches(&outer, deploymentplan.Object{"resource_id": r.ID, "uid": r.UID}) || child.StartedAt.Before(outer.StartedAt) || outer.StartedAt.Before(j.Entries[n-3].CompletedAt) {
		return bad()
	}
	if outer.State == "allocated" {
		proof := deploymentplan.Object{"resource_id": r.ID, "uid": r.UID, "absent": true}
		if child.State != "completed" || deploymentplan.Digest(jsonRawObject(outer.Receipt)) != deploymentplan.Digest(proof) {
			return bad()
		}
	}
	for _, lease := range j.KubernetesLeases {
		if managedLateLeaseMatches(lease, j.Stack, p.SHA256()) {
			return nil
		}
	}
	return bad()
}

// The checkpoint is defined by the export and two linked intents, not by a
// hard-coded journal length. Never manufacture or replay a completed prefix.
func exportCleanupStage(e *environmentCreateExecution) (string, error) {
	return exportRetirementStage(e.Journal, false)
}

func exportRetirementStage(j environmentCreateJournal, retired bool) (string, error) {
	bad := func() (string, error) {
		return "", createProviderRecoveryBlock("expected completed export history followed only by pending reader retirement")
	}
	n := len(j.Entries)
	if n < 5 || !environmentPreflightDigest.MatchString(j.PlanSHA256) || !providerRecoveryEnvironment(j.Environment) || j.Stack != "video-cloud-"+j.Environment || j.Schema != environmentCreateJournalSchema || !j.CompletedAt.IsZero() {
		return bad()
	}
	seen := map[string]bool{}
	for i, x := range j.Entries {
		if x.Key == "" || seen[x.Key] || !environmentPreflightDigest.MatchString(x.IntentSHA256) || x.StartedAt.IsZero() {
			return bad()
		}
		seen[x.Key] = true
		if retired || i < n-2 {
			if x.State != "completed" || len(x.Receipt) == 0 || x.CompletedAt.Before(x.StartedAt) {
				return bad()
			}
		} else if x.State == "pending" {
			if len(x.Receipt) != 0 || !x.CompletedAt.IsZero() {
				return bad()
			}
		} else if x.State == "allocated" {
			if len(x.Receipt) == 0 || !x.CompletedAt.IsZero() {
				return bad()
			}
		} else if i != n-1 || x.State != "completed" || len(x.Receipt) == 0 || x.CompletedAt.Before(x.StartedAt) {
			return bad()
		}
	}
	owner := strings.TrimPrefix(j.Entries[n-3].Key, "server-export-")
	stage := "retire-pki-export-" + owner + "-" + j.PlanSHA256[:12]
	if (owner != "video-cloud-api-app-pki" && owner != "video-cloud-api-pki") || j.Entries[n-5].Key != "kubernetes/server-enrollment-"+owner || j.Entries[n-4].Key != "kubernetes/server-custody-"+owner || j.Entries[n-3].Key != "server-export-"+owner || j.Entries[n-3].Phase != "bootstrap" || j.Entries[n-2].Key != stage || j.Entries[n-1].Key != "kubernetes/"+stage {
		return bad()
	}
	return stage, nil
}

func verifyCleanupExport(cfg deploymentConfig, e *environmentCreateExecution, binding *environmentCustodyBinding, p *deploymentplan.Plan) error {
	bad := func() error {
		return createProviderRecoveryBlock("original exporter, PKI custody references or enrollment evidence changed")
	}
	j := e.Journal
	if cfg.Environment != j.Environment || cfg.Values["PKI_STATE_BACKEND"] != "openbao" || binding == nil || binding.Generation != j.PlanSHA256 || !environmentPreflightDigest.MatchString(binding.ServiceRootSHA256) {
		return bad()
	}
	index := len(exportPublicationHistory(j).Entries) - 3
	if index < 0 {
		return bad()
	}
	entry := j.Entries[index]
	name := strings.TrimPrefix(entry.Key, "server-export-")
	ns := j.Stack + "-video-cloud"
	var owner environmentCreateApplicationOwner
	for _, candidate := range environmentCreateApplicationOwners() {
		if candidate.Name == name {
			owner = candidate
		}
	}
	root := binding.ServiceRootSHA256
	serverPath := filepath.Join(filepath.Dir(owner.ClientState), "server.json")
	r := p.Resources[0]
	for _, stage := range []string{"server-enrollment-" + name, "server-custody-" + name} {
		plan, accepted, err := acceptedCreateStage(e.Store, e, "kubernetes/"+stage)
		if err != nil || plan.Environment != j.Environment || plan.Stack != j.Stack || plan.ConfigurationSHA256 != p.ConfigurationSHA256 || plan.ReleaseSHA256 != p.ReleaseSHA256 {
			return bad()
		}
		checked, exists, err := readEnvironmentCreateStageProgress(e.Store, e, stage, plan)
		if err != nil || !exists || deploymentplan.Digest(checked) != deploymentplan.Digest(accepted) {
			return bad()
		}
		if stage == "server-enrollment-"+name {
			if originalServerEnrollmentFailure(plan, owner, cfg.Environment, name+"."+ns+".svc", serverPath, root) != "" {
				return bad()
			}
		} else {
			matched := false
			for _, original := range plan.Resources {
				if original.ID == r.ID && accepted.Owners[r.ID] == r.UID && deploymentplan.Matches(original.Desired, r.Baseline) {
					matched = true
				}
			}
			if !matched {
				return bad()
			}
		}
	}
	var proof createServerExportProof
	if owner.Name == "" || decodeEnvironmentJSON(entry.Receipt, &proof) != nil || proof.Reader != r.UID || proof.Server != name+"."+ns+".svc" || !environmentBootstrapOwnerUUID.MatchString(proof.Pod) || !environmentBootstrapOwnerUUID.MatchString(proof.ReplicaSet) || !environmentPreflightDigest.MatchString(proof.Certificate) {
		return bad()
	}
	if validateEnvironmentCustodyStateReference(proof.Client, cfg, binding, ns, owner.Claim, owner.ClientState, root) != nil || validateEnvironmentCustodyStateReference(proof.State, cfg, binding, ns, owner.Claim, serverPath, root) != nil {
		return bad()
	}
	intent := deploymentplan.Object{"owner": name, "namespace": ns, "reader_uid": proof.Reader, "pod_uid": proof.Pod, "replicaset_uid": proof.ReplicaSet, "server_name": proof.Server, "root_sha256": root, "client_state": proof.Client, "server_state": proof.State}
	if !openBaoFirstIntentMatches(&entry, intent) {
		return bad()
	}
	return nil
}

// The final outer receipt is published only after the original child has
// accepted the absence and an independent GET confirms it again.
func finishExportCleanup(ctx context.Context, e *environmentCreateExecution, stage string, p *deploymentplan.Plan, b deploymentplan.Backend, prefix string) error {
	j, exists, err := readEnvironmentCreateStageProgress(e.Store, e, stage, p)
	r := p.Resources[0]
	if err != nil || !exists || !j.Accepted || j.Owners[r.ID] != r.UID || j.Failed != "" || j.InFlight != "" || len(j.Completed) != 1 || j.Completed[0] != r.ID {
		return createProviderRecoveryBlock("reader retirement lacks original child acceptance")
	}
	if err := e.Check(ctx); err != nil {
		return err
	}
	live, err := b.Read(ctx, r.ID)
	if err != nil {
		return err
	}
	if err := e.Check(ctx); err != nil {
		return err
	}
	n := len(e.Journal.Entries)
	if live != nil || e.Journal.Entries[n-1].State != "completed" || deploymentplan.Digest(e.Journal.Entries[:n-2]) != prefix {
		return createProviderRecoveryBlock("reader is present or completed history changed")
	}
	proof, _ := json.Marshal(deploymentplan.Object{"resource_id": r.ID, "uid": r.UID, "absent": true})
	if err := e.RecordReceipt(stage, proof); err != nil {
		return err
	}
	if err := e.CompleteEntry(stage, time.Now().UTC()); err != nil {
		return err
	}
	return e.Check(ctx)
}

func runCreateExportRecovery(command string, args []string) error {
	publish := command == serverSecretRecoveryCommand
	checkOnly := command == applicationReviewCommand
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	env := fs.String("environment", "", "dev or staging")
	sha := fs.String("parent-plan-sha256", "", "active create execution")
	execute := fs.Bool("execute", false, "finish only the reviewed export operation")
	confirm := fs.String("confirm", "", "exact stack")
	review := fs.String("review-sha256", "", "review digest")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if checkOnly && *execute {
		return createProviderRecoveryBlock("application review cannot execute a deployment")
	}
	if fs.NArg() != 0 || !providerRecoveryEnvironment(*env) || !environmentPreflightDigest.MatchString(*sha) || (*execute && (*confirm != "video-cloud-"+*env || !environmentPreflightDigest.MatchString(*review))) || (!*execute && (*confirm != "" || *review != "")) {
		return createProviderRecoveryBlock("select the exact dev or staging parent and separate review from execution")
	}
	if err := recoveryMutationGuard(append([]string{"deployment", command}, args...)); err != nil {
		return err
	}
	workspace, err := workspaceRoot()
	if err != nil {
		return err
	}
	cfg, err := resolveDeploymentConfig(workspace, *env, "")
	if err != nil {
		return err
	}
	store, operator, err := readEnvironmentCreateOperator(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	e, err := loadCreateNormalTailExecution(ctx, cfg, store, *sha)
	if err != nil {
		return err
	}
	defer e.Close()
	if checkOnly {
		return reviewCreateApplication(ctx, cfg, e, operator, os.Stdout)
	}
	history := e.Journal
	if publish {
		history = exportPublicationHistory(history)
	}
	stage, err := exportRetirementStage(history, publish)
	if err != nil {
		return err
	}
	parent, err := authenticatedCreateOperatorPlan(store, e)
	if err != nil {
		return err
	}
	if _, _, err := verifyCreateEnvironmentOperator(ctx, cfg, store, e, operator, parent); err != nil {
		return err
	}
	p, err := readEnvironmentCreateStageInput(store, e, stage)
	if err != nil {
		return err
	}
	if err := checkExportRetirementJournal(history, stage, p); err != nil {
		return err
	}
	if p.ConfigurationSHA256 != parent.ConfigurationSHA256 || p.ReleaseSHA256 != deploymentplan.Digest(parent.Release) {
		return createProviderRecoveryBlock("cleanup child does not match the admitted release")
	}
	binding, err := readInitializedCreateCustodyBinding(cfg, store, *sha, e)
	if err != nil {
		return err
	}
	if !publish {
		if err := verifyCleanupExport(cfg, e, binding, p); err != nil {
			return err
		}
	}
	raw, err := readBoundedEnvironmentFile(store.KubeconfigPath(), true)
	access := createOpenBaoACKCompletionEntry(e.Journal, "provider-kube-access")
	if err != nil || access == nil || jsonRawObject(access.Receipt)["kubeconfig_sha256"] != environmentPreflightBytesSHA256(raw) {
		return createProviderRecoveryBlock("original cluster access changed")
	}
	native, err := newEnvironmentKubernetesBackendForConfig(string(raw), cfg)
	if err != nil {
		return err
	}
	native.RolloutTimeout, err = environmentRolloutTimeout(cfg.Values)
	if err != nil {
		return err
	}
	if publish {
		return recoverCreateServerSecret(ctx, cfg, e, parent, p, binding, native, *review, os.Stdout, func(ctx context.Context, stage string, plan *deploymentplan.Plan) error {
			return executeCompiledEnvironmentCreateStage(ctx, cfg, store, parent, e, stage, plan, native, os.Stdout)
		})
	}
	backend := environmentCreateKubernetesBackend{environmentKubernetesBackend: native, execution: e, cfg: cfg, store: store, stagePlanSHA256: p.SHA256()}
	return reconcileExportCleanup(ctx, e, stage, p, backend, *review, func(ctx context.Context) error {
		return executeCompiledEnvironmentCreateStage(ctx, cfg, store, parent, e, stage, p, native, os.Stdout)
	})
}

func reconcileExportCleanup(ctx context.Context, e *environmentCreateExecution, stage string, p *deploymentplan.Plan, backend deploymentplan.Backend, review string, run func(context.Context) error) error {
	if err := e.Check(ctx); err != nil {
		return err
	}
	store := e.Store
	n := len(e.Journal.Entries)
	prefix := deploymentplan.Digest(e.Journal.Entries[:n-2])
	action, err := reviewExportCleanup(ctx, e, stage, p, backend)
	if err != nil {
		return err
	}
	if action.State != "recorded" {
		ctx = context.WithValue(ctx, exportCleanupKey{}, action)
	}
	checker, err := environmentPreflightCheckerSHA256()
	if err != nil {
		return err
	}
	digest := exportCleanupDigest(e, checker, action)
	if review == "" {
		fmt.Printf("REVIEW environment=%s stage=%s completed-prefix=%d reader=%s review-sha256=%s\n", store.Environment, stage, n-2, action.State, digest)
		return nil
	}
	if digest != review {
		return createProviderRecoveryBlock("cleanup review changed, inspect the current journal and reader")
	}
	source, err := readBoundedDerivedArtifact(e.JournalPath)
	if err != nil || e.Check(ctx) != nil {
		return createProviderRecoveryBlock("cleanup parent changed")
	}
	path := filepath.Join(filepath.Dir(e.owner.Journal), "cleanup-source-"+digest+".json")
	if err := writeEnvironmentCreateDerivedPrivateFile(store, path, source); err != nil {
		return err
	}
	if e.Journal.Entries[n-1].State != "completed" {
		if err := run(ctx); err != nil {
			return err
		}
	}
	if err := finishExportCleanup(ctx, e, stage, p, backend, prefix); err != nil {
		return err
	}
	fmt.Printf("PASS environment=%s scope=export-cleanup retained=%d deployment-completed=false\n", store.Environment, n-2)
	return nil
}

func exportCleanupDigest(e *environmentCreateExecution, checker string, action deploymentplan.ExportRetirement) string {
	return deploymentplan.Digest([]any{"export-cleanup/v1", checker, e.owner, e.Journal, action})
}

func reviewExportCleanup(ctx context.Context, e *environmentCreateExecution, stage string, p *deploymentplan.Plan, backend deploymentplan.Backend) (deploymentplan.ExportRetirement, error) {
	var action deploymentplan.ExportRetirement
	n := len(e.Journal.Entries)
	store := e.Store
	original, child, err := originalCreateChildAtIntent(store, e, e.Journal.Entries[n-1])
	if err != nil {
		return action, err
	}
	if original.SHA256() != p.SHA256() {
		return action, createProviderRecoveryBlock("retirement plan differs from recorded child")
	}
	if child.InFlight != "" {
		if e.Journal.Entries[n-1].State != "pending" || e.Journal.Entries[n-2].State != "pending" {
			return action, createProviderRecoveryBlock("in-flight cleanup has conflicting parent receipts")
		}
		action, err = p.ReviewExportRetirement(ctx, backend, store.Root)
		if err != nil {
			return action, err
		}
	} else {
		// A known successful DELETE or accepted child never authorizes another write.
		j, ok, err := readEnvironmentCreateStageProgress(store, e, stage, p)
		r := p.Resources[0]
		if err != nil || !ok || j.Owners[r.ID] != r.UID {
			return action, createProviderRecoveryBlock("no original retirement response or in-flight evidence")
		}
		if err := p.AdmitResumable(ctx, backend, store.Root); err != nil {
			return action, err
		}
		action = deploymentplan.ExportRetirement{PlanSHA: p.SHA256(), JournalSHA: deploymentplan.Digest(j), ID: r.ID, UID: r.UID, State: "recorded"}
	}
	return action, ctx.Err()
}
