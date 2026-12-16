package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Recovery is bound to the completed creation's original controller and init
// receipt. No inferred generation, alternate store or newly generated key is
// accepted. This function only reads, and is also used before restart admission.
func readUpgradeOpenBaoShare(store secretStore, controllerUID string) ([]byte, string, error) {
	bad := func() ([]byte, string, error) {
		return nil, "", &deploymentplan.Blocker{ID: "deployment.pki.openbao-recovery", Cause: "original OpenBao initialization receipt and retained unseal share cannot be matched", Next: "restore the selected environment's original completed-create evidence and unseal material before a controlled OpenBao update"}
	}
	read := func(name string) ([]byte, error) {
		path, err := privateDeploymentStatePath(store.Environment, "openbao/"+name)
		if err != nil || path != filepath.Join(store.Root, "openbao", name) {
			return nil, errors.New("invalid OpenBao custody path")
		}
		return readBoundedEnvironmentFile(path, true)
	}
	raw, err := read("init.json")
	if err != nil || controllerUID == "" {
		return bad()
	}
	var init struct {
		Keys []string `json:"unseal_keys_b64"`
	}
	if json.Unmarshal(raw, &init) != nil || len(init.Keys) != 1 {
		return bad()
	}
	key, err := read("unseal-key")
	if err != nil || string(bytes.TrimSpace(key)) != init.Keys[0] {
		return bad()
	}
	decoded, err := base64.StdEncoding.DecodeString(init.Keys[0])
	if err != nil || len(decoded) < 16 {
		return bad()
	}
	digest := environmentPreflightBytesSHA256(raw)
	paths, err := filepath.Glob(filepath.Join(store.Root, "deployment/create/executions/*/*/journal.json"))
	if err != nil {
		return bad()
	}
	matched := false
	for _, path := range paths {
		rel, err := filepath.Rel(store.Root, path)
		if err != nil {
			return bad()
		}
		if verified, err := privateDeploymentStatePath(store.Environment, rel); err != nil || verified != path {
			return bad()
		}
		var journal environmentCreateJournal
		if readEnvironmentPreflightJSON(path, &journal) != nil || journal.Schema != environmentCreateJournalSchema ||
			journal.Environment != store.Environment || journal.Stack != "video-cloud-"+store.Environment ||
			journal.CompletedAt.IsZero() || !environmentPreflightDigest.MatchString(journal.PlanSHA256) ||
			filepath.Base(filepath.Dir(filepath.Dir(path))) != journal.PlanSHA256 {
			continue
		}
		for _, entry := range journal.Entries {
			if entry.Key != "openbao-initialize" || entry.State != "completed" || entry.CompletedAt.IsZero() {
				continue
			}
			var proof deploymentplan.Object
			if json.Unmarshal(entry.Receipt, &proof) != nil || proof["statefulset_uid"] != controllerUID || proof["init_sha256"] != digest || proof["unseal_ref"] != "openbao/unseal-key" {
				continue
			}
			if matched {
				return bad()
			}
			matched = true
		}
	}
	if !matched {
		return bad()
	}
	return bytes.TrimSpace(key), digest, nil
}

// Both recovery and upgrade bind the write to this exact replacement.
// Never derive authority from the Pod name or phase alone.
type openBaoRestart struct {
	PlanSHA       string `json:"plan_sha256"`
	ControllerUID string `json:"controller_uid"`
	PodUID        string `json:"pod_uid"`
	Revision      string `json:"revision"`
	InitSHA       string `json:"init_sha256"`
}

func openBaoRecoveryError(cause string) error {
	return &deploymentplan.Blocker{ID: "deployment.pki.openbao-recovery", Cause: cause, Next: "inspect the original plan, owner, storage and unseal evidence before retrying"}
}

func openBaoUpdate(plan *deploymentplan.Plan) (deploymentplan.Resource, error) {
	for _, r := range plan.Resources {
		if r.ID == "StatefulSet/"+plan.Stack+"-secrets/openbao" && environmentOnDeleteUpdate(r) && r.UID != "" && envObjectReplicas(r.Desired) == 1 {
			return r, nil
		}
	}
	return deploymentplan.Resource{}, openBaoRecoveryError("an explicit single-writer OnDelete OpenBao update is required")
}

type openBaoRead func(context.Context, string) (deploymentplan.Object, error)

func inspectOpenBaoRestart(ctx context.Context, plan *deploymentplan.Plan, read openBaoRead) (openBaoRestart, error) {
	var target openBaoRestart
	r, err := openBaoUpdate(plan)
	if err != nil {
		return target, err
	}
	controller, err := read(ctx, r.ID)
	ns := plan.Stack + "-secrets"
	meta := deploymentplan.Map(controller["metadata"])
	status := deploymentplan.Map(controller["status"])
	if err != nil || deploymentplan.ID(controller) != r.ID || meta["uid"] != r.UID || meta["deletionTimestamp"] != nil || meta["generation"] == nil || status["observedGeneration"] != meta["generation"] || !deploymentplan.Matches(r.Desired, controller) {
		return target, openBaoRecoveryError("original OpenBao controller or admitted template changed")
	}
	pod, err := read(ctx, "Pod/"+ns+"/openbao-0")
	pm := deploymentplan.Map(pod["metadata"])
	uid := deploymentplan.String(pm["uid"])
	rev := deploymentplan.String(status["updateRevision"])
	if err != nil || validateOpenBaoPodOwner(controller, pod) != nil ||
		pm["name"] != "openbao-0" || pm["namespace"] != ns || !environmentBootstrapOwnerUUID.MatchString(uid) ||
		rev == "" || deploymentplan.Map(pm["labels"])["controller-revision-hash"] != rev ||
		deploymentplan.Map(pod["status"])["phase"] != "Running" {
		return target, openBaoRecoveryError("original OpenBao Pod or controller revision is unavailable")
	}
	wanted, actual := environmentPKIPod(r.Desired), deploymentplan.Map(pod["spec"])
	for _, group := range []string{"containers", "initContainers"} {
		if len(certIssuerObjectList(wanted[group])) != len(certIssuerObjectList(actual[group])) || wanted[group] != nil && !deploymentplan.Matches(deploymentplan.Object{"kind": "Pod", "spec": deploymentplan.Object{group: wanted[group]}}, deploymentplan.Object{"kind": "Pod", "spec": actual}) {
			return target, openBaoRecoveryError("OpenBao Pod differs from admitted " + group)
		}
	}
	if err := checkOpenBaoStorage(ctx, plan, r, pod, read); err != nil {
		return target, err
	}
	return openBaoRestart{PlanSHA: plan.SHA256(), ControllerUID: r.UID, PodUID: uid, Revision: rev}, nil
}

func checkOpenBaoStorage(ctx context.Context, plan *deploymentplan.Plan, r deploymentplan.Resource, pod deploymentplan.Object, read openBaoRead) error {
	ns := plan.Stack + "-secrets"
	wanted, actual := environmentPKIPod(r.Desired), deploymentplan.Map(pod["spec"])
	// Check each original volume by name, UID and bound native volume.
	claims := map[string]string{}
	for _, v := range certIssuerObjectList(wanted["volumes"]) {
		v := deploymentplan.Map(v)
		if claim := deploymentplan.String(deploymentplan.Map(v["persistentVolumeClaim"])["claimName"]); claim != "" {
			claims[deploymentplan.String(v["name"])] = claim
		}
	}
	for _, v := range certIssuerObjectList(deploymentplan.Map(r.Desired["spec"])["volumeClaimTemplates"]) {
		name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(v)["metadata"])["name"])
		claims[name] = name + "-openbao-0"
	}
	if claims["data"] == "" || claims["audit"] == "" {
		return openBaoRecoveryError("OpenBao data or audit storage is missing")
	}
	checked := map[string]bool{}
	for _, v := range certIssuerObjectList(actual["volumes"]) {
		v := deploymentplan.Map(v)
		name := deploymentplan.String(v["name"])
		claim := deploymentplan.String(deploymentplan.Map(v["persistentVolumeClaim"])["claimName"])
		if claim == "" {
			continue
		}
		if claims[name] != claim {
			return openBaoRecoveryError("OpenBao Pod claim mapping changed")
		}
		delete(claims, name)
		id := "PersistentVolumeClaim/" + ns + "/" + claim
		if checked[id] {
			continue
		}
		for _, p := range plan.Resources {
			if p.ID != id || p.Action != "retain" || p.UID == "" {
				continue
			}
			live, e := read(ctx, id)
			m := deploymentplan.Map(live["metadata"])
			volume := deploymentplan.String(deploymentplan.Map(p.Baseline["spec"])["volumeName"])
			if e == nil && m["uid"] == p.UID && m["deletionTimestamp"] == nil && volume != "" && deploymentplan.Map(live["spec"])["volumeName"] == volume && deploymentplan.Map(live["status"])["phase"] == "Bound" {
				checked[id] = true
			}
		}
		if !checked[id] {
			return openBaoRecoveryError("original bound OpenBao storage cannot be verified")
		}
	}
	if len(claims) != 0 {
		return openBaoRecoveryError("OpenBao Pod lacks a required claim")
	}
	return nil
}
func inspectOpenBaoCustody(ctx context.Context, c *compiledEnvironmentDeployment) (openBaoRestart, []byte, error) {
	t, err := inspectOpenBaoRestart(ctx, c.Plan, c.Backend.Read)
	if err != nil {
		return t, nil, err
	}
	key, sha, err := readUpgradeOpenBaoShare(c.Store, t.ControllerUID)
	t.InitSHA = sha
	return t, key, err
}

type openBaoCommand func(context.Context, []byte, string) ([]byte, error)
type openBaoSeal struct {
	Initialized *bool  `json:"initialized"`
	Sealed      *bool  `json:"sealed"`
	Type        string `json:"type"`
	Threshold   int    `json:"t"`
	Shares      int    `json:"n"`
	Progress    int    `json:"progress"`
}

func readOpenBaoSeal(ctx context.Context, exec openBaoCommand) (bool, error) {
	raw, err := exec(ctx, nil, `set +e; bao status -format=json; result=$?; [ "$result" -eq 0 ] || [ "$result" -eq 2 ]`)
	if err != nil {
		return false, err
	}
	var s openBaoSeal
	if json.Unmarshal(raw, &s) != nil || s.Initialized == nil || !*s.Initialized || s.Sealed == nil || s.Type != "shamir" || s.Threshold != 1 || s.Shares != 1 || s.Progress != 0 {
		return false, openBaoRecoveryError("unverified, uninitialized, partial or unsupported OpenBao seal state")
	}
	return *s.Sealed, nil
}

// Retry only TLS startup. Never repeat an ambiguous unseal write.
func unsealOpenBaoRestart(ctx context.Context, store secretStore, t openBaoRestart, exec openBaoCommand, guard func() ([]byte, error)) error {
	rel := filepath.Join("deployment/rollback", t.PlanSHA, "openbao-unseal-"+t.PodUID)
	intent, err := privateDeploymentStatePath(store.Environment, rel+"-intent.json")
	if err != nil || intent != filepath.Join(store.Root, rel+"-intent.json") {
		return openBaoRecoveryError("private unseal journal is unavailable")
	}
	var sealed bool
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		sealed, err = readOpenBaoSeal(ctx, exec)
		if err == nil {
			break
		}
		var b *deploymentplan.Blocker
		if !errors.As(err, &b) || b.ID != "deployment.create.openbao" {
			return err
		}
		select {
		case <-ctx.Done():
			return openBaoRecoveryError("OpenBao TLS status unavailable within rollout deadline")
		case <-time.After(time.Second):
		}
	}
	if !sealed {
		if _, err := guard(); err != nil {
			return err
		}
		if _, err := os.Lstat(intent); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		var previous openBaoRestart
		if readEnvironmentPreflightJSON(intent, &previous) != nil || previous != t {
			return openBaoRecoveryError("prior unseal intent changed")
		}
	} else {
		key, err := guard()
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, e := os.Lstat(filepath.Join(store.Root, rel+"-complete.json")); !errors.Is(e, os.ErrNotExist) {
			return openBaoRecoveryError("a completed unseal already exists for this Pod; inspect current seal state")
		}
		if len(key) == 0 || writeEnvironmentPreflightImmutableJSON(intent, t) != nil || syncEnvironmentPreflightDirectory(filepath.Dir(intent)) != nil {
			return openBaoRecoveryError("unseal intent unavailable or already recorded; inspect uncertain outcome without replay")
		}
		body, _ := json.Marshal(map[string]string{"key": string(key)})
		if _, err := exec(ctx, body, "bao write -format=json sys/unseal -"); err != nil {
			return openBaoRecoveryError("original-share unseal outcome uncertain; check exact Pod before recovery")
		}
		if sealed, err := readOpenBaoSeal(ctx, exec); err != nil || sealed {
			return openBaoRecoveryError("OpenBao did not verify initialized and unsealed after the single write")
		}
		if _, err := guard(); err != nil {
			return err
		}
	}
	raw, _ := json.Marshal(t)
	return writeEnvironmentCreateDerivedPrivateFile(store, rel+"-complete.json", raw)
}

func restoreOpenBaoRestart(ctx context.Context, c *compiledEnvironmentDeployment, t openBaoRestart, admit func(context.Context) error) error {
	guard := func() ([]byte, error) {
		current, key, err := inspectOpenBaoCustody(ctx, c)
		if err != nil {
			return nil, err
		}
		if current != t {
			return nil, openBaoRecoveryError("OpenBao Pod, storage or custody changed after admission")
		}
		if err := admit(ctx); err != nil {
			return nil, err
		}
		// Check the Pod again after the volume reads and Lease round trips.
		pod, err := c.Backend.Read(ctx, "Pod/"+c.Plan.Stack+"-secrets/openbao-0")
		meta := deploymentplan.Map(pod["metadata"])
		if err != nil || meta["uid"] != t.PodUID || meta["deletionTimestamp"] != nil ||
			deploymentplan.Map(meta["labels"])["controller-revision-hash"] != t.Revision {
			return nil, openBaoRecoveryError("OpenBao Pod changed before original-share use")
		}
		return key, nil
	}
	return unsealOpenBaoRestart(ctx, c.Store, t, openBaoRestartCommand(c), guard)
}

// Shared by the read-only preflight, immediate recheck and last check before
// conditional deletion. A retained Pod never grants restart or unseal authority.
func checkUpgradeOpenBaoRecovery(ctx context.Context, c *compiledEnvironmentDeployment) error {
	p := c.Plan
	if p.Operation != "upgrade" {
		return nil
	}
	for _, r := range p.Resources {
		if !environmentOnDeleteUpdate(r) {
			continue
		}
		selected, err := openBaoUpdate(p)
		if err != nil || selected.ID != r.ID || c.Configuration.Environment != p.Environment || c.Store.Environment != p.Environment || c.Configuration.Values["CLOUD_STACK_NAME"] != p.Stack {
			return openBaoRecoveryError("single-writer OpenBao target does not match the selected upgrade")
		}
		if _, _, err := readUpgradeOpenBaoShare(c.Store, r.UID); err != nil {
			return err
		}
		ns := p.Stack + "-secrets"
		if err := c.Backend.checkEnvironmentAccess(ctx, environmentAccessRequirement{Resource: "pods", Namespace: ns, Name: "openbao-0", Verb: "create"}, "exec"); err != nil {
			return err
		}
		pod, err := c.Backend.Read(ctx, "Pod/"+ns+"/openbao-0")
		if err != nil || deploymentplan.Map(r.Baseline["metadata"])["uid"] != r.UID || validateOpenBaoPodOwner(r.Baseline, pod) != nil {
			return openBaoRecoveryError("cannot verify original OpenBao Pod before restart")
		}
		if err := checkOpenBaoStorage(ctx, p, r, pod, c.Backend.Read); err != nil {
			return err
		}
		sealed, err := readOpenBaoSeal(ctx, openBaoRestartCommand(c))
		if err != nil || sealed {
			return openBaoRecoveryError("original OpenBao must be initialized, unsealed and using single-share Shamir before restart")
		}
	}
	return nil
}

func openBaoRestartCommand(c *compiledEnvironmentDeployment) openBaoCommand {
	return func(ctx context.Context, in []byte, script string) ([]byte, error) {
		return environmentCreateOpenBaoExec(ctx, c.Configuration, c.Backend, in, script)
	}
}

func checkOpenBaoExecutionOwner(ctx context.Context, c *compiledEnvironmentDeployment) error {
	admission, err := admittedEnvironmentExecution(ctx, c)
	if err != nil {
		return err
	}
	var owner deploymentplan.ExecutionOwner
	path, err := privateDeploymentStatePath(c.Store.Environment, "deployment/.execution-active/owner.json")
	if err != nil || !admission.claimed.Load() || readExecutionJSON(path, &owner) != nil ||
		owner.PlanSHA256 != admission.planSHA256 || owner.Stack != c.Plan.Stack || owner.Environment != c.Plan.Environment ||
		owner.Lease.ResourceID != "Lease/"+c.Plan.Stack+"-video-cloud/rtk-deployment-execution" ||
		owner.Lease.UID == "" || !strings.HasPrefix(owner.Lease.Holder, owner.PlanSHA256+":") {
		return openBaoRecoveryError("original admitted execution owner is missing or changed")
	}
	lease := environmentExecutionLease{backend: c.Backend, id: owner.Lease.ResourceID, uid: owner.Lease.UID, holder: owner.Lease.Holder}
	return lease.Check(ctx)
}

func upgradeOpenBaoBackend(c *compiledEnvironmentDeployment) environmentKubernetesBackend {
	b := c.Backend
	if c.Plan.Operation != "upgrade" {
		return b
	}
	// Only an explicit update may install the restart hooks.
	for _, r := range c.Plan.Resources {
		if !environmentOnDeleteUpdate(r) {
			continue
		}
		admit := func(ctx context.Context) error { return checkOpenBaoExecutionOwner(ctx, c) }
		b.openBaoBeforeRestart = func(ctx context.Context) error {
			if err := checkUpgradeOpenBaoRecovery(ctx, c); err != nil {
				return err
			}
			return admit(ctx)
		}
		b.OpenBaoReplacementReady = func(ctx context.Context, controller, pod deploymentplan.Object) error {
			if err := admit(ctx); err != nil {
				return err
			}
			t, _, err := inspectOpenBaoCustody(ctx, c)
			if err != nil {
				return err
			}
			if t.PodUID != deploymentplan.Map(pod["metadata"])["uid"] || t.ControllerUID != deploymentplan.Map(controller["metadata"])["uid"] {
				return openBaoRecoveryError("replacement changed while waiting for OpenBao")
			}
			return restoreOpenBaoRestart(ctx, c, t, admit)
		}
		break
	}
	return b
}
