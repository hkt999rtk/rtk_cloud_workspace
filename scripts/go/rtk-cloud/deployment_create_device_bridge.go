package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const deviceTickPath = "deployment/crl/watch/device-tick.json"

type deviceTick struct {
	Origin                                              deviceOrigin
	Native                                              bool
	Environment, Plan, UID, Issuer, Pin, Digest, Number string
	Checked, NextUpdate                                 time.Time
}
type deviceBridge struct {
	deviceTick
	Image, Spec string
	CA          environmentCreateRegisteredIssuer
	preWorker   bool // set only after verifying the admitted pinned legacy release
}

// This reviewed source implements App and Server scans only, even when
// Device pins are present. Absence of logs never grants a writer authority.
const preDeviceWorkerRevision = "0fb8e0a056063d99bc49f1194433e6f29da073f2"

// Only an authenticated original release can establish the legacy exception.
// The live image must also match the accepted stage, checked by deviceController.
func originalPreWorkerController(e *environmentCreateExecution, d deploymentplan.Object) (bool, error) {
	plan, _, err := loadEnvironmentCreateAdmittedGeneration(e.Store, e.Journal.PlanSHA256, e.Journal.ArtifactSHA256)
	if err != nil || !supportsPKIMaintenance(e.Store.Environment) || plan.Environment != e.Store.Environment || plan.Stack != e.Journal.Stack || plan.Release.Environment != plan.Environment || plan.Release.Stack != plan.Stack {
		return false, errors.New("Device controller requires the original admitted release")
	}
	image := plan.Release.Images["LKE_VIDEO_CLOUD_IMAGE"]
	if image.SourceRevision != preDeviceWorkerRevision {
		return false, nil
	}
	c := managedNamedField(environmentPKIPod(d)["containers"], "pki-controller")
	if !strings.HasPrefix(image.Reference, "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:") || !crlScheduleImage.MatchString(image.Reference) {
		return false, errors.New("legacy Device controller image differs from its original release")
	}
	// A newer accepted image has to prove native readiness. Its exact
	// desired image and UID must still match the accepted child below.
	return image.Reference == c["image"], nil
}

// A continuation can legitimately change the transport. Only follow an
// recorded successor of the original UID, never an inferred live template.
func (r *maintenanceRuntime) deviceController(ctx context.Context, e *environmentCreateExecution, image string) (deploymentplan.Object, bool, error) {
	const stage = "kubernetes/transport-managed-hosts"
	id := "Deployment/" + e.Journal.Stack + "-video-cloud/pki-controller"
	bad := errors.New("device-controller-ownership-or-configuration-changed")
	p, j, err := managedTransportPostAcceptedStage(e.Store, e, stage)
	if err != nil {
		return nil, false, err
	}
	uid := j.Owners[id]
	if uid == "" {
		return nil, false, bad
	}
	d, err := r.read(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if deploymentplan.ID(d) != id || deploymentplan.Map(d["metadata"])["uid"] != uid {
		return nil, false, bad
	}
	// Authenticate the pins separately from the admitted worker capability.
	// A missing scan must never switch a native controller into bridge mode.
	root, err := originalDeviceRoot(e, r)
	if err != nil {
		return nil, false, err
	}
	pinned := createDeviceControllerMatches(d, root)
	native := pinned
	if pinned {
		legacy, err := originalPreWorkerController(e, d)
		if err != nil {
			return nil, false, err
		}
		native = !legacy
	}
	if !native && !bridgeControllerMatches(d, e.Journal.Environment, image, pinned) {
		return nil, false, bad
	}
	var written completedRecordedSuccessorStage
	for i := len(e.Journal.Entries) - 1; i >= 0; i-- {
		x := e.Journal.Entries[i]
		if x.Key == stage {
			break
		}
		// A failed API rollout can leave a verified Controller write after
		// the last completed ACK handoff. A newer completed owner wins.
		if x.Key == "kubernetes/workload" && x.State == "pending" {
			pending := map[string]completedRecordedSuccessorStage{}
			if err := includeApplicationWorkloadWrites(e, pending); err != nil {
				return nil, false, err
			}
			written = pending[x.Key]
		}
		if !strings.HasPrefix(x.Key, "kubernetes/") || x.State != "completed" {
			continue
		}
		owners := deploymentplan.Map(jsonRawObject(x.Receipt)["owners"])
		if _, ok := owners[id]; !ok {
			continue
		}
		p, j, err = managedTransportPostAcceptedStage(e.Store, e, x.Key)
		if err != nil || j.Owners[id] != uid {
			return nil, false, bad
		}
		break
	}
	for _, v := range p.Resources {
		if v.ID != id {
			continue
		}
		desired, err := deviceControllerIntent(p, v, uid, written)
		if err != nil {
			return nil, false, err
		}
		if pinned {
			// Only add the three verified pins to an accepted recipe. A valid
			// digest in the live Pod alone does not identify an admitted image.
			desired = deploymentplan.Clone(desired)
			c := managedNamedField(environmentPKIPod(desired)["containers"], "pki-controller")
			if c == nil || !crlScheduleImage.MatchString(deploymentplan.String(c["image"])) {
				return nil, false, bad
			}
			c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(deviceControllerPins(root)))
		}
		if deploymentplan.Matches(desired, d) {
			return d, native, nil
		}
	}
	return nil, false, bad
}

// The incomplete child supplies evidence of only its recorded writes.
// Retain the parent Release, same-UID baseline chain and live checks.
func deviceControllerIntent(parent *deploymentplan.Plan, v deploymentplan.Resource, uid string, written completedRecordedSuccessorStage) (deploymentplan.Object, error) {
	if !written.Written {
		return v.Desired, nil
	}
	p := written.Plan
	if p == nil || p.Environment != parent.Environment || p.Stack != parent.Stack || p.ReleaseSHA256 != parent.ReleaseSHA256 || p.ConfigurationSHA256 != parent.ConfigurationSHA256 || written.Journal.Owners[v.ID] != uid {
		return nil, errors.New("device-controller-workload-lineage-changed")
	}
	base := []activeTransportRenewalResource{{ID: v.ID, UID: uid, Before: v.Desired, Desired: v.Desired}}
	folded, err := foldCompletedRecordedSuccessors(base, []completedRecordedSuccessorStage{written})
	if err != nil {
		return nil, err
	}
	return folded[0].Desired, nil
}

// Pinned legacy callers have already verified all three pins against
// the original Root. Preserve every other legacy workload constraint.
func bridgeControllerMatches(d deploymentplan.Object, env, image string, pinned bool) bool {
	spec := environmentPKIPod(d)
	c := managedNamedField(spec["containers"], "pki-controller")
	if c["envFrom"] != nil || spec["serviceAccountName"] != "pki-controller" || len(certIssuerObjectList(spec["containers"])) != 1 || mqttFoundationEnv(c, "PKI_ENVIRONMENT") != env || image != "" && c["image"] != image || deploymentplan.Map(d["metadata"])["deletionTimestamp"] != nil || deploymentplan.Map(d["spec"])["replicas"] != float64(1) || deploymentplan.Map(d["spec"])["paused"] == true || !retainedSnapshotReady(d) {
		return false
	}
	if pinned {
		return true
	}
	for _, v := range certIssuerObjectList(c["env"]) {
		switch deploymentplan.Map(v)["name"] {
		case "PKI_DEVICE_ROOT_ID", "PKI_DEVICE_ROOT_SHA256", "PKI_FIXED_DEVICE_ROOT_TRUST", "PKI_DEV_FIXED_DEVICE_ROOT_TRUST":
			return false
		}
	}
	return true
}

func deviceManifest(cfg deploymentConfig, ns string, meta deploymentplan.Object, container, setting string) bool {
	labels := deploymentplan.Map(meta["labels"])
	if ns != cfg.Values["CLOUD_STACK_NAME"]+"-video-cloud" || labels["rtk.realtek.com/stack"] != cfg.Values["CLOUD_STACK_NAME"] {
		return false
	}
	return labels["app.kubernetes.io/name"] == "video-cloud-api-pki" && container == "app" && setting == "VIDEO_CLOUD_AUTH_CRL_MANIFEST" || labels["app.kubernetes.io/name"] == "mqtt-pki" && container == "pkibroker" && setting == "PKI_BROKER_DEVICE_CRL_MANIFEST"
}

func validDeviceInventory(inv crlMaintenanceInventory, root environmentCreateRegisteredIssuer) bool {
	if len(inv.Issuers) != 1 || len(inv.Public) != 0 || len(inv.Consumers) != 2 || inv.Restart || len(inv.Required["device"]) != 2 {
		return false
	}
	i := inv.Issuers[0].Issuer
	if i.ID != root.ID || i.Status != "active" || i.Reference != root.Reference || i.Certificate != root.Certificate || i.RootFingerprint != root.RootFingerprint || i.Environment != root.Environment || i.BundleVersion != root.BundleVersion || i.Document["signer_provider"] != "openbao" {
		return false
	}
	paths := map[string]string{"video-cloud-api": "/run/pki-state/device-root-crl.json", "pkibroker": "/run/pki-state/device-crl.json"}
	for _, c := range inv.Consumers {
		if !c.Custody || c.PodUID == "" || c.IssuerID != root.ID || c.StatePath == "" || paths[c.ConsumerID] != c.StatePath || !slices.Contains(inv.Required["device"], c.ConsumerID) {
			return false
		}
		delete(paths, c.ConsumerID)
	}
	return len(paths) == 0
}

func (r *maintenanceRuntime) deviceACKs(ctx context.Context, c createRootCRLRecord) bool {
	a, err := r.publishedCRLAcknowledgments(ctx, crlMaintenanceInventory{ResumeIssuers: map[string]bool{c.IssuerID: true}}, map[string]createRootCRLRecord{c.IssuerID: c})
	return err == nil && slices.Contains(a[c.IssuerID], "video-cloud-api") && slices.Contains(a[c.IssuerID], "pkibroker")
}

func deviceAgent(env string) string {
	return fmt.Sprintf("gui/%d/com.rtk-cloud.crl-create-device.%s", os.Getuid(), env)
}
func (r *maintenanceRuntime) checkDeviceTick(ctx context.Context, e *environmentCreateExecution, root environmentCreateRegisteredIssuer, c createRootCRLRecord, t deviceTick, now time.Time) error {
	d, native, err := r.deviceController(ctx, e, "")
	if err != nil {
		return errors.New("device-original-controller-unverified")
	}
	if native {
		if t.UID != deploymentplan.Map(d["metadata"])["uid"] || t.Issuer != root.ID || t.Pin != root.RootFingerprint || t.Environment != root.Environment {
			return errors.New("device-native-owner-changed")
		}
		return r.nativeDeviceReady(ctx, d, root, c, now)
	}
	loaded := r.agentLoaded
	if loaded == nil {
		loaded = createWatchLoaded
	}
	if t.Native || !t.matches(e, root, d, c) || t.Checked.After(now) || now.Sub(t.Checked) >= 45*time.Minute || !loaded(ctx, deviceAgent(r.cfg.Environment)) {
		return errors.New("device-renewal-missing-failed-or-stale")
	}
	if !r.deviceACKs(ctx, c) {
		return errors.New("device-crl-ack-missing")
	}
	return nil
}

func (t deviceTick) matches(e *environmentCreateExecution, root environmentCreateRegisteredIssuer, d deploymentplan.Object, c createRootCRLRecord) bool {
	return t.Environment == root.Environment && t.Plan == e.Journal.PlanSHA256 && t.UID != "" && t.UID == deploymentplan.Map(d["metadata"])["uid"] && t.Issuer == root.ID && t.Pin == root.RootFingerprint && t.Digest != "" && t.Digest == c.Digest && t.Number == c.Number && t.NextUpdate.Equal(c.NextUpdate) && !t.Checked.Before(e.Journal.AdmittedAt)
}

func (r *maintenanceRuntime) runDeviceTick(ctx context.Context, plan, image, revision string, out, diagnostics io.Writer) error {
	e, err := r.deviceOwner(plan)
	if err != nil {
		return err
	}
	root, err := originalDeviceRoot(e, r)
	if err != nil {
		return err
	}
	d, native, err := r.deviceController(ctx, e, image)
	if err != nil {
		return err
	}
	pinnedBridge := !native && createDeviceControllerMatches(d, root)
	if pinnedBridge && (image == "" || revision != preDeviceWorkerRevision) {
		return errors.New("Device bridge requires the admitted pre-worker helper revision")
	}
	var prior deviceTick
	have := maintenanceRead(r.store, deviceTickPath, &prior) == nil && prior.Plan == plan
	uid := deploymentplan.String(deploymentplan.Map(d["metadata"])["uid"])
	origin := devicePrefix(e, len(e.Journal.Entries))
	if have && prior.Native && pinnedBridge {
		return errors.New("cannot demote a pinned native Device controller")
	}
	if have {
		if prior.Environment != root.Environment || prior.UID != uid || prior.Issuer != root.ID || prior.Pin != root.RootFingerprint {
			return errors.New("Device heartbeat identity changed")
		}
		if prior.Origin != (deviceOrigin{}) {
			if !prior.Origin.valid(e) {
				return errors.New("Device journal prefix changed")
			}
			if applicationRoutingReview(e.Journal) == "" {
				origin = prior.Origin
			}
		}
	}
	now := time.Now().UTC()
	c, issues := readDeviceCRL(ctx, r, root, now)
	tick := deviceTick{Environment: root.Environment, Plan: plan, Issuer: root.ID, Pin: root.RootFingerprint, UID: uid, Origin: origin, Digest: c.Digest, Number: c.Number, NextUpdate: c.NextUpdate}
	if native {
		if err := r.nativeDeviceReady(ctx, d, root, c, now); err != nil {
			return err
		}
		tick.Native = true
	} else if len(issues) != 0 || !r.deviceACKs(ctx, c) || !have || !prior.matches(e, root, d, c) {
		b := &deviceBridge{deviceTick: tick, Image: image, Spec: deploymentplan.Digest(d["spec"]), preWorker: pinnedBridge}
		r.device = b
		if err := runConfiguredCRLMaintenance(ctx, r, true, true, image, revision, 0, out, diagnostics); err != nil {
			return err
		}
		tick = b.deviceTick
	}
	tick.Checked = time.Now().UTC()
	tick.NextUpdate = tick.NextUpdate.UTC()
	if err := maintenanceWrite(r.store, deviceTickPath, tick); err != nil {
		return err
	}
	var persisted deviceTick
	if maintenanceRead(r.store, deviceTickPath, &persisted) != nil || persisted != tick {
		return errors.New("Device maintenance heartbeat readback failed")
	}
	return json.NewEncoder(out).Encode(tick)
}

func (r *maintenanceRuntime) renewDevice(ctx context.Context) error {
	b, e := r.device, r.createExecution
	if r.lease == nil || r.lease.Check(ctx) != nil {
		return errors.New("original Device maintenance owner required")
	}
	if e == nil {
		var err error
		e, err = archivedDeviceOwner(r.store, b.deviceTick)
		if err != nil {
			return err
		}
		if err = r.checkMaintenanceCustody(ctx); err != nil {
			return err
		}
	} else if e.Check(ctx) != nil {
		return errors.New("original Device maintenance owner required")
	}
	if e.Journal.PlanSHA256 != b.Plan || !legacyDeviceCheckpoint(e) || !b.Origin.valid(e) {
		return errors.New("original Device maintenance owner required")
	}
	root, err := originalDeviceRoot(e, r)
	if err != nil || root.ID != b.Issuer || root.RootFingerprint != b.Pin {
		return errors.New("original Device issuer changed")
	}
	d, native, err := r.deviceController(ctx, e, b.Image)
	if err != nil || native || !b.sameController(d) || b.preWorker != createDeviceControllerMatches(d, root) {
		return errors.New("original Device controller changed")
	}
	var doc map[string]any
	if err := maintenanceRead(e.Store, "deployment/create/"+b.Plan+"/bootstrap/openbao_tls/root-active.json", &doc); err != nil {
		return err
	}
	b.CA, err = environmentCreateRegisteredIssuerFromMap(doc, "")
	if err != nil {
		return err
	}
	if err = b.checkTransport(d); err != nil {
		return err
	}
	if r.createExecution != nil {
		if _, err := readInitializedCreateCustodyBinding(r.cfg, r.store, b.Plan, e); err != nil {
			return err
		}
	}
	inv, err := r.observe(ctx)
	if err != nil {
		return err
	}
	if !validDeviceInventory(inv, root) {
		return errors.New("original Device issuer, consumers or required policy differ")
	}
	inv.ResumeIssuers = map[string]bool{root.ID: true}
	records := map[string]createRootCRLRecord{}
	r.renewBefore = time.Now().UTC().Add(24 * time.Hour)
	if err := r.recoverOnline(ctx, inv, records); err != nil {
		return err
	}
	if err := r.converge(ctx, inv, records); err != nil {
		return err
	}
	return r.confirmDeviceRenewal(ctx, root, records[root.ID])
}

func (r *maintenanceRuntime) confirmDeviceRenewal(ctx context.Context, root environmentCreateRegisteredIssuer, expected createRootCRLRecord) error {
	b := r.device
	c, issues := readDeviceCRL(ctx, r, root, time.Now().UTC())
	if len(issues) > 0 || c.Digest != expected.Digest || !r.deviceACKs(ctx, c) {
		return errors.New("Device renewal readback or acknowledgments incomplete")
	}
	if err := r.lease.Check(ctx); err != nil {
		return err
	}
	b.Digest, b.Number, b.NextUpdate = c.Digest, c.Number, c.NextUpdate.UTC()
	return nil
}

func (b *deviceBridge) sameController(d deploymentplan.Object) bool {
	return b.UID != "" && deploymentplan.Map(d["metadata"])["uid"] == b.UID && deploymentplan.Digest(d["spec"]) == b.Spec
}

// The managed issuer adds a direct pin without removing the bundle pin.
// Require the state pin and at least one server pin, all explicit and identical.
func deviceTransportPinsMatch(c deploymentplan.Object, root string) bool {
	const bundle = "OPENBAO_SERVER_BUNDLE_ROOT_SHA256"
	const direct = "OPENBAO_SERVER_PKI_ROOT_SHA256"
	const state = "PKI_STATE_OPENBAO_SERVER_PKI_ROOT_SHA256"
	seen := map[string]bool{}
	for _, raw := range certIssuerObjectList(c["env"]) {
		field := deploymentplan.Map(raw)
		name := deploymentplan.String(field["name"])
		if name != bundle && name != direct && name != state {
			continue
		}
		if seen[name] || field["valueFrom"] != nil || field["value"] != root {
			return false
		}
		seen[name] = true
	}
	return seen[state] && (seen[bundle] || seen[direct])
}

func (b *deviceBridge) checkTransport(d deploymentplan.Object) error {
	ca := b.CA
	c := managedNamedField(environmentPKIPod(d)["containers"], "pki-controller")
	block, rest := pem.Decode([]byte(ca.Certificate))
	bad := errors.New("original active OpenBao TLS anchor required")
	if !deviceTransportPinsMatch(c, ca.RootFingerprint) || ca.Environment != b.Environment || ca.Domain != "openbao_tls" || ca.Kind != "root" || ca.Status != "active" || block == nil || block.Type != "CERTIFICATE" || len(rest) > 0 {
		return bad
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !cert.IsCA || cert.CheckSignatureFrom(cert) != nil || environmentPreflightBytesSHA256(cert.Raw) != ca.RootFingerprint || time.Now().Before(cert.NotBefore) || !time.Now().Before(cert.NotAfter) {
		return bad
	}
	return nil
}

// The bootstrap bundle includes two anchors. Narrow only the short-lived
// helper to the active public anchor, retaining the projected auth audience.
func (b *deviceBridge) manifest(cfg deploymentConfig, image string, raw []byte) ([]byte, error) {
	var d deploymentplan.Object
	if cfg.Environment != b.Environment || image != b.Image || b.Native || json.Unmarshal(raw, &d) != nil || !b.sameController(d) {
		return nil, errors.New("Device helper owner changed")
	}
	root := environmentCreateRegisteredIssuer{ID: b.Issuer, RootFingerprint: b.Pin}
	if b.preWorker != createDeviceControllerMatches(d, root) || !bridgeControllerMatches(d, b.Environment, image, b.preWorker) || b.checkTransport(d) != nil {
		return nil, errors.New("Device helper controller or transport changed")
	}
	c := managedNamedField(environmentPKIPod(d)["containers"], "pki-controller")
	c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{"OPENBAO_SERVER_PKI_ROOT_SHA256": b.CA.RootFingerprint}))
	input, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	pod, err := crlMaintenanceOnlineHelperManifest(cfg, image, input)
	if err != nil {
		return nil, err
	}
	var helper deploymentplan.Object
	if err = json.Unmarshal(pod, &helper); err != nil {
		return nil, err
	}
	target := managedNamedField(deploymentplan.Map(helper["spec"])["containers"], "maintenance")
	target["env"] = mergeEnvironmentNamedFields(target["env"], environmentCreateEnv(map[string]string{"OPENBAO_CACERT": "/work/transport.pem"}))
	return json.Marshal(helper)
}
