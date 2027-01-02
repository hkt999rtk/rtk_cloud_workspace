package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const staticRegistrationCRLPath = "/etc/rtk-account-manager/service-registration/client.crl"

// Keep the repair evidence public. Reconstruct the write from the original
// private baseline only when compiling the authorized successor.
type registrationCRLSync struct {
	SecretSHA, PodUID, MountedSHA, TargetSHA string
	Bundle                                   []byte
}

func registrationMountPath(account deploymentplan.Object) (string, error) {
	bad := func() (string, error) { return "", accountRegistrationCRLBlock("listener path or mount") }
	spec := environmentPKIPod(account)
	containers, err := environmentPKINamedFields(spec["containers"])
	if err != nil || containers["app"] == nil {
		return bad()
	}
	app := containers["app"]
	fields, err := environmentPKINamedFields(app["env"])
	if err != nil {
		return bad()
	}
	field := fields["ACCOUNT_MANAGER_SERVICE_REGISTRATION_CLIENT_CRL"]
	path := deploymentplan.String(field["value"])
	if field["valueFrom"] != nil {
		return bad()
	}
	for _, raw := range certIssuerObjectList(app["volumeMounts"]) {
		mount := deploymentplan.Map(raw)
		if mount["subPath"] != nil || mount["subPathExpr"] != nil {
			return bad()
		}
	}
	if accountRegistrationPublicCRLDeclared(account) {
		if path != accountRegistrationCRLBundlePath || mqttFoundationEnv(containers["pkimanagement"], accountRegistrationCRLExportEnv) != path {
			return bad()
		}
		return path, nil
	}
	if path != staticRegistrationCRLPath {
		return bad()
	}
	volumes, err := environmentPKINamedFields(spec["volumes"])
	if err != nil {
		return bad()
	}
	found := false
	for _, raw := range certIssuerObjectList(app["volumeMounts"]) {
		m := deploymentplan.Map(raw)
		dir := deploymentplan.String(m["mountPath"])
		if dir == path {
			return bad()
		}
		if dir != "/etc/rtk-account-manager/service-registration" {
			continue
		}
		vol := volumes[deploymentplan.String(m["name"])]
		s := deploymentplan.Map(vol["secret"])
		if found || m["readOnly"] != true || m["subPath"] != nil || m["subPathExpr"] != nil || s["secretName"] != serviceRegistrationTLSSecretName || s["items"] != nil || s["optional"] == true {
			return bad()
		}
		found = true
	}
	if !found {
		return bad()
	}
	return path, nil
}

type registrationRead func(context.Context, string) (deploymentplan.Object, error)
type registrationCommand func(context.Context, ...string) ([]byte, error)

// Read the public file through the actual listener container. A healthy
// sidecar, a registry ACK or a current Secret alone cannot attest this file.
func mountedRegistrationCRL(ctx context.Context, ns string, account deploymentplan.Object, read registrationRead, command registrationCommand) ([]byte, string, error) {
	path, err := registrationMountPath(account)
	if err != nil {
		return nil, "", err
	}
	pod, err := registrationOwnedPod(ctx, ns, account, read, command)
	if err != nil {
		return nil, "", err
	}
	meta := deploymentplan.Map(pod["metadata"])
	name, uid := deploymentplan.String(meta["name"]), deploymentplan.String(meta["uid"])
	if name == "" || !environmentBootstrapOwnerUUID.MatchString(uid) {
		return nil, "", accountRegistrationCRLBlock("listener Pod identity")
	}
	actualPod := deploymentplan.Object{"spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": pod["spec"]}}}
	if actualPath, err := registrationMountPath(actualPod); err != nil || actualPath != path {
		return nil, "", accountRegistrationCRLBlock("listener Pod mount")
	}
	raw, err := command(ctx, "-n", ns, "exec", "pod/"+name, "-c", "app", "--", "cat", path)
	if err != nil {
		return nil, "", fmt.Errorf("read Account Manager registration CRL: %w", err)
	}
	if len(raw) == 0 || len(raw) > 1<<20 {
		return nil, "", accountRegistrationCRLBlock("mounted file size")
	}
	for id, prior := range map[string]deploymentplan.Object{"Pod/" + ns + "/" + name: pod, "Deployment/" + ns + "/account-manager": account} {
		live, e := read(ctx, id)
		if e != nil {
			return nil, "", e
		}
		m := deploymentplan.Map(live["metadata"])
		if m["uid"] != deploymentplan.Map(prior["metadata"])["uid"] || m["deletionTimestamp"] != nil || deploymentplan.Digest(live["spec"]) != deploymentplan.Digest(prior["spec"]) {
			return nil, "", accountRegistrationCRLBlock("listener changed while reading")
		}
	}
	return raw, uid, nil
}

func (a *applicationCRLs) registrationBundle(env string, s environmentCreateServiceCeremony, mounted []byte, now time.Time) ([]byte, error) {
	lists, err := pemCRLs(mounted)
	if err != nil || len(lists) != 2 || a == nil || !a.until.After(now) || s.Root.Kind != "root" || s.Intermediate.Kind != "intermediate" || s.Intermediate.Document["parent_issuer_id"] != s.Root.ID {
		return nil, accountRegistrationCRLBlock("expected current Service Root and Intermediate")
	}
	root, err := parseFirstCertificatePEM([]byte(s.Root.Certificate))
	intermediate, ie := parseFirstCertificatePEM([]byte(s.Intermediate.Certificate))
	if err != nil || ie != nil || root == nil || intermediate == nil || intermediate.CheckSignatureFrom(root) != nil || a.checkCertificate(s.Root.ID, intermediate) != nil {
		return nil, accountRegistrationCRLBlock("service issuer lineage")
	}
	var bundle strings.Builder
	stale := false
	used := map[int]bool{}
	for _, issuer := range []environmentCreateRegisteredIssuer{s.Root, s.Intermediate} {
		record := a.records[issuer.ID]
		current, e := validateMaintenanceCRL(env, issuer, record, false, now)
		if e != nil || issuer.Domain != "service" || record.Digest != a.digests[issuer.ID] || current.ThisUpdate.After(now) || !current.NextUpdate.After(a.until) {
			return nil, accountRegistrationCRLBlock("registry issuer=" + issuer.ID)
		}
		cert, _ := parseFirstCertificatePEM([]byte(issuer.Certificate))
		var match *x509.RevocationList
		for i, list := range lists {
			if !used[i] && bytes.Equal(list.RawIssuer, cert.RawSubject) && bytes.Equal(list.AuthorityKeyId, cert.SubjectKeyId) && list.CheckSignatureFrom(cert) == nil {
				if match != nil {
					return nil, accountRegistrationCRLBlock("duplicate mounted issuer=" + issuer.ID)
				}
				match = list
				used[i] = true
			}
		}
		if match == nil || match.Number == nil || match.Number.Sign() <= 0 || match.ThisUpdate.After(now) || !match.NextUpdate.After(match.ThisUpdate) || match.Number.Cmp(current.Number) > 0 || match.ThisUpdate.After(current.ThisUpdate) || match.Number.Cmp(current.Number) == 0 && !bytes.Equal(current.Raw, match.Raw) {
			return nil, accountRegistrationCRLBlock("mounted signature, version or issuer=" + issuer.ID)
		}
		for _, revoked := range match.RevokedCertificateEntries {
			if revoked.SerialNumber == nil || !a.revoked[issuer.ID][revoked.SerialNumber.String()] {
				return nil, accountRegistrationCRLBlock("registry lost revocation issuer=" + issuer.ID)
			}
		}
		if !match.NextUpdate.After(a.until) || len(match.RevokedCertificateEntries) != len(current.RevokedCertificateEntries) {
			stale = true
		}
		bundle.WriteString(strings.TrimSpace(record.PEM) + "\n")
	}
	if !stale {
		return mounted, nil
	}
	return []byte(bundle.String()), nil
}

func (r *createApplicationResume) qualifyRegistration(ctx context.Context, cfg deploymentConfig, b environmentKubernetesBackend, s environmentCreateServiceCeremony, clients []managedSessionClient) error {
	return r.inspectRegistration(ctx, cfg, b.Store, s, clients, b.Read, func(ctx context.Context, args ...string) ([]byte, error) { return b.command(ctx, nil, args...) })
}

func (r *createApplicationResume) inspectRegistration(ctx context.Context, cfg deploymentConfig, store secretStore, s environmentCreateServiceCeremony, clients []managedSessionClient, read registrationRead, command registrationCommand) error {
	if r.workload != nil {
		r.workload.Registration = nil
	}
	ns := "video-cloud-" + cfg.Environment + "-account-manager"
	if !supportsPKIMaintenance(cfg.Environment) || cfg.Values["CLOUD_STACK_NAME"] != "video-cloud-"+cfg.Environment || store.Environment != cfg.Environment {
		return accountRegistrationCRLBlock("environment")
	}
	account, err := read(ctx, "Deployment/"+ns+"/account-manager")
	if err != nil {
		return err
	}
	id := "Secret/" + ns + "/" + serviceRegistrationTLSSecretName
	listener, err := read(ctx, id)
	if err != nil {
		return err
	}
	mounted, uid, err := mountedRegistrationCRL(ctx, ns, account, read, command)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	target, err := r.crls.registrationBundle(cfg.Environment, s, mounted, now)
	if err != nil {
		return err
	}
	managed := accountRegistrationPublicCRLDeclared(account)
	if managed {
		operator, err := store.readOperator()
		if err != nil {
			return err
		}
		image, err := accountRegistrationCRLRefreshInputs(cfg.Environment, operator)
		if err != nil {
			return err
		}
		def, err := environmentAccountRegistrationCRLRefreshDefinition(cfg, account, image)
		if err != nil || deploymentplan.Digest(def.Object) != deploymentplan.Digest(account) {
			return accountRegistrationCRLBlock("managed exporter profile")
		}
	} else {
		raw, err := kubernetesSecretBytes(listener, "client.crl")
		if err != nil || !bytes.Equal(raw, mounted) {
			return accountRegistrationCRLBlock("Secret and app mount differ [CRL_NOT_PROJECTED]")
		}
	}
	candidate := deploymentplan.Clone(listener)
	data := deploymentplan.Map(candidate["data"])
	if len(data) != 4 {
		return accountRegistrationCRLBlock("unexpected listener fields")
	}
	data["client.crl"] = base64.StdEncoding.EncodeToString(target)
	dns := lkeRegistrationServerDNS(cfg.Values)
	if err = validateRegistrationServerMaterialAt(candidate, dns, now); err != nil {
		return accountRegistrationCRLBlock("serving identity")
	}
	issuer, _ := parseFirstCertificatePEM([]byte(s.Intermediate.Certificate))
	root, _ := parseFirstCertificatePEM([]byte(s.Root.Certificate))
	ca, err := kubernetesSecretBytes(candidate, "client-ca.crt")
	if err != nil || !bytes.Equal(bytes.TrimSpace(ca), bytes.TrimSpace([]byte(s.Root.Certificate))) {
		return accountRegistrationCRLBlock("listener Root")
	}
	bySubject := map[string]managedSessionClient{}
	for _, c := range clients {
		bySubject[c.Subject] = c
	}
	if r.records == nil || r.records.installed == nil || len(r.records.installed.Outputs) != 5 {
		return accountRegistrationCRLBlock("product count")
	}
	for _, product := range r.records.installed.Outputs {
		c := bySubject[product.Subject]
		leaf, e := parseFirstCertificatePEM([]byte(c.Certificate))
		if e != nil || leaf == nil || c.Issuer != s.Intermediate.ID || environmentPreflightBytesSHA256(leaf.Raw) != product.CertificateSHA256 || r.crls.checkCertificate(c.Issuer, leaf) != nil || validateRegistrationClientChain([]*x509.Certificate{leaf, issuer, root}, ca, candidate, product.Subject, dns, now) != nil {
			return accountRegistrationCRLBlock("product=" + product.Subject + " issuer=" + s.Intermediate.ID)
		}
		delete(bySubject, product.Subject)
	}
	if !bytes.Equal(target, mounted) && (managed || r.workload == nil) {
		return accountRegistrationCRLBlock("expired listener without a qualified Secret update [CRL_WINDOW]")
	}
	if r.workload == nil {
		return nil
	}
	if !managed && r.workload.Forward != nil && bytes.Equal(mounted, target) {
		return r.workload.bindPublishedRegistration(listener, uid, mounted, r.crls, s, now)
	}
	return r.workload.bindRegistration(listener, uid, mounted, target)
}

// A maintenance run can finish while the MQTT rollout is interrupted.
// Reproduce its exact public projection from the recorded issuer order and
// the signed registry. Never adopt unrelated fields from the live Secret.
func (w *applicationWorkloadRecovery) bindPublishedRegistration(listener deploymentplan.Object, uid string, mounted []byte, crls *applicationCRLs, s environmentCreateServiceCeremony, now time.Time) error {
	old, err := accountRegistrationCRLResource(w.Plan)
	if err != nil {
		return err
	}
	if w.Forward == nil || old.UID != w.Journal.Owners[old.ID] || old.Baseline["immutable"] == true || deploymentplan.Map(listener["metadata"])["deletionTimestamp"] != nil {
		return accountRegistrationCRLBlock("original listener owner or mutability changed")
	}
	prior, err := kubernetesSecretBytes(old.Baseline, "client.crl")
	if err != nil || bytes.Equal(prior, mounted) {
		return accountRegistrationCRLBlock("missing registration CRL transition")
	}
	// Check the predecessor against the same lineage, versions and revocations.
	if _, err := crls.registrationBundle(w.Plan.Environment, s, prior, now); err != nil {
		return err
	}
	order, err := maintenanceBundleIssuers(prior, map[string]environmentCreateRegisteredIssuer{s.Root.ID: s.Root, s.Intermediate.ID: s.Intermediate})
	if err != nil {
		return accountRegistrationCRLBlock("original listener issuer order")
	}
	expected, err := maintenancePublicBundle(maintenancePublicCRL{Issuers: order}, crls.records)
	if err != nil || expected != string(mounted) {
		return accountRegistrationCRLBlock("listener differs from signed maintenance projection")
	}
	secret := registrationSecretWithCRL(old.Baseline, mounted)
	if deploymentplan.Digest(secret) != deploymentplan.Digest(deploymentplan.Projection(listener)) {
		return accountRegistrationCRLBlock("listener changed outside client.crl")
	}
	digest := environmentPreflightBytesSHA256(mounted)
	w.Registration = &registrationCRLSync{SecretSHA: deploymentplan.Digest(secret), PodUID: uid, MountedSHA: digest, TargetSHA: digest, Bundle: bytes.Clone(mounted)}
	return nil
}

func registrationSecretWithCRL(baseline deploymentplan.Object, bundle []byte) deploymentplan.Object {
	secret := deploymentplan.Clone(baseline)
	deploymentplan.Map(secret["data"])["client.crl"] = base64.StdEncoding.EncodeToString(bundle)
	return secret
}

func (w *applicationWorkloadRecovery) bindRegistration(listener deploymentplan.Object, uid string, mounted, target []byte) error {
	old, err := accountRegistrationCRLResource(w.Plan)
	if err != nil {
		return err
	}
	if old.UID != w.Journal.Owners[old.ID] || deploymentplan.Digest(old.Baseline) != deploymentplan.Digest(deploymentplan.Projection(listener)) || deploymentplan.Map(listener["metadata"])["deletionTimestamp"] != nil {
		return accountRegistrationCRLBlock("original listener UID or material changed")
	}
	sync := &registrationCRLSync{SecretSHA: deploymentplan.Digest(old.Baseline), PodUID: uid, MountedSHA: environmentPreflightBytesSHA256(mounted), TargetSHA: environmentPreflightBytesSHA256(target)}
	if !bytes.Equal(mounted, target) {
		oldFile, err := kubernetesSecretBytes(old.Baseline, "client.crl")
		if err != nil || !bytes.Equal(oldFile, mounted) || old.Baseline["immutable"] == true {
			return accountRegistrationCRLBlock("immutable or changed registration Secret")
		}
		sync.Bundle = bytes.Clone(target)
	}
	if w.Forward != nil && sync.Bundle == nil {
		return accountRegistrationCRLBlock("MQTT interruption has no eligible registration repair")
	}
	w.Registration = sync
	return nil
}

// Recheck the qualified Secret before the five pending ACKs can receive
// another grant. The original workload intent can omit Secret data.
func (s *registrationCRLSync) checkListener(ctx context.Context, stack string, read registrationRead) error {
	listener, err := read(ctx, createNormalTailAccountRegistrationCRLID(stack))
	if err != nil {
		return err
	}
	if listener == nil || deploymentplan.Map(listener["metadata"])["deletionTimestamp"] != nil || deploymentplan.Digest(deploymentplan.Projection(listener)) != s.SecretSHA {
		return accountRegistrationCRLBlock("listener changed before ACK handoff")
	}
	return nil
}

func (s *registrationCRLSync) verifyMount(ctx context.Context, stack string, b environmentKubernetesBackend) error {
	ns := stack + "-account-manager"
	account, err := b.Read(ctx, "Deployment/"+ns+"/account-manager")
	if err != nil {
		return err
	}
	return s.waitForProjection(ctx, b.RolloutTimeout, 3*time.Second, func(ctx context.Context) ([]byte, string, error) {
		return mountedRegistrationCRL(ctx, ns, account, b.Read, func(ctx context.Context, args ...string) ([]byte, error) { return b.command(ctx, nil, args...) })
	})
}

// Secret updates are asynchronous. Only retry the exact preflight file on
// the same owned Pod. Never retry a changed identity, unknown file or read error.
func (s *registrationCRLSync) waitForProjection(ctx context.Context, timeout, interval time.Duration, read func(context.Context) ([]byte, string, error)) error {
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for bounded.Err() == nil {
		raw, uid, err := read(bounded)
		if bounded.Err() != nil {
			break
		}
		if err != nil {
			return err
		}
		if uid != s.PodUID {
			return accountRegistrationCRLBlock("listener Pod identity changed")
		}
		digest := environmentPreflightBytesSHA256(raw)
		if digest == s.TargetSHA {
			return nil
		}
		if digest != s.MountedSHA || len(s.Bundle) == 0 {
			return accountRegistrationCRLBlock("unexpected listener bundle [CRL_NOT_PROJECTED]")
		}
		select {
		case <-bounded.Done():
		case <-time.After(interval):
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w: %w", accountRegistrationCRLBlock("listener projection timeout [CRL_NOT_PROJECTED]"), bounded.Err())
}
