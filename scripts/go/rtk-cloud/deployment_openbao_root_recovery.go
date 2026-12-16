package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func readFailedOpenBaoPlan(store secretStore, sha string) (*deploymentplan.Plan, error) {
	if !environmentPreflightDigest.MatchString(sha) {
		return nil, errors.New("exact failed plan SHA-256 required")
	}
	read := func(name string, v any) error {
		rel := filepath.Join("deployment/rollback", sha, name)
		p, err := privateDeploymentStatePath(store.Environment, rel)
		if err != nil || p != filepath.Join(store.Root, rel) {
			return errors.New("invalid original rollback path")
		}
		return readExecutionJSON(p, v)
	}
	var p deploymentplan.Plan
	var j deploymentplan.Journal
	if read("plan.json", &p) != nil || p.SHA256() != sha || p.Environment != store.Environment || p.Stack != "video-cloud-"+store.Environment || p.Operation != "upgrade" {
		return nil, errors.New("original failed upgrade plan cannot be verified")
	}
	r, err := openBaoUpdate(&p)
	if err != nil {
		return nil, err
	}
	invalid := errors.New("journal does not prove a completed write and failed rollout on this OpenBao owner")
	if read("journal.json", &j) != nil || j.PlanSHA256 != sha || j.Accepted || j.AcceptanceStarted || j.InFlight != "" || j.Failed != r.ID || j.Owners[r.ID] != r.UID || r.Phase != "workload" || len(j.Completed) > len(p.Resources) {
		return nil, invalid
	}
	// Workload readiness can be checked after later writes in the same phase.
	// Require an ordered prefix that includes this write and never crosses the phase.
	found := false
	for i, id := range j.Completed {
		item := p.Resources[i]
		if item.ID != id || (found && item.Phase != r.Phase) {
			return nil, invalid
		}
		if id == r.ID {
			found = true
		}
	}
	if !found {
		return nil, invalid
	}
	return &p, nil
}

// No apply, restart, initialization or deployment acceptance in this command.
func runOpenBaoRootRecovery(args []string) (result error) {
	fs := flag.NewFlagSet("recover-openbao-root", flag.ContinueOnError)
	env := fs.String("environment", "", "selected environment")
	sha := fs.String("failed-plan-sha256", "", "original failed upgrade plan")
	execute := fs.Bool("execute", false, "recover only the reviewed original Pod")
	review := fs.String("review-sha256", "", "reviewed recovery SHA-256")
	confirm := fs.String("confirm", "", "exact environment stack")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || !secretEnvironmentPattern.MatchString(*env) || *execute && (!environmentPreflightDigest.MatchString(*review) || *confirm != "video-cloud-"+*env) {
		return errors.New("selected environment and exact execution review/stack required")
	}
	cfg, err := resolveDeploymentConfig("", *env, "")
	if err != nil || cfg.Values["CLOUD_STACK_NAME"] != "video-cloud-"+*env {
		return errors.New("invalid selected deployment configuration")
	}
	store, err := newSecretStore("", *env)
	if err != nil || verifySecretStorePermissionsOnly(store) != nil {
		return errors.New("original private environment store required")
	}
	plan, err := readFailedOpenBaoPlan(store, *sha)
	if err != nil {
		return err
	}
	raw, err := readSensitiveFile(store.KubeconfigPath(), "selected Kubernetes identity")
	if err != nil {
		return err
	}
	b, err := newEnvironmentKubernetesBackendForConfig(raw, cfg)
	if err != nil {
		return err
	}
	b.Store = store
	c := &compiledEnvironmentDeployment{Plan: plan, Store: store, Backend: b, Configuration: cfg}
	ctx, cancel := context.WithTimeout(context.Background(), b.RolloutTimeout)
	defer cancel()
	if err := checkEnvironmentExecutionOccupancy(ctx, b, plan, store.Root); err != nil {
		return err
	}
	t, _, err := inspectOpenBaoCustody(ctx, c)
	if err != nil {
		return err
	}
	sealed, err := readOpenBaoSeal(ctx, openBaoRestartCommand(c))
	if err != nil {
		return err
	}
	digest := deploymentplan.Digest(t)
	fmt.Printf("environment=%s original-owner=true initialized=true sealed=%t review-sha256=%s\n", *env, sealed, digest)
	if !*execute {
		return nil
	}
	if *review != digest {
		return errors.New("reviewed OpenBao Pod or original custody changed")
	}
	lease, err := b.AcquireExecution(ctx, plan)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		result = errors.Join(result, lease.Release(cleanup))
	}()
	guard := func(ctx context.Context) error {
		if err := checkLocalExecutionFence(store.Root); err != nil {
			return err
		}
		if _, err := readFailedOpenBaoPlan(store, *sha); err != nil {
			return err
		}
		return lease.Check(ctx)
	}
	if err := guard(ctx); err != nil {
		return err
	}
	if err := restoreOpenBaoRestart(ctx, c, t, guard); err != nil {
		return err
	}
	fmt.Fprintln(os.Stdout, "OpenBao initialized=true sealed=false; original upgrade journal preserved, deployment not accepted")
	return nil
}
