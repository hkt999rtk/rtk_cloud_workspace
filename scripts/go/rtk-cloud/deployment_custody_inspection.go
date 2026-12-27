package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"strings"
	"time"
)

// Public metadata only. Admission uses the selected original Root and native
// registry/CRL policy; mutable KV versions and bootstrap mirror keys are absent.
type environmentCustodyPublicState struct {
	Subject         string `json:"subject"`
	Fingerprint     string `json:"fingerprint"`
	PublicKeySHA256 string `json:"public_key_sha256"`
	RootSHA256      string `json:"root_sha256"`
	StateSHA256     string `json:"state_sha256"`
	Pending         bool   `json:"pending"`
}

// A one-shot native reader uses the original workload auth scope and public
// transport projection. It does not create identity, Leases, RBAC or private
// storage, and its selected source need not be running.
func environmentCustodyInspectionJob(cfg deploymentConfig, binding *environmentCustodyBinding, ref *environmentCustodyStateReference, source deploymentplan.Object, image, bootstrapRoot, domain, subject string, names []string) (deploymentplan.Object, error) {
	bad := func() (deploymentplan.Object, error) {
		return nil, environmentCreateBootstrapBlocker("custody inspection requires its original selected workload scope, native image and execution profile")
	}
	if binding == nil || ref == nil || !immutableEnvironmentImage.MatchString(image) || source == nil {
		return bad()
	}
	alias := ""
	for _, owner := range binding.Owners {
		if owner.ID == ref.Owner && owner.Namespace == ref.Namespace && len(owner.StorageAliases) > 0 {
			alias = owner.StorageAliases[0]
		}
	}
	if alias == "" || validateEnvironmentCustodyStateReference(ref, cfg, binding, ref.Namespace, alias, ref.StatePath, ref.RootSHA256) != nil {
		return bad()
	}
	if (domain == "" || domain == "service") && binding.ServiceRootSHA256 != "" && binding.ServiceRootSHA256 != ref.RootSHA256 {
		return bad()
	}
	if subject == "" || domain == "" && (!strings.HasPrefix(subject, "service:") || len(names) != 0) || domain != "" && len(names) == 0 {
		return bad()
	}
	wireDomain, wireNames := domain, strings.Join(names, ",")
	if wireDomain == "" {
		wireDomain = "-"
	}
	if len(names) == 0 {
		wireNames = "-"
	}
	return environmentCustodyScopedJob(cfg, binding, ref.Namespace, alias, ref.StatePath, source, image, bootstrapRoot, []any{"/app/serviceidentity-bootstrap", "inspect-admitted", ref.StatePath, wireDomain, subject, ref.RootSHA256, wireNames}, false)
}

func environmentCustodyScopedJob(cfg deploymentConfig, binding *environmentCustodyBinding, namespace, alias, state string, source deploymentplan.Object, image, bootstrapRoot string, command []any, projection bool) (deploymentplan.Object, error) {
	bad := func() (deploymentplan.Object, error) {
		return nil, environmentCreateBootstrapBlocker("custody helper requires its original selected scope and native execution profile")
	}
	if !immutableEnvironmentImage.MatchString(image) || source == nil {
		return bad()
	}
	owner, err := environmentCustodyStateOwner(cfg, binding, namespace, alias, state)
	if err != nil {
		return bad()
	}
	timeout, err := environmentRolloutTimeout(cfg.Values)
	if err != nil {
		return nil, err
	}
	sourceContainers := certIssuerObjectList(source["containers"])
	if len(sourceContainers) == 0 {
		return bad()
	}
	sourceContainer := deploymentplan.Map(sourceContainers[0])
	container := deploymentplan.Object{"name": "inspect", "image": image, "command": command,
		"env":          append(environmentCreateEnv(map[string]string{"PKI_INSPECTION_IDENTITY_STATE": state}), environmentCreateServiceDatabaseEnv("pki-verifier-database")),
		"volumeMounts": []any{environmentCreateServiceMount("identity", filepath.Dir(state), !projection)}}
	if sourceContainer["securityContext"] != nil {
		container["securityContext"] = deploymentplan.Clone(deploymentplan.Map(sourceContainer["securityContext"]))
	}
	pod := deploymentplan.Object{"restartPolicy": "Never", "containers": []any{container}, "volumes": []any{environmentCreateServiceVolume("identity", "persistentVolumeClaim", alias)}}
	for _, key := range []string{"securityContext", "imagePullSecrets", "nodeSelector", "tolerations"} {
		if value, ok := source[key]; ok {
			pod[key] = value
		}
	}
	object := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"name": "pki-custody-inspection", "namespace": namespace, "labels": deploymentplan.Object{"rtk.realtek.com/stack": cfg.Values["CLOUD_STACK_NAME"]}},
		"spec": deploymentplan.Object{"backoffLimit": float64(0), "activeDeadlineSeconds": float64(timeout / time.Second), "ttlSecondsAfterFinished": float64(timeout / time.Second), "template": deploymentplan.Object{"metadata": deploymentplan.Object{"labels": deploymentplan.Object{}}, "spec": pod}}}
	projected, err := projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, bootstrapRoot, []deploymentplan.Definition{{Object: object, Phase: "bootstrap"}})
	if err != nil {
		return nil, err
	}
	for _, d := range projected {
		if d.Object["kind"] == "Job" {
			// Scope derives through the same projector as the writer. The
			// read-only command needs only JWT/public trust, not a projection.
			pod := environmentPKIPod(d.Object)
			container := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
			if !projection {
				reader := environmentCustodyReaderName(cfg.Environment + "/" + binding.Generation + "/" + owner.ID)
				pod["serviceAccountName"] = reader
				setEnvironmentContainerEnv(container, "PKI_STATE_OPENBAO_ROLE", reader)
				pod["volumes"] = environmentCreateRemoveNamed(pod["volumes"], "identity")
				container["volumeMounts"] = environmentCreateRemoveNamed(container["volumeMounts"], "identity")
			}
			container["env"] = environmentCreateServiceWithoutEnv(container["env"], "PKI_INSPECTION_IDENTITY_STATE")
			return d.Object, nil
		}
	}
	return bad()
}

func runEnvironmentCustodyInspection(ctx context.Context, b environmentKubernetesBackend, job deploymentplan.Object, ref *environmentCustodyStateReference) (environmentCustodyPublicState, error) {
	var result environmentCustodyPublicState
	if ref == nil {
		return result, environmentCreateBootstrapBlocker("original identity inspection reference is required")
	}
	containers := certIssuerObjectList(environmentPKIPod(job)["containers"])
	if len(containers) != 1 {
		return result, environmentCreateBootstrapBlocker("one original native inspection container is required")
	}
	command := certIssuerObjectList(deploymentplan.Map(containers[0])["command"])
	if len(command) != 7 || command[0] != "/app/serviceidentity-bootstrap" || command[1] != "inspect-admitted" || command[2] != ref.StatePath || command[5] != ref.RootSHA256 {
		return result, environmentCreateBootstrapBlocker("native inspection command differs from original identity")
	}
	raw, err := runEnvironmentCustodyJob(ctx, b, job, ref.Namespace, nil, nil)
	if err != nil {
		return result, err
	}
	if len(raw) > 64<<10 || decodeEnvironmentJSON(raw, &result) != nil || result.Subject != command[4] || result.RootSHA256 != ref.RootSHA256 || !environmentPreflightDigest.MatchString(result.Fingerprint) || !environmentPreflightDigest.MatchString(result.PublicKeySHA256) || !environmentPreflightDigest.MatchString(result.StateSHA256) {
		return environmentCustodyPublicState{}, environmentCreateBootstrapBlocker("native public admission proof differs from the original logical identity")
	}
	return result, nil
}

// Separate API failures from malformed and ambiguous responses without exposing
// raw Kubernetes output. An empty list remains pending under the caller deadline.
func decodeCustodyHelperPods(raw []byte, readErr error) ([]deploymentplan.Object, error) {
	if readErr != nil {
		return nil, secretCheckFailure(readErr, "native custody helper Pod list failed")
	}
	var list struct {
		Items []deploymentplan.Object `json:"items"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil, errors.New("native custody helper Pod list returned invalid response")
	}
	if len(list.Items) > 1 {
		return nil, errors.New("native custody helper has multiple original Pods")
	}
	return list.Items, nil
}

// Both one-shot observers and streamed public maintenance retain the same exact
// Job/Pod ownership, bounded output and UID-preconditioned cleanup contract.
func runEnvironmentCustodyJob(ctx context.Context, b environmentKubernetesBackend, job deploymentplan.Object, namespace string, arguments []string, input []byte) (result []byte, resultErr error) {
	if b.custodyJobs != nil && len(arguments) > 0 {
		return b.custodyJobs.run(ctx, b, job, namespace, arguments, input)
	}
	return runEnvironmentCustodyJobOnce(ctx, b, job, namespace, arguments, input, nil)
}

func runEnvironmentCustodyJobOnce(ctx context.Context, b environmentKubernetesBackend, job deploymentplan.Object, namespace string, arguments []string, input []byte, retain func(*environmentCustodyJobHandle)) (result []byte, resultErr error) {
	const custodyNext = "verify original selected OpenBao scope, registry admission and public transport; preserve identities and repeat qualification"
	var id string
	blocked := func(cause string) *deploymentplan.Blocker {
		return &deploymentplan.Blocker{ID: "deployment.pki.custody-inspection", Resource: id, Cause: cause, Next: custodyNext}
	}
	if b.Store.Environment == "" || !strings.HasPrefix(namespace, "video-cloud-"+b.Store.Environment+"-") || job["kind"] != "Job" || deploymentplan.Map(job["metadata"])["namespace"] != namespace || b.RolloutTimeout <= 0 {
		return nil, blocked("original environment and bounded custody helper are required")
	}
	interactive := len(arguments) > 0
	if interactive && !(retain != nil && input == nil && validPublicCRLBatch(arguments)) && (len(arguments) != 4 || (arguments[0] != "inspect-public-crl" && arguments[0] != "apply-public-crl")) {
		return nil, blocked("unsupported public custody operation")
	}
	job = deploymentplan.Clone(job)
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	name := "pki-custody-inspect-" + hex.EncodeToString(nonce)
	deploymentplan.Map(job["metadata"])["name"] = name
	id = "Job/" + namespace + "/" + name
	body, err := json.Marshal(job)
	if err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(ctx, b.RolloutTimeout)
	defer cancel()
	task, _ := ctx.Value(custodyPipelineKey{}).(*custodyTask)
	if interactive {
		task = nil
	}
	var health *devHealthChecks
	if task != nil {
		health = task.pool.health
	} else if pool := b.custodyJobs; pool != nil && pool.readOnly && retain != nil {
		health = pool.health
	}
	releaseStart, err := health.acquireJobStart(bounded, task)
	if err != nil {
		return nil, err
	}
	defer releaseStart()
	if s, ok := ctx.Value(devHealthStageKey{}).(*devHealthStage); ok {
		s.jobs.Add(1)
	}
	createCtx, created := task.stage(bounded, "create")
	raw, createErr := b.command(createCtx, body, "create", "-f", "-", "-o", "json")
	var actual deploymentplan.Object
	if createErr != nil || json.Unmarshal(raw, &actual) != nil {
		// A cancelled create may already have committed. Reconcile the random
		// name and exact manifest before scheduling UID-fenced cleanup.
		reconcile := createCtx
		if task != nil && createCtx.Err() != nil {
			var stop context.CancelFunc
			reconcile, stop = context.WithTimeout(context.WithoutCancel(createCtx), 30*time.Second)
			defer stop()
		}
		actual, err = b.Read(reconcile, id)
		if err != nil {
			created()
			return nil, blocked("custody helper creation could not be reconciled")
		}
	}
	created()
	uid := deploymentplan.String(deploymentplan.Map(actual["metadata"])["uid"])
	if uid == "" || !deploymentplan.Matches(job, actual) {
		return nil, blocked("created custody helper differs from its exact requested scope")
	}
	// Creation and reconciliation are fenced above. Releasing the create
	// slot does not authorize proof reads or bypass the terminal watch.
	releaseStart()
	cleanupJob := func(cleanup context.Context) error {
		request, _ := json.Marshal(deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": deploymentplan.Object{"uid": uid}, "gracePeriodSeconds": float64(0), "propagationPolicy": "Foreground"})
		endpoint := "/apis/batch/v1/namespaces/" + url.PathEscape(namespace) + "/jobs/" + url.PathEscape(name)
		_, cleanupErr := b.command(cleanup, request, "delete", "--raw", endpoint, "-f", "-")
		if cleanupErr != nil {
			observed, readErr := b.Read(cleanup, id)
			if readErr == nil && observed == nil {
				cleanupErr = nil
			}
		} else {
			_, cleanupErr = b.command(cleanup, nil, "--namespace", namespace, "wait", "--for=delete", "Job/"+name, "--timeout=30s")
		}
		if cleanupErr != nil {
			return blocked("original custody helper cleanup could not be verified; replacement owners are protected")
		}
		return nil
	}
	retained := false
	defer func() {
		if retained {
			return
		}
		if task != nil {
			task.submit(ctx, cleanupJob)
			return
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		if err := cleanupJob(cleanup); err != nil {
			result = nil
			resultErr = errors.Join(resultErr, err)
		}
	}()
	checkJob := func(observed deploymentplan.Object) error {
		metadata := deploymentplan.Map(observed["metadata"])
		switch {
		case observed == nil:
			return blocked("original custody helper Job is missing [PKI_CUSTODY_JOB_MISSING]")
		case metadata["uid"] != uid:
			return blocked("original custody helper Job UID changed [PKI_CUSTODY_JOB_UID_CHANGED]")
		case metadata["deletionTimestamp"] != nil:
			return blocked("original custody helper Job is being deleted [PKI_CUSTODY_JOB_DELETING]")
		case !deploymentplan.Matches(job, observed):
			return blocked("original custody helper Job manifest changed [PKI_CUSTODY_JOB_MANIFEST_CHANGED]")
		}
		return nil
	}
	readJob := func(checkCtx context.Context, final bool) error {
		observed, err := b.readCustodyObject(checkCtx, "Job", namespace, name)
		if err != nil {
			return err
		}
		if err := checkJob(observed); err != nil {
			return err
		}
		if task != nil {
			complete, failure := custodyJobTerminal(observed)
			if failure != nil {
				return failure
			}
			if final && b.custodyProof != nil && !complete {
				return blocked("original Job no longer reports Complete [PKI_CUSTODY_JOB_INCOMPLETE]")
			}
		}
		return nil
	}
	verifyJob := func(ctx context.Context) error { return readJob(ctx, false) }
	var joinWatch func() error
	early := false
	if task != nil {
		early, joinWatch = task.watchUntilProof(bounded, cancel, b, actual, checkJob)
		// A failed proof cancels the watch. A failed watch cancels provisional
		// reads. Always join before UID-fenced cleanup, preserving the first fault.
		defer func() {
			cancel()
			if failure := joinWatch(); failure != nil && !errors.Is(failure, context.Canceled) {
				result, resultErr = nil, blocked(failure.Error())
				var blocker *deploymentplan.Blocker
				var classified *deploymentRuntimeError
				if errors.As(failure, &blocker) {
					resultErr = blocker
				} else if errors.As(failure, &classified) {
					resultErr = resourceReadBlocker(id, classified)
				} else if errors.Is(failure, context.DeadlineExceeded) {
					resultErr = blocked("custody Job watch interrupted [KUBE_TIMEOUT]")
				}
			}
		}()
		if !early {
			if err := joinWatch(); err != nil {
				return nil, err
			}
		}
	} else if err := verifyJob(bounded); err != nil {
		return nil, err
	}
	if !interactive && task == nil {
		if err := b.Wait(bounded, deploymentplan.Resource{ID: id, UID: uid, Phase: "bootstrap", Action: "create", Desired: job}); err != nil {
			var failure *deploymentplan.Blocker
			if errors.As(err, &failure) {
				detail := ""
				if failure.ID == "deployment.rollout.job-failed" {
					detail = custodyFailureLog(ctx, b, job, namespace, name, uid, verifyJob)
				}
				return nil, &deploymentplan.Blocker{ID: failure.ID, Resource: id, Cause: failure.Cause + " [" + failure.ID + "]" + detail, Next: custodyNext}
			}
			return nil, blocked("native custody inspection did not complete admission [PKI_CUSTODY_JOB_WAIT_FAILED]")
		}
	}
	bounded, proofDone := task.stage(bounded, "proof")
	defer proofDone()
	var pods []deploymentplan.Object
	listPods := func(ctx context.Context) error {
		var raw []byte
		var readErr error
		selector := "batch.kubernetes.io/controller-uid=" + uid
		if b.custodyProof != nil {
			raw, readErr = b.custodyProof.get(ctx, "/api/v1/namespaces/"+url.PathEscape(namespace)+"/pods?labelSelector="+url.QueryEscape(selector), 32<<20)
		} else {
			raw, readErr = b.command(ctx, nil, "--namespace", namespace, "get", "pods", "--selector", selector, "-o", "json")
		}
		list, err := decodeCustodyHelperPods(raw, readErr)
		if err != nil {
			return err
		}
		pods = list
		return nil
	}
	for {
		if task != nil {
			if err := custodyProofPair(bounded, verifyJob, listPods); err != nil {
				return nil, err
			}
		} else if err := listPods(bounded); err != nil {
			return nil, err
		}
		if len(pods) == 1 {
			break
		}
		if !interactive {
			return nil, blocked("native custody inspection has no unique original Pod")
		}
		if err := verifyJob(bounded); err != nil {
			return nil, err
		}
		select {
		case <-bounded.Done():
			return nil, blocked("native custody helper Pod allocation exceeded selected deadline")
		case <-time.After(250 * time.Millisecond):
		}
	}
	pod := pods[0]
	meta := deploymentplan.Map(pod["metadata"])
	podName, podUID := deploymentplan.String(meta["name"]), deploymentplan.String(meta["uid"])
	phase := "Succeeded"
	if interactive {
		phase = "Running"
	}
	verifyPod := func(object deploymentplan.Object) error {
		metadata := deploymentplan.Map(object["metadata"])
		owners := certIssuerObjectList(metadata["ownerReferences"])
		if metadata["namespace"] != namespace || metadata["name"] != podName || podName == "" || metadata["uid"] != podUID || podUID == "" || metadata["deletionTimestamp"] != nil || len(owners) != 1 || deploymentplan.Map(owners[0])["kind"] != "Job" || deploymentplan.Map(owners[0])["name"] != name || deploymentplan.Map(owners[0])["uid"] != uid || deploymentplan.Map(owners[0])["controller"] != true || deploymentplan.Map(object["status"])["phase"] != phase || !deploymentplan.Matches(deploymentplan.Object{"kind": "Pod", "spec": environmentPKIPod(job)}, deploymentplan.Object{"kind": "Pod", "spec": object["spec"]}) {
			return blocked("native custody helper Pod differs from its original Job and scope")
		}
		return nil
	}
	if interactive {
		if _, err := b.command(bounded, nil, "--namespace", namespace, "wait", "--for=condition=Ready", "pod/"+podName, "--timeout="+b.RolloutTimeout.String()); err != nil {
			return nil, blocked("native public custody helper did not become ready")
		}
		pod, err = b.Read(bounded, "Pod/"+namespace+"/"+podName)
		if err != nil {
			return nil, blocked("original public custody helper Pod is unavailable")
		}
	}
	if err := verifyPod(pod); err != nil {
		return nil, err
	}
	if interactive {
		invoke := func(callCtx context.Context, callArgs []string, callInput []byte) ([]byte, error) {
			if err := verifyJob(callCtx); err != nil {
				return nil, err
			}
			current, err := b.Read(callCtx, "Pod/"+namespace+"/"+podName)
			if err != nil || verifyPod(current) != nil {
				return nil, blocked("original public custody helper Pod changed before native operation")
			}
			command := []string{"--namespace", namespace, "exec"}
			if len(callInput) > 0 {
				command = append(command, "-i")
			}
			command = append(command, "Pod/"+podName, "--container", "inspect", "--")
			if validPublicCRLBatch(callArgs) {
				command = append(command, "/bin/sh", "-ec", inspectPublicCRLsScript, "inspect-public-crls")
				command = append(command, callArgs[1:]...)
			} else {
				command = append(command, "/app/serviceidentity-bootstrap")
				command = append(command, callArgs...)
			}
			if s, ok := callCtx.Value(devHealthStageKey{}).(*devHealthStage); ok && (callArgs[0] == "inspect-public-crl" || callArgs[0] == "inspect-public-crls") {
				s.helperExec.Add(1)
				s.requestedCRLs.Add(int64((len(callArgs) - 1) / 3))
			}
			output, err := b.command(callCtx, callInput, command...)
			if err := custodyHelperProofError(callCtx, len(output), err); err != nil {
				return nil, err
			}
			if err := verifyJob(callCtx); err != nil {
				return nil, err
			}
			current, err = b.Read(callCtx, "Pod/"+namespace+"/"+podName)
			if err != nil || verifyPod(current) != nil {
				return nil, blocked("original public custody helper Pod changed during native operation")
			}
			return output, nil
		}
		result, err = invoke(bounded, arguments, input)
		if err != nil {
			return nil, err
		}
		if retain != nil {
			retain(&environmentCustodyJobHandle{invoke: invoke, cleanup: cleanupJob})
			retained = true
		}
		return result, nil
	}
	if task == nil {
		if err := verifyJob(bounded); err != nil {
			return nil, err
		}
	}
	if early {
		status := deploymentplan.Map(pod["status"])
		inspect := managedNamedField(status["containerStatuses"], "inspect")
		term := deploymentplan.Map(deploymentplan.Map(inspect["state"])["terminated"])
		if term["exitCode"] != float64(0) {
			return nil, blocked("original inspect container has no successful termination")
		}
	}
	if b.custodyProof != nil {
		result, err = b.custodyProof.get(bounded, "/api/v1/namespaces/"+url.PathEscape(namespace)+"/pods/"+url.PathEscape(podName)+"/log?container=inspect&limitBytes=65536", 65536)
	} else {
		result, err = b.command(bounded, nil, "--namespace", namespace, "logs", "Pod/"+podName, "--container", "inspect", "--limit-bytes=65536")
	}
	if err := custodyHelperProofError(bounded, len(result), err); err != nil {
		return nil, err
	}
	recheckPod := func(ctx context.Context) error {
		current, err := b.readCustodyObject(ctx, "Pod", namespace, podName)
		if err != nil {
			return blocked("original custody helper Pod could not be rechecked")
		}
		return verifyPod(current)
	}
	if task != nil {
		logsDone := time.Now()
		if err := joinWatch(); err != nil {
			return nil, err
		}
		if err := bounded.Err(); err != nil {
			return nil, err
		}
		task.recordProofOverlap(bounded, logsDone, early)
		recheckJob := func(ctx context.Context) error { return readJob(ctx, true) }
		if err := custodyProofPair(bounded, recheckJob, recheckPod); err != nil {
			return nil, err
		}
		task.recordPodTiming(bounded, actual, pod)
	} else {
		if err := verifyJob(bounded); err != nil {
			return nil, err
		}
		if err := recheckPod(bounded); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func custodyHelperProofError(ctx context.Context, size int, err error) error {
	switch {
	case err != nil:
		var classified *deploymentRuntimeError
		if !errors.As(err, &classified) {
			classified = classifyDeploymentRuntimeError(ctx, nil, err, false)
		}
		return &deploymentRuntimeError{classified.code, "native custody helper command failed"}
	case size == 0:
		return &deploymentRuntimeError{"PKI_CUSTODY_PROOF_EMPTY", "native custody helper returned no public proof"}
	case size > 2<<20:
		return &deploymentRuntimeError{"PKI_CUSTODY_PROOF_TOO_LARGE", "native custody helper public proof exceeded the size limit"}
	default:
		return nil
	}
}

func inspectEnvironmentCustodyIdentity(ctx context.Context, cfg deploymentConfig, b environmentKubernetesBackend, binding *environmentCustodyBinding, ref *environmentCustodyStateReference, source deploymentplan.Object, image, domain, subject string, names []string) (environmentCustodyPublicState, error) {
	var empty environmentCustodyPublicState
	if binding == nil || ref == nil || binding.Generation != ref.Generation {
		return empty, environmentCreateBootstrapBlocker("independent custody inspection lacks its original generation binding")
	}
	snapshot, originalBootstrapRoot, err := readEnvironmentCustodyTransportState(cfg, b.Store, binding.Generation)
	if err != nil {
		return empty, err
	}
	selected := *binding
	if snapshot.ManagedRootSHA256 != "" {
		if selected.OpenBaoRootSHA256 != "" && selected.OpenBaoRootSHA256 != snapshot.ManagedRootSHA256 {
			return empty, environmentCreateBootstrapBlocker("inspection transport differs from its original managed OpenBao authority")
		}
		selected.OpenBaoRootSHA256 = snapshot.ManagedRootSHA256
	}
	bootstrapRoot := ""
	if !snapshot.ManagedOnly {
		bootstrapRoot = originalBootstrapRoot
	}
	job, err := environmentCustodyInspectionJob(cfg, &selected, ref, source, image, bootstrapRoot, domain, subject, names)
	if err != nil {
		return empty, err
	}
	b.RolloutTimeout, err = environmentRolloutTimeout(cfg.Values)
	if err != nil {
		return empty, err
	}
	return runEnvironmentCustodyInspection(ctx, b, job, ref)
}

// The accepted original enrollment is also available after its Pod retires.
// Use its execution profile, without requiring a finalized bootstrap credential
// or asking a stopped consumer to authenticate an inspection of its own state.
func inspectEnvironmentProductCustody(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime, l *createNormalTailProductLifecycle, output environmentCreateProductIdentity, receipt environmentProductIdentityReceipt) (environmentCustodyPublicState, error) {
	var empty environmentCustodyPublicState
	if err := validateEnvironmentProductIdentityStorage(cfg, l, output, receipt); err != nil {
		return empty, err
	}
	ref := receipt.Custody
	if runtime.Custody == nil || ref == nil || runtime.Custody.Generation != ref.Generation || runtime.Execution == nil || runtime.Execution.Store != runtime.Backend.Store {
		return empty, environmentCreateBootstrapBlocker("product observation lacks its original workload custody owner")
	}
	role := strings.TrimPrefix(output.Subject, "service:")
	original, journal, err := acceptedCreateStageForProduct(runtime.Backend.Store, runtime.Execution, l, "enroll-"+role)
	if err != nil {
		return empty, err
	}
	if original.Environment != cfg.Environment || original.Stack != cfg.Values["CLOUD_STACK_NAME"] {
		return empty, environmentCreateBootstrapBlocker("product inspection source belongs to another environment")
	}
	var source deploymentplan.Object
	for _, resource := range original.Resources {
		if resource.Desired["kind"] != "Deployment" || deploymentplan.Map(resource.Desired["metadata"])["namespace"] != ref.Namespace {
			continue
		}
		pod := environmentPKIPod(resource.Desired)
		if pod["serviceAccountName"] != ref.ServiceAccount || !environmentBootstrapOwnerUUID.MatchString(journal.Owners[resource.ID]) || l.custodyOnly(output) && receipt.EnrollmentUID != journal.Owners[resource.ID] {
			continue
		}
		for _, raw := range certIssuerObjectList(pod["containers"]) {
			container := deploymentplan.Map(raw)
			if mqttFoundationEnv(container, "PKI_STATE_BACKEND") == "openbao" && mqttFoundationEnv(container, "PKI_STATE_RECORD_PREFIX") == cfg.Environment+"/"+ref.Generation+"/"+ref.Owner && mqttFoundationEnv(container, "PKI_STATE_KV_MOUNT") == ref.Mount && mqttFoundationEnv(container, "PKI_CLIENT_IDENTITY_STATE") == ref.StatePath {
				if source != nil {
					return empty, environmentCreateBootstrapBlocker("product inspection has multiple original native execution profiles")
				}
				source = pod
			}
		}
	}
	if source == nil {
		return empty, environmentCreateBootstrapBlocker("product inspection cannot resolve its original completed enrollment profile")
	}
	public, err := inspectEnvironmentCustodyIdentity(ctx, cfg, runtime.Backend, runtime.Custody, ref, source, l.Bootstrap.Image, "", output.Subject, nil)
	if err != nil {
		return empty, err
	}
	if l.custodyOnly(output) {
		// The receipt authenticates the original enrollment. inspect-admitted
		// verifies today's committed identity, which may have since renewed.
		proof, e := readProductIdentityProof(runtime.Backend.Store, l, role)
		if e != nil || proof.OwnerUID != receipt.EnrollmentUID || proof.Subject != output.Subject || proof.Row.Fingerprint != receipt.CertificateSHA256 {
			return empty, environmentCreateBootstrapBlocker("original product enrollment observation differs from its committed identity")
		}
	}
	return public, nil
}
