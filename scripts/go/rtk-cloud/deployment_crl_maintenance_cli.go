package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"strings"
	"syscall"
	"time"
)

func runCRLMaintenance(args []string) error {
	return runCRLMaintenanceCLI(context.Background(), args, os.Stdout, os.Stderr)
}

func maintenanceImage(ctx context.Context, cfg deploymentConfig, selected, sourceRevision string) (string, error) {
	store, err := newSecretStore("", cfg.Environment)
	if err != nil {
		return "", err
	}
	return maintenanceImageWithCommand(ctx, cfg, store, selected, sourceRevision, environmentCIImageCommand(cfg))
}

func maintenanceImageWithCommand(ctx context.Context, cfg deploymentConfig, store secretStore, selected, sourceRevision string, run environmentReleaseCommand) (string, error) {
	revision := sourceRevision
	if revision == "" {
		raw, err := run(ctx, "git", "-C", filepath.Join(cfg.Workspace, "repos/rtk_video_cloud"), "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
		revision = strings.TrimSpace(string(raw))
	}
	if !deploymentUpgradeSHA.MatchString(revision) {
		return "", errors.New("native helper source revision unavailable")
	}

	cache := maintenanceImageEvidencePath(selected, revision)
	var cached crlMaintenanceImageEvidence
	if err := maintenanceRead(store, cache, &cached); err == nil {
		if cached.Environment != cfg.Environment || cached.Revision != revision || selected != "" && cached.Image != selected {
			return "", errors.New("cached helper provenance belongs to another environment, source or digest")
		}
		image, err := selectEnvironmentPublishedImage(cached.Manifest, "hkt999rtk/rtk_video_cloud", cached.RunID, cached.Attempt, revision, "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api", false)
		if err != nil || image.Reference != cached.Image {
			return "", errors.New("cached helper provenance is invalid")
		}
		if _, err := run(ctx, "docker", "pull", "--platform", "linux/amd64", image.Reference); err != nil {
			return "", err
		}
		return image.Reference, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("original helper provenance cannot be read")
	}
	evidence, id, attempt, err := latestEnvironmentPublication(ctx, "hkt999rtk/rtk_video_cloud", "release.yml", revision, false, run)
	if err != nil {
		return "", err
	}
	image, err := selectEnvironmentPublishedImage(evidence, "hkt999rtk/rtk_video_cloud", id, attempt, revision, "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api", false)
	if err != nil {
		return "", err
	}
	if selected != "" && selected != image.Reference {
		return "", errors.New("selected helper image differs from exact-source formal CI publication")
	}
	if _, err := run(ctx, "docker", "pull", "--platform", "linux/amd64", image.Reference); err != nil {
		return "", err
	}

	proof := crlMaintenanceImageEvidence{Environment: cfg.Environment, Image: image.Reference, Revision: revision, RunID: id, Attempt: attempt, Manifest: evidence}
	for _, relative := range []string{maintenanceImageEvidencePath(image.Reference, revision), maintenanceImageEvidencePath("", revision)} {
		if err := maintenanceWrite(store, relative, proof); err != nil {
			return "", err
		}
	}
	return image.Reference, nil
}

type crlMaintenanceImageEvidence struct {
	Environment string          `json:"environment"`
	Image       string          `json:"image"`
	Revision    string          `json:"source_revision"`
	RunID       int64           `json:"run_id"`
	Attempt     int             `json:"run_attempt"`
	Manifest    json.RawMessage `json:"verified_ci_manifest"`
}

func maintenanceImageEvidencePath(image, revision string) string {
	if image != "" {
		return crlMaintenanceBase + "/helpers/" + environmentPreflightBytesSHA256([]byte(image)) + "/publication.json"
	}
	return crlMaintenanceBase + "/helpers/sources/" + revision + ".json"
}

func runCRLMaintenanceCLI(parent context.Context, args []string, out, diagnostics io.Writer) (resultErr error) {
	fs := flag.NewFlagSet("deployment renew-crls", flag.ContinueOnError)
	fs.SetOutput(diagnostics)
	environment := fs.String("environment", "", "explicit dev, staging or prod")
	workspace := fs.String("workspace", "", "workspace checkout")
	scheduled := fs.Bool("scheduled", false, "dev or staging hourly tick: check registry first and run full maintenance only when needed")
	execute := fs.Bool("execute", false, "renew due original offline Roots and converge actual consumers")
	recoverExpired := fs.Bool("recover", false, "allow recovery of expired prior CRLs through native Kubernetes transport")
	resumePublished := fs.String("resume-published", "", "converge incomplete dev journals using the specified published CRL number")
	verifyInstalled := fs.Bool("verify-installed", false, "complete published journals using installation and ACK readback only")
	confirm := fs.String("confirm", "", "exact selected stack required for execution")
	image := fs.String("image", "", "optional exact formal CI helper image digest")
	helperRevision := fs.String("helper-revision", "", "pinned native helper source commit, independent of checkout updates")
	timeout := fs.Duration("timeout", 15*time.Minute, "one bounded caller deadline for inspection, recovery and verification")
	devicePlan := fs.String("create-device-plan", "", "maintain only the original Device Root at a legacy Create checkpoint")
	status := fs.Bool("status", false, "read-only current inventory and renewal status (default)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || (*environment != "dev" && *environment != "staging" && *environment != "prod") {
		return errors.New("--environment dev|staging|prod is required; positional arguments are not accepted")
	}
	var deviceSelected bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "create-device-plan" {
			deviceSelected = true
		}
	})
	if deviceSelected && (*status || *scheduled || !supportsPKIMaintenance(*environment) || !environmentPreflightDigest.MatchString(*devicePlan) || !*execute || !*recoverExpired || *resumePublished != "" || *verifyInstalled || !crlScheduleImage.MatchString(*image) || !deploymentUpgradeSHA.MatchString(*helperRevision)) {
		return errors.New("Create Device maintenance requires an explicit dev or staging plan and pinned recovery")
	}
	if *timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	if *scheduled && (!supportsPKIMaintenance(*environment) || !*execute || !*recoverExpired || *resumePublished != "" || *verifyInstalled || !crlScheduleImage.MatchString(*image) || !deploymentUpgradeSHA.MatchString(*helperRevision)) {
		return errors.New("scheduled maintenance requires pinned dev or staging recovery")
	}
	if !*execute && *confirm != "" {
		return errors.New("--confirm requires --execute")
	}
	if *resumePublished != "" && (!*execute || *environment != "dev" || *recoverExpired) {
		return errors.New("--resume-published requires dev --execute and cannot be combined with --recover")
	}
	if *verifyInstalled && *resumePublished == "" {
		return errors.New("--verify-installed requires --resume-published")
	}
	cfg, err := resolveDeploymentConfig(*workspace, *environment, "")
	if err != nil {
		return err
	}
	if *execute && *confirm != cfg.Values["CLOUD_STACK_NAME"] {
		return errors.New("--execute requires --confirm with the exact selected stack")
	}
	r, err := openCRLMaintenanceRuntime(cfg, *timeout)
	if err != nil {
		return err
	}
	if *devicePlan != "" {
		ctx, stop := context.WithTimeout(parent, *timeout)
		defer stop()
		return r.runDeviceTick(ctx, *devicePlan, *image, *helperRevision, out, diagnostics)
	}
	if *scheduled {
		ctx, stop := context.WithTimeout(parent, *timeout)
		defer stop()
		parent = ctx
		idle, err := r.crlScheduleIdle(ctx)
		if err != nil {
			return err
		}
		if idle {
			fmt.Fprintln(out, cfg.Environment, "CRL schedule: registry checked, no renewal due or pending")
			return nil
		}
		// Keep idle ticks to one read. Only a matching live generation can
		// enter scheduled maintenance, including expired-CRL recovery.
		if err := r.checkMaintenanceCustody(ctx); err != nil {
			return err
		}
	}
	r.resumePublished = *resumePublished
	r.verifyInstalled = *verifyInstalled
	return runConfiguredCRLMaintenance(parent, r, *execute, *recoverExpired, *image, *helperRevision, 0, out, diagnostics)
}

func openCRLMaintenanceRuntime(cfg deploymentConfig, timeout time.Duration) (*maintenanceRuntime, error) {
	store, err := newSecretStore("", cfg.Environment)
	if err != nil {
		return nil, err
	}
	path, err := maintenancePath(store, "kube/kubeconfig.yaml")
	if err != nil {
		return nil, err
	}
	kube, err := readBoundedEnvironmentFile(path, true)
	if err != nil {
		return nil, err
	}
	backend, err := newEnvironmentKubernetesBackend(string(kube), cfg.Environment)
	if err != nil {
		return nil, err
	}
	backend.Store = store
	backend.RolloutTimeout = timeout
	return &maintenanceRuntime{cfg: cfg, store: store, backend: backend, kubeconfig: path, sourceKubeconfigSHA: environmentPreflightBytesSHA256(kube)}, nil
}

func runConfiguredCRLMaintenance(parent context.Context, r *maintenanceRuntime, execute, recoverExpired bool, image, helperRevision string, window time.Duration, out, diagnostics io.Writer) (resultErr error) {
	cfg, store, backend := r.cfg, r.store, r.backend
	signals, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signals, backend.RolloutTimeout)
	defer cancel()
	r.recoverExpired = execute && recoverExpired
	r.backend.custodyJobs = &environmentCustodyJobPool{}
	// Register host-lock release first so it remains held through cleanup and
	// the final persisted/emitted status, including every early-return path.
	var hostLock *os.File
	var removeFrozen func()
	defer func() {
		if removeFrozen != nil {
			removeFrozen()
		}
		if r.createExecution != nil {
			_ = r.createExecution.Close()
		}
		if hostLock != nil {
			_ = hostLock.Close()
		}
	}()
	var finalStatus *crlMaintenanceStatus
	var previousStatus crlMaintenanceStatus
	_ = maintenanceRead(store, crlMaintenanceBase+"/status.json", &previousStatus)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		resultErr = errors.Join(resultErr, r.backend.custodyJobs.Close(cleanup), r.closeLocalRecovery(cleanup))
		if r.helper != nil {
			resultErr = errors.Join(resultErr, r.helper.Close(cleanup))
		}
		cancel()
		if len(r.localRecovery) > 0 {
			retry, stopRetry := context.WithTimeout(context.Background(), 30*time.Second)
			resultErr = errors.Join(resultErr, r.closeLocalRecovery(retry))
			stopRetry()
		}
		if r.lease != nil {
			// Helper cleanup can consume its entire timeout. The original owner
			// must still get a fresh window to release and read back its Lease.
			release, stopRelease := context.WithTimeout(context.Background(), 30*time.Second)
			err := r.lease.Release(release)
			stopRelease()
			if err != nil {
				owner := r.lease.Owner()
				resultErr = errors.Join(resultErr, fmt.Errorf("CRL maintenance lease release unconfirmed (UID %s): %w", owner.UID, err))
				if finalStatus == nil {
					finalStatus = &crlMaintenanceStatus{Environment: cfg.Environment, CheckedAt: time.Now().UTC()}
				}
				finalStatus.UnconfirmedLease = &owner
			}
		}
		if finalStatus == nil {
			return
		}
		for _, proof := range r.registryTransports {
			finalStatus.RegistryTransports = append(finalStatus.RegistryTransports, proof)
		}
		if resultErr != nil {
			finalStatus.Completed = false
			finalStatus.Failure = resultErr.Error()
			finalStatus.LastSuccess = previousStatus.LastSuccess
		}
		if execute {
			if e := maintenanceWrite(store, crlMaintenanceBase+"/status.json", finalStatus); resultErr == nil && e != nil {
				resultErr = e
			}
		}
		if e := json.NewEncoder(out).Encode(finalStatus); resultErr == nil && e != nil {
			resultErr = e
		}
	}()

	if execute {
		// All normal deployments share this Kubernetes lease. The host flock also
		// prevents scheduler/manual races before any local signing files are written.
		directory := filepath.Join(store.Root, crlMaintenanceBase)
		if _, err := maintenancePath(store, crlMaintenanceBase+"/running.lock"); err != nil {
			return err
		}
		if err := ensurePrivateDirectory(directory); err != nil {
			return err
		}
		_, statErr := os.Lstat(filepath.Join(directory, "running.lock"))
		lock, err := deploymentplan.LockExecutionOwner(directory, errors.Is(statErr, os.ErrNotExist))
		if err != nil {
			return err
		}
		hostLock = lock
		plan := rootCRLLeasePlan(cfg, environmentPreflightBytesSHA256(backend.KubeconfigContent))
		if err := r.acquireMaintenanceExecution(ctx, plan); err != nil {
			return err
		}
		frozen, remove, err := backend.privateKubeconfig()
		if err != nil {
			return err
		}
		r.kubeconfig, removeFrozen = frozen, remove
		if window > 0 {
			// A scheduled maintainer or issuer may have published after the
			// first read. Recheck expiry and pending journals under the locks.
			r.renewBefore = time.Now().UTC().Add(window)
			due, err := r.crlsNeedingMaintenance(ctx, r.renewBefore)
			if err != nil {
				return fmt.Errorf("CRL window recheck under the maintenance lease failed: %w", err)
			}
			if len(due) == 0 {
				return nil
			}
			// Require the original managed generation before signing or resuming.
			if err := r.checkMaintenanceCustody(ctx); err != nil {
				return err
			}
		}
	} else if err := r.bindMaintenanceCreate(); err != nil {
		return err
	}
	r.ensureImage = func(ctx context.Context) (string, error) { return maintenanceImage(ctx, cfg, image, helperRevision) }
	if r.device != nil {
		return r.renewDevice(ctx)
	}
	options := crlMaintenanceOptions{Environment: cfg.Environment, Execute: execute, Recover: recoverExpired, ResumePublished: r.resumePublished, RenewBefore: r.renewBefore, ClusterSHA: environmentPreflightBytesSHA256(backend.KubeconfigContent), Now: time.Now}
	deps := crlMaintenanceDependencies{Observe: func(ctx context.Context) (inventory crlMaintenanceInventory, result error) {
		result = runEnvironmentProgress(ctx, diagnostics, "deployment.crl.inspect", func(ctx context.Context) error {
			var err error
			inventory, err = r.observe(ctx)
			return err
		})
		return
	}, Prepare: func(ctx context.Context, item crlMaintenanceIssuer) (prepared crlMaintenanceIssuer, result error) {
		result = runEnvironmentProgress(ctx, diagnostics, "deployment.crl.prepare", func(ctx context.Context) error {
			var err error
			prepared, err = r.prepare(ctx, item)
			return err
		})
		return
	}, Sign: func(ctx context.Context, item crlMaintenanceIssuer, request createRootCRLRequest, candidate string) (createRootCRLRecord, error) {
		if err := r.lease.Check(ctx); err != nil {
			return createRootCRLRecord{}, err
		}
		if r.image == "" {
			image, err := r.ensureImage(ctx)
			if err != nil {
				return createRootCRLRecord{}, err
			}
			r.image = image
		}
		if _, err := r.nativeTrustBinary(ctx); err != nil {
			return createRootCRLRecord{}, err
		}
		var record createRootCRLRecord
		err := runEnvironmentProgress(ctx, diagnostics, "deployment.crl.sign", func(ctx context.Context) error {
			var err error
			record, err = signMaintenanceCRL(ctx, store, r.image, item, request, candidate)
			return err
		})
		return record, err
	}, Import: func(ctx context.Context, item crlMaintenanceIssuer, request createRootCRLRequest, signed createRootCRLRecord) error {
		return runEnvironmentProgress(ctx, diagnostics, "deployment.crl.publish", func(ctx context.Context) error { return r.publish(ctx, item, request, signed) })
	}, Converge: func(ctx context.Context, inventory crlMaintenanceInventory, records map[string]createRootCRLRecord) error {
		return runEnvironmentProgress(ctx, diagnostics, "deployment.crl.converge", func(ctx context.Context) error { return r.converge(ctx, inventory, records) })
	}}
	if r.resumePublished != "" {
		deps.Sign, deps.Import = nil, nil
	}
	status, err := executeCRLMaintenance(ctx, store, options, deps)
	if err != nil && ctx.Err() != nil {
		// A resource read stopped by the caller deadline is not evidence that
		// the original resource disappeared. Keep the actual cancellation cause.
		err = fmt.Errorf("CRL maintenance stopped before complete consumer verification: %w", errors.Join(ctx.Err(), err))
	}
	finalStatus = &status
	if err != nil {
		fmt.Fprintln(diagnostics, "CRL maintenance incomplete; preserve canonical evidence and original custody")
	}
	return err
}
