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
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const deviceTickPath = "deployment/crl/watch/device-tick.json"

type deviceTick struct {
	Environment, Plan, UID, Issuer, Pin, Digest, Number string
	Checked, NextUpdate                                 time.Time
}
type deviceBridge struct {
	deviceTick
	Image, Spec string
	CA          environmentCreateRegisteredIssuer
}

func legacyDeviceCheckpoint(e *environmentCreateExecution) bool {
	if e == nil || !e.Journal.CompletedAt.IsZero() || !applicationRecoveryCheckpoint(e.Journal) {
		return false
	}
	for _, x := range e.Journal.Entries {
		if x.Key == "kubernetes/device-crl-controller" {
			return false
		}
	}
	return true
}

// Only the frozen, unpinned controller at the accepted transport checkpoint
// may use this bridge. A later or partially pinned controller is never adopted.
func (r *maintenanceRuntime) deviceController(ctx context.Context, e *environmentCreateExecution, image string) (deploymentplan.Object, error) {
	const stage = "kubernetes/transport-managed-hosts"
	p, j, err := managedTransportPostAcceptedStage(e.Store, e, stage)
	if err != nil {
		return nil, err
	}
	id := "Deployment/" + e.Journal.Stack + "-video-cloud/pki-controller"
	d, err := r.read(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, v := range p.Resources {
		if v.ID == id && j.Owners[id] != "" && deploymentplan.Map(d["metadata"])["uid"] == j.Owners[id] && deploymentplan.Matches(v.Desired, d) && legacyDeviceControllerMatches(d, e.Journal.Environment, image) {
			return d, nil
		}
	}
	return nil, errors.New("device-controller-ownership-or-configuration-changed")
}

func legacyDeviceControllerMatches(d deploymentplan.Object, env, image string) bool {
	spec := environmentPKIPod(d)
	c := managedNamedField(spec["containers"], "pki-controller")
	if spec["serviceAccountName"] != "pki-controller" || len(certIssuerObjectList(spec["containers"])) != 1 || mqttFoundationEnv(c, "PKI_ENVIRONMENT") != env || image != "" && c["image"] != image || deploymentplan.Map(d["metadata"])["deletionTimestamp"] != nil || deploymentplan.Map(d["spec"])["replicas"] != float64(1) || deploymentplan.Map(d["spec"])["paused"] == true || !retainedSnapshotReady(d) {
		return false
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

func (r *maintenanceRuntime) checkDeviceTick(ctx context.Context, e *environmentCreateExecution, root environmentCreateRegisteredIssuer, c createRootCRLRecord, t deviceTick, now time.Time) error {
	d, err := r.deviceController(ctx, e, "")
	if err != nil {
		return errors.New("device-original-controller-unverified")
	}
	if !t.matches(e, root, d, c) || t.Checked.After(now) || now.Sub(t.Checked) >= 45*time.Minute || !createWatchLoaded(ctx, fmt.Sprintf("gui/%d/com.rtk-cloud.crl-create-device.%s", os.Getuid(), r.cfg.Environment)) {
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
	e, err := createWatchOwner(r.store)
	if err != nil || !legacyDeviceCheckpoint(e) || e.Journal.PlanSHA256 != plan {
		return errors.New("original legacy Device checkpoint required")
	}
	root, err := originalDeviceRoot(e, r)
	if err != nil {
		return err
	}
	d, err := r.deviceController(ctx, e, image)
	if err != nil {
		return err
	}
	var tick deviceTick
	c, issues := readDeviceCRL(ctx, r, root, time.Now().UTC())
	if len(issues) != 0 || maintenanceRead(r.store, deviceTickPath, &tick) != nil || !tick.matches(e, root, d, c) || !r.deviceACKs(ctx, c) {
		b := &deviceBridge{deviceTick: deviceTick{Environment: root.Environment, Plan: plan, Issuer: root.ID, Pin: root.RootFingerprint, UID: deploymentplan.String(deploymentplan.Map(d["metadata"])["uid"])}, Image: image, Spec: deploymentplan.Digest(d["spec"])}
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
	if e == nil || r.lease == nil || e.Check(ctx) != nil || e.Journal.PlanSHA256 != b.Plan || !legacyDeviceCheckpoint(e) {
		return errors.New("original Device maintenance owner required")
	}
	root, err := originalDeviceRoot(e, r)
	if err != nil || root.ID != b.Issuer || root.RootFingerprint != b.Pin {
		return errors.New("original Device issuer changed")
	}
	d, err := r.deviceController(ctx, e, b.Image)
	if err != nil || !b.sameController(d) {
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
	if _, err := readInitializedCreateCustodyBinding(r.cfg, r.store, b.Plan, e); err != nil {
		return err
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

func (b *deviceBridge) checkTransport(d deploymentplan.Object) error {
	ca := b.CA
	c := managedNamedField(environmentPKIPod(d)["containers"], "pki-controller")
	block, rest := pem.Decode([]byte(ca.Certificate))
	bad := errors.New("original active OpenBao TLS anchor required")
	if ca.Environment != b.Environment || ca.Domain != "openbao_tls" || ca.Kind != "root" || ca.Status != "active" || block == nil || block.Type != "CERTIFICATE" || len(rest) > 0 || mqttFoundationEnv(c, "OPENBAO_SERVER_BUNDLE_ROOT_SHA256") != ca.RootFingerprint || mqttFoundationEnv(c, "PKI_STATE_OPENBAO_SERVER_PKI_ROOT_SHA256") != ca.RootFingerprint || mqttFoundationEnv(c, "OPENBAO_SERVER_PKI_ROOT_SHA256") != "" {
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
	if cfg.Environment != b.Environment || image != b.Image || json.Unmarshal(raw, &d) != nil || !b.sameController(d) || !legacyDeviceControllerMatches(d, b.Environment, image) || b.checkTransport(d) != nil {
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
