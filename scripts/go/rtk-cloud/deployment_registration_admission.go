package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The native inspector has already proved key possession and registry policy.
// Keep only public evidence from that invocation, never an exported private key.
type registrationAdmission struct {
	clients    []registrationChain
	mirrors    map[string]bool
	binding    *environmentCustodyBinding
	ownerUIDs  map[string]string
	serverCA   []byte
	until      time.Time
	planSHA256 string
}

type registrationChain struct {
	owner, subject string
	chain          []*x509.Certificate
}

func (c *compiledEnvironmentDeployment) managedRegistrationUpgrade() bool {
	return c.Plan != nil && c.Plan.Operation == "upgrade" && c.Configuration.Environment == c.Plan.Environment && c.Configuration.Values["PKI_STATE_BACKEND"] == "openbao"
}

// Managed clients and their listener are verified together in the same
// runtime check as health. Only static identities need the separate MQTT read.
func (c *compiledEnvironmentDeployment) verifyRuntimePKIWindow(ctx context.Context, store secretStore, now, until time.Time, step func(string)) error {
	managed := c.managedRegistrationUpgrade() || c.Plan.HasCreateHandoff() && c.Configuration.Values["PKI_STATE_BACKEND"] == "openbao"
	r := store.checkRuntime
	if managed && (!r.managedRegistrationScope() || r.preflightPlan != c.Plan || r.registrations == nil || r.frozenBackend == nil || until.After(r.registrations.until)) {
		return &deploymentplan.Blocker{ID: "deployment.pki.registration", Cause: "missing registration custody for this upgrade plan or window", Next: "verify the selected deployment's original registration bindings"}
	}
	for index, at := range []time.Time{now, until} {
		if !managed {
			step([]string{"deployment.pki.mqtt-now", "deployment.pki.mqtt-window"}[index])
			if err := c.checkStaticMQTTFoundationIdentity(ctx, at, store); err != nil {
				return err
			}
		}
		step([]string{"deployment.pki.runtime-now", "deployment.pki.runtime-window"}[index])
		if err := r.withUpgradeReaders(ctx, func() error {
			return verifySecretStoreK8SRuntime(store, at)
		}); err != nil {
			return environmentRuntimePKIQualificationError(err)
		}
	}
	return nil
}

// Share only this invocation's signed public observations between now and
// the window. Each cutoff owns fresh readers, ACK obligations and cleanup.
// Custody admission above still inspects every owner independently.
func (r *deploymentCheckRuntime) withUpgradeReaders(ctx context.Context, verify func() error) error {
	if r != nil && r.environment == "dev" && r.preflightPlan != nil && r.preflightPlan.Operation == "upgrade" && r.managedRegistrationScope() {
		if r.devHealth != nil || r.custodyReader.backend.custodyJobs != nil {
			return errors.New("upgrade requires an independent read-only PKI inspection scope")
		}
		h := r.startDevHealthReaders()
		defer func() {
			r.devHealth = nil
			r.custodyReader.backend.custodyJobs = nil
			if progress, ok := ctx.Value(environmentProgressKey{}).(*environmentProgress); ok {
				progress.mu.Lock()
				defer progress.mu.Unlock()
				if progress.log != nil {
					h.report(newDeploymentCheckReporter(progress.log))
				}
			}
		}()
	}
	return verify()
}

func (r *deploymentCheckRuntime) managedRegistrationScope() bool {
	if r == nil || !r.custodyRequired || r.custodyReader == nil || r.custodyReader.cfg.Environment != r.environment || r.custodyReader.cfg.Values["PKI_STATE_BACKEND"] != "openbao" {
		return false
	}
	p := r.preflightPlan
	return p == nil && r.admitRegistration != nil || p != nil && (p.Operation == "upgrade" || p.HasCreateHandoff() && r.completedRegistration) && p.Environment == r.environment && p.Stack == "video-cloud-"+r.environment
}

// Bind the candidate by UID, not by image. An upgrade can change the image but
// cannot replace an original owner or move the client to a different backend.
func registrationTarget(plan *deploymentplan.Plan, live deploymentplan.Object) (deploymentplan.Object, error) {
	meta := deploymentplan.Map(live["metadata"])
	uid := deploymentplan.String(meta["uid"])
	if uid == "" || meta["deletionTimestamp"] != nil {
		return nil, errors.New("missing original registration owner")
	}
	if plan == nil {
		return live, nil
	}
	for _, res := range plan.Resources {
		if res.ID != deploymentplan.ID(live) {
			continue
		}
		if res.UID != uid || (res.Action != "update" && res.Action != "retain") {
			break
		}
		target := res.Desired
		if target == nil && res.Action == "retain" {
			target = res.Baseline
		}
		if target == nil || deploymentplan.ID(target) != res.ID {
			break
		}
		clone := deploymentplan.Clone(target)
		m := deploymentplan.Map(clone["metadata"])
		if m["uid"] != nil && m["uid"] != uid {
			return nil, errors.New("registration target UID differs")
		}
		m["uid"] = uid
		return clone, nil
	}
	return nil, errors.New("registration owner differs from reviewed upgrade")
}

func (r *deploymentCheckRuntime) registrationAdmission(binding *environmentCustodyBinding, deployments []deploymentplan.Object, results map[string][]environmentCustodyPublicState, until time.Time) (*registrationAdmission, error) {
	if !r.managedRegistrationScope() || binding == nil || until.IsZero() {
		return nil, errors.New("invalid registration admission scope")
	}
	if p := r.preflightPlan; p.HasCreateHandoff() && binding.Generation != p.CreateParentSHA256 {
		return nil, errors.New("registration custody differs from original create handoff")
	}
	reader := r.custodyReader
	cfg := reader.cfg
	ns := cfg.Values["CLOUD_STACK_NAME"] + "-video-cloud"
	products, err := environmentCreateProductIdentityIntent(cfg)
	if err != nil {
		return nil, err
	}
	live := map[string]deploymentplan.Object{}
	for _, o := range deployments {
		if live[deploymentplan.ID(o)] != nil {
			return nil, errors.New("duplicate registration workload in custody inventory")
		}
		live[deploymentplan.ID(o)] = o
	}
	admitted := map[string]environmentCustodyPublicState{}
	var fingerprints []string
	for _, p := range products {
		if p.Subject == "service:logger" {
			continue
		}
		id := environmentCustodyProductWorkload(strings.TrimPrefix(p.Subject, "service:"))
		key := ns + "/" + id
		original := live["Deployment/"+key]
		target, err := registrationTarget(r.preflightPlan, original)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", id, err)
		}
		checked := []deploymentplan.Object{original}
		if r.preflightPlan != nil {
			checked = append(checked, target)
		}
		for i, d := range checked {
			spec := environmentPKIPod(d)
			c := mqttFoundationPrimary(d)
			valid := false
			for _, owner := range binding.Owners {
				if owner.ID == id && owner.Namespace == ns && owner.ServiceAccount == id && spec["serviceAccountName"] == id && len(owner.Clients) == 1 && len(certIssuerObjectList(spec["containers"])) == 1 && len(certIssuerObjectList(spec["initContainers"])) == 0 && len(certIssuerObjectList(spec["ephemeralContainers"])) == 0 && deploymentplan.String(c["image"]) != "" {
					valid = managedRegistrationClient(cfg, binding, owner, []environmentCreateProductIdentity{p}, spec, c)
				}
			}
			refs, e := registrationClientReferences(cfg, binding, []deploymentplan.Object{d})
			if !valid || e != nil || refs[p.ID] || i > 0 && !nativeRegistrationProjection(d, c, p.Service) {
				return nil, fmt.Errorf("%s: managed registration projection or original identity differs", id)
			}
		}
		var state environmentCustodyPublicState
		for _, result := range results[key] {
			if result.Subject == p.Subject {
				if state.Subject != "" {
					return nil, fmt.Errorf("%s: ambiguous committed registration client", id)
				}
				state = result
			}
		}
		if state.Subject == "" || !environmentPreflightDigest.MatchString(state.StateSHA256) || state.RootSHA256 != binding.ServiceRootSHA256 || !environmentPreflightDigest.MatchString(state.Fingerprint) || !environmentPreflightDigest.MatchString(state.PublicKeySHA256) {
			return nil, fmt.Errorf("%s: missing exact committed registration client", id)
		}
		admitted[p.Subject] = state
		fingerprints = append(fingerprints, "'"+state.Fingerprint+"'")
	}
	a := &registrationAdmission{until: until, mirrors: map[string]bool{}, binding: binding, ownerUIDs: map[string]string{}}
	for _, p := range products {
		if _, ok := admitted[p.Subject]; ok {
			a.mirrors[p.ID] = true
			id := "Deployment/" + ns + "/" + environmentCustodyProductWorkload(p.Service)
			a.ownerUIDs[id] = deploymentplan.String(deploymentplan.Map(live[id]["metadata"])["uid"])
		}
	}
	if r.preflightPlan != nil {
		a.planSHA256 = r.preflightPlan.SHA256()
	}
	if len(admitted) == 0 {
		return a, nil
	}
	trust, err := reader.read(r.ctx, "ConfigMap/"+ns+"/pki-create-service-trust")
	if err != nil {
		return nil, errors.New("registration Service Root is unavailable")
	}
	a.serverCA = []byte(deploymentplan.String(deploymentplan.Map(trust["data"])["root.pem"]))
	roots, err := pemCertificates(a.serverCA)
	if err != nil || len(roots) != 1 || !roots[0].IsCA || environmentPreflightBytesSHA256(roots[0].Raw) != binding.ServiceRootSHA256 {
		return nil, errors.New("registration trust differs from the original Service Root")
	}
	// Retrieve the exact admitted public chains in one bounded read. Subject or
	// issuance time alone is ambiguous during rotation.
	query := "SELECT COALESCE(json_agg(json_build_object('subject',c.subject,'leaf',c.certificate_pem,'chain',i.document->>'chain_pem')),'[]'::json) " +
		"FROM pki_service_client_issuances c JOIN pki_issuers i ON i.id=c.issuer_id AND i.environment=c.environment " +
		"WHERE c.environment='" + cfg.Environment + "' AND i.domain='service' AND i.kind='intermediate' AND i.status IN ('active','retiring') " +
		"AND c.status='succeeded' AND c.revoked_at IS NULL AND c.fingerprint IN (" + strings.Join(fingerprints, ",") + ")"
	raw, err := reader.query(r.ctx, query)
	var rows []struct {
		Subject string `json:"subject"`
		Leaf    string `json:"leaf"`
		Chain   string `json:"chain"`
	}
	if err != nil || len(raw) > 256<<10 || json.Unmarshal(raw, &rows) != nil {
		return nil, errors.New("registration public issuance inventory is unavailable")
	}
	for _, row := range rows {
		state, ok := admitted[row.Subject]
		if !ok {
			return nil, errors.New("unexpected or duplicate public registration issuance")
		}
		id := environmentCustodyProductWorkload(strings.TrimPrefix(state.Subject, "service:"))
		chain, e := pemCertificates([]byte(row.Leaf + "\n" + row.Chain))
		if e != nil || len(chain) != 3 || environmentPreflightBytesSHA256(chain[0].Raw) != state.Fingerprint || environmentPreflightBytesSHA256(chain[0].RawSubjectPublicKeyInfo) != state.PublicKeySHA256 || !chain[2].Equal(roots[0]) || chain[0].CheckSignatureFrom(chain[1]) != nil || chain[1].CheckSignatureFrom(chain[2]) != nil {
			return nil, fmt.Errorf("%s: registry chain differs from committed registration client", id)
		}
		a.clients = append(a.clients, registrationChain{id, state.Subject, chain})
		delete(admitted, row.Subject)
	}
	for subject := range admitted {
		return nil, fmt.Errorf("%s: committed client has no matching unrevoked issuance", subject)
	}
	return a, nil
}

// A mirror is irrelevant only after its exact native client is admitted
// AND no other current or planned workload uses that Secret.
func (r *deploymentCheckRuntime) unusedRegistrationMirror(id string, active map[string]bool) bool {
	if !r.managedRegistrationScope() || active == nil || active[id] {
		return false
	}
	if r.admitRegistration != nil && r.admitRegistration() != nil {
		return false
	}
	return r.registrations != nil && r.registrations.mirrors[id]
}

func (r *deploymentCheckRuntime) verifyManagedRegistrationAt(ctx context.Context, store secretStore, at time.Time, publicCRL bool) error {
	a := r.registrations
	if a == nil || at.After(a.until) {
		return errors.New("committed registration proof does not cover the requested time")
	}
	if len(a.clients) == 0 {
		return nil
	}
	listener, err := r.managedRegistrationListener(ctx, store, at, publicCRL)
	if err != nil {
		return err
	}
	return a.verify(listener, lkeRegistrationServerDNS(r.custodyReader.cfg.Values), at)
}

func (r *deploymentCheckRuntime) managedRegistrationListener(ctx context.Context, store secretStore, at time.Time, publicCRL bool) (deploymentplan.Object, error) {
	reader := r.custodyReader
	cfg := reader.cfg
	ns := cfg.Values["CLOUD_STACK_NAME"] + "-account-manager"
	account, err := reader.read(ctx, "Deployment/"+ns+"/account-manager")
	if err != nil {
		return nil, errors.New("registration listener owner unavailable")
	}
	target, err := registrationTarget(r.preflightPlan, account)
	if err != nil {
		return nil, err
	}
	for _, d := range []deploymentplan.Object{account, target} {
		if mqttFoundationMountedSecret(d, managedNamedField(environmentPKIPod(d)["containers"], "app"), "/etc/rtk-account-manager/service-registration") != serviceRegistrationTLSSecretName || accountRegistrationPublicCRLDeclared(d) != publicCRL {
			return nil, errors.New("registration listener mount or public CRL profile changed")
		}
	}
	listener, err := reader.read(ctx, "Secret/"+ns+"/"+serviceRegistrationTLSSecretName)
	if err != nil || listener == nil {
		return nil, errors.New("registration listener TLS material unavailable")
	}
	if supportsPKIMaintenance(cfg.Environment) {
		mounted, _, err := mountedRegistrationCRL(ctx, ns, account, reader.read, func(ctx context.Context, args ...string) ([]byte, error) { return reader.command(ctx, nil, args...) })
		if err != nil {
			return nil, err
		}
		if publicCRL {
			// Validate the candidate exporter independently. Its image need not
			// already be running in the current Deployment.
			if r.preflightPlan != nil {
				manager := managedNamedField(environmentPKIPod(target)["containers"], "pkimanagement")
				want, e := environmentAccountRegistrationCRLRefreshDefinition(cfg, target, deploymentplan.String(manager["image"]))
				if e != nil || deploymentplan.Digest(deploymentplan.Projection(want.Object)) != deploymentplan.Digest(deploymentplan.Projection(target)) {
					return nil, errors.New("candidate registration CRL exporter differs from the managed profile")
				}
			}
			listener, err = readAccountRegistrationPublicListener(ctx, cfg, store, account, listener, at, reader.read, func(ctx context.Context, args ...string) ([]byte, error) { return reader.command(ctx, nil, args...) })
			if err != nil {
				return nil, err
			}
		}
		raw, err := kubernetesSecretBytes(listener, "client.crl")
		if err != nil || !bytes.Equal(raw, mounted) {
			return nil, accountRegistrationCRLBlock("listener and selected source differ [CRL_NOT_PROJECTED]")
		}
	} else if publicCRL {
		return nil, accountRegistrationCRLBlock("unsupported environment")
	}
	return listener, nil
}

func (a *registrationAdmission) verify(listener deploymentplan.Object, dns string, at time.Time) error {
	if err := validateRegistrationServerMaterialAt(listener, dns, at); err != nil {
		return err
	}
	var failures []error
	for _, client := range a.clients {
		if err := validateRegistrationClientChain(client.chain, a.serverCA, listener, client.subject, dns, at); err != nil {
			failures = append(failures, fmt.Errorf("%s (%s): %w", client.owner, client.subject, err))
		}
	}
	return errors.Join(failures...)
}
