package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const serverSecretRecoveryCommand = "recover-create-server-secret"

// A failed child may already have a durable response. Only that child may
// follow the completed retirement. Keep the original journal intact.
func exportPublicationHistory(j environmentCreateJournal) environmentCreateJournal {
	if n := len(j.Entries); n > 0 && strings.HasPrefix(j.Entries[n-1].Key, "kubernetes/server-secret-") && j.Entries[n-1].State != "completed" {
		j.Entries = j.Entries[:n-1]
	}
	return j
}

func serverSecretCheckpoint(j environmentCreateJournal) (string, bool) {
	history := exportPublicationHistory(j)
	if n := len(history.Entries); n < 5 || !strings.HasPrefix(history.Entries[n-1].Key, "kubernetes/retire-pki-export-") {
		return "", false
	}
	if _, err := exportRetirementStage(history, true); err != nil {
		return "", false
	}
	owner := strings.TrimPrefix(history.Entries[len(history.Entries)-3].Key, "server-export-")
	stage := "server-secret-" + owner
	for _, entry := range history.Entries {
		if entry.Key == "kubernetes/"+stage {
			return "", false
		}
	}
	if n := len(history.Entries); len(j.Entries) > n {
		entry := j.Entries[n]
		pending := entry.State == "pending" && len(entry.Receipt) == 0
		allocated := entry.State == "allocated" && len(entry.Receipt) > 0
		if entry.Key != "kubernetes/"+stage || entry.Phase != stage || entry.StartedAt.Before(history.Entries[n-1].CompletedAt) || !entry.CompletedAt.IsZero() || !environmentPreflightDigest.MatchString(entry.IntentSHA256) || (!pending && !allocated) {
			return "", false
		}
	}
	return stage, true
}

func serverPublicationHint(j environmentCreateJournal) *deploymentplan.Blocker {
	return &deploymentplan.Blocker{ID: "deployment.create.server-secret", Cause: "the original export reader is retired and its TLS Secret publication is incomplete", Next: "review scripts/deploy-environment.sh " + serverSecretRecoveryCommand + " --environment " + j.Environment + " --parent-plan-sha256 " + j.PlanSHA256 + " before continuing the original generation"}
}

func serverPublicationError(reason string) error {
	return environmentCreateBootstrapBlocker("server Secret recovery refused: " + reason)
}

// Use the active public Service CA receipts in this generation. The native
// exporter independently verifies both registered identities on every read.
func exportServiceAuthorities(j environmentCreateJournal, pin string) (environmentCreateServiceCeremony, error) {
	var s environmentCreateServiceCeremony
	for _, entry := range j.Entries {
		if entry.Phase != "bootstrap" || entry.State != "completed" || !strings.HasPrefix(entry.Key, "pki-activate-") {
			continue
		}
		doc := jsonRawObject(entry.Receipt)
		if doc["trust_domain"] != "service" {
			continue
		}
		issuer, err := environmentCreateRegisteredIssuerFromMap(doc, pin)
		if err != nil || issuer.Environment != j.Environment || issuer.RootFingerprint != pin || issuer.Status != "active" {
			return s, serverPublicationError("Service authority or root pin changed")
		}
		switch issuer.Kind {
		case "root":
			if s.Root.ID != "" {
				return s, serverPublicationError("ambiguous Service root")
			}
			s.Root = issuer
		case "intermediate":
			if s.Root.ID == "" || doc["parent_issuer_id"] != s.Root.ID || s.Intermediate.ID != "" {
				return s, serverPublicationError("ambiguous Service issuer lineage")
			}
			s.Intermediate = issuer
		default:
			return s, serverPublicationError("unexpected Service issuer kind")
		}
	}
	if s.Root.ID == "" || s.Intermediate.ID == "" {
		return s, serverPublicationError("missing Service authority")
	}
	return s, nil
}

type publicationSource struct {
	owner   environmentCreateApplicationOwner
	proof   createServerExportProof
	service environmentCreateServiceCeremony
	host    deploymentplan.Object
	uid     string
	reader  string
	pod     environmentCreateExportPod
}

// Use the last accepted version of the permanent application owner. The
// temporary export reader must remain absent throughout publication.
func (s *publicationSource) bindHost(cfg deploymentConfig, e *environmentCreateExecution, parent *environmentCreatePlan, binding *environmentCustodyBinding) error {
	ns := s.proof.State.Namespace
	id := "Deployment/" + ns + "/" + s.owner.Name
	for i := len(e.Journal.Entries) - 1; i >= 0; i-- {
		x := e.Journal.Entries[i]
		if x.State != "completed" || !strings.HasPrefix(x.Key, "kubernetes/") {
			continue
		}
		if deploymentplan.Map(jsonRawObject(x.Receipt)["owners"])[id] == nil {
			continue
		}
		p, j, err := acceptedCreateStage(e.Store, e, x.Key)
		if err != nil || p.ConfigurationSHA256 != parent.ConfigurationSHA256 || p.ReleaseSHA256 != deploymentplan.Digest(parent.Release) || p.Environment != cfg.Environment || p.Stack != e.Journal.Stack {
			return serverPublicationError("original application stage changed")
		}
		checked, exists, err := readEnvironmentCreateStageProgress(e.Store, e, strings.TrimPrefix(x.Key, "kubernetes/"), p)
		if err != nil || !exists || !checked.Accepted || deploymentplan.Digest(checked) != deploymentplan.Digest(j) {
			return serverPublicationError("application stage owner or Lease changed")
		}
		for _, r := range p.Resources {
			if r.ID == id && r.Action != "retire" {
				s.host, s.uid = r.Desired, j.Owners[id]
			}
		}
		break
	}
	pod := environmentPKIPod(s.host)
	containers, err := environmentPKINamedFields(pod["containers"])
	c := containers[s.owner.Container]
	client, server := s.proof.Client, s.proof.State
	if err != nil || !environmentBootstrapOwnerUUID.MatchString(s.uid) || c == nil || c["image"] != parent.Bootstrap.Image || !immutableEnvironmentImage.MatchString(parent.Bootstrap.Image) || pod["serviceAccountName"] != server.ServiceAccount || client.ServiceAccount != server.ServiceAccount || client.Owner != server.Owner || server.Owner != s.owner.Name {
		return serverPublicationError("permanent application identity or image changed")
	}
	fields, err := environmentPKINamedFields(c["env"])
	db := deploymentplan.Map(environmentCreateServiceDatabaseEnv("pki-verifier-database"))
	db["name"] = "VIDEO_CLOUD_DB_DSN"
	if err != nil || deploymentplan.Digest(fields["VIDEO_CLOUD_DB_DSN"]) != deploymentplan.Digest(db) {
		return serverPublicationError("original registry verifier binding changed")
	}
	prefix := cfg.Environment + "/" + e.Journal.PlanSHA256 + "/" + server.Owner
	address := "openbao." + e.Journal.Stack + "-secrets.svc"
	for key, want := range map[string]string{
		"VIDEO_CLOUD_CONTROLLER_IDENTITY_STATE":       client.StatePath,
		"VIDEO_CLOUD_CONTROLLER_IDENTITY_ROOT_SHA256": binding.ServiceRootSHA256,
		"PKI_ENVIRONMENT":                             cfg.Environment, "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": server.Mount,
		"PKI_STATE_RECORD_PREFIX": prefix, "PKI_STATE_OPENBAO_ROLE": environmentCustodyRoleName(prefix),
		"OPENBAO_ADDR": "https://" + address + ":8200", "PKI_STATE_OPENBAO_SERVER_PKI_NAME": address,
	} {
		if mqttFoundationEnv(c, key) != want {
			return serverPublicationError("application custody profile changed: " + key)
		}
	}
	pin := mqttFoundationEnv(c, "PKI_STATE_OPENBAO_SERVER_PKI_ROOT_SHA256")
	// Early consumers follow the original mounted trust transition document.
	if pin == "" {
		if !environmentPreflightDigest.MatchString(mqttFoundationEnv(c, "PKI_STATE_BOOTSTRAP_ROOT_SHA256")) || mqttFoundationEnv(c, "PKI_STATE_TRANSPORT_TRUST") != environmentCustodyTrustPath+"/transport.json" {
			return serverPublicationError("missing authenticated transport profile")
		}
	} else if pin != binding.OpenBaoRootSHA256 {
		return serverPublicationError("foreign OpenBao authority")
	}
	return nil
}

func (s *publicationSource) verify(ctx context.Context, e *environmentCreateExecution, b environmentKubernetesBackend) error {
	if err := e.Check(ctx); err != nil {
		return err
	}
	old, err := b.Read(ctx, s.reader)
	if err != nil {
		return err
	}
	if old != nil {
		return serverPublicationError("retired reader present")
	}
	live, err := b.Read(ctx, deploymentplan.ID(s.host))
	if err != nil {
		return err
	}
	meta := deploymentplan.Map(live["metadata"])
	if live == nil || meta["uid"] != s.uid || meta["deletionTimestamp"] != nil || !deploymentplan.Matches(s.host, live) {
		return serverPublicationError("permanent owner drift")
	}
	return s.pod.Verify(ctx, b, s.host, s.uid)
}

func (s *publicationSource) read(ctx context.Context, e *environmentCreateExecution, b environmentKubernetesBackend) (environmentCreateOwnedServerMaterial, error) {
	var empty environmentCreateOwnedServerMaterial
	if err := s.verify(ctx, e, b); err != nil {
		return empty, err
	}
	// Resolve the existing registry grant only inside the original container.
	// No DSN, JWT, private key or Secret data is an argument or diagnostic.
	root, name, subject := s.service.Root.RootFingerprint, s.proof.Server, "service:"+s.owner.Role
	raw, err := b.command(ctx, nil, "--namespace", s.pod.Namespace, "exec", "pod/"+s.pod.Name, "--container", s.owner.Container, "--", "/bin/sh", "-ec",
		`export PKI_DATABASE_URL="${VIDEO_CLOUD_DB_DSN:?}"; exec env "$@"`, "export-existing",
		"PKI_ENVIRONMENT="+e.Journal.Environment, "PKI_SERVER_NAME="+name, "PKI_SERVER_BOOTSTRAP_OWNER_CLIENT_STATE="+s.owner.ClientState,
		"PKI_SERVER_BOOTSTRAP_OWNER_CLIENT_SUBJECT="+subject, "PKI_SERVER_BOOTSTRAP_OWNER_CLIENT_ROOT_SHA256="+root,
		"/app/serviceidentity-bootstrap", "export-server", s.proof.State.StatePath, "service", subject, root, name)
	defer clear(raw)
	var material environmentCreateOwnedServerMaterial
	if err != nil || len(raw) > 256<<10 || decodeEnvironmentJSON(raw, &material) != nil || material.Environment != e.Journal.Environment || material.Name != name || material.Root != root || environmentPreflightBytesSHA256([]byte(material.Certificate)) != s.proof.Certificate {
		return empty, serverPublicationError("registered OpenBao export unavailable or certificate changed")
	}
	if err := verifyExportedServerIdentity(material, s.service); err != nil {
		return empty, err
	}
	if err := s.verify(ctx, e, b); err != nil {
		return empty, err
	}
	return material, nil
}

func verifyExportedServerIdentity(m environmentCreateOwnedServerMaterial, s environmentCreateServiceCeremony) error {
	bad := serverPublicationError("invalid original server key, chain, DNS name or validity")
	chain, ce := managedApplicationPublicChain([]byte(m.Certificate))
	root, re := parseFirstCertificatePEM([]byte(s.Root.Certificate))
	issuer, ie := parseFirstCertificatePEM([]byte(s.Intermediate.Certificate))
	pair, err := tls.X509KeyPair([]byte(m.Certificate), []byte(m.Key))
	if err != nil || len(pair.Certificate) != 3 || ce != nil || len(chain) != 3 || re != nil || ie != nil || !bytes.Equal(chain[1].Raw, issuer.Raw) || !bytes.Equal(chain[2].Raw, root.Raw) || environmentPreflightBytesSHA256(root.Raw) != s.Root.RootFingerprint || root.CheckSignatureFrom(root) != nil || issuer.CheckSignatureFrom(root) != nil || chain[0].CheckSignatureFrom(issuer) != nil || chain[0].IsCA || !slices.Equal(chain[0].DNSNames, []string{m.Name}) {
		return bad
	}
	roots, intermediates := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(root)
	intermediates.AddCert(issuer)
	if _, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates, DNSName: m.Name, CurrentTime: time.Now().UTC(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		return bad
	}
	return nil
}

// Reuse the ordinary child executor, Lease, immutable stage input and receipt.
// Only an absent target can produce a create plan. Never plan against a live
// Secret, which would allow adoption or an update.
func recoverCreateServerSecret(ctx context.Context, cfg deploymentConfig, e *environmentCreateExecution, parent *environmentCreatePlan, retired *deploymentplan.Plan, binding *environmentCustodyBinding, b environmentKubernetesBackend, review string, out io.Writer, run func(context.Context, string, *deploymentplan.Plan) error) error {
	j := e.Journal
	stage, ok := serverSecretCheckpoint(j)
	if !ok || parent == nil || retired == nil || run == nil || e.Check(ctx) != nil || cfg.Environment != e.Store.Environment || b.Store != e.Store || parent.Environment != cfg.Environment || parent.Stack != j.Stack || parent.ConfigurationSHA256 != deploymentplan.Digest(cfg) || retired.ConfigurationSHA256 != parent.ConfigurationSHA256 || retired.ReleaseSHA256 != deploymentplan.Digest(parent.Release) || parent.Bootstrap.Image != parent.Release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference {
		return serverPublicationError("original scope or release changed")
	}
	history := exportPublicationHistory(j)
	n := len(history.Entries)
	last := history.Entries[n-1]
	if err := checkExportRetirementJournal(history, last.Phase, retired); err != nil {
		return err
	}
	if err := verifyCleanupExport(cfg, e, binding, retired); err != nil {
		return err
	}
	r := retired.Resources[0]
	child, exists, err := readEnvironmentCreateStageProgress(e.Store, e, last.Phase, retired)
	absent := deploymentplan.Object{"resource_id": r.ID, "uid": r.UID, "absent": true}
	if err != nil || !exists || !child.Accepted || child.Owners[r.ID] != r.UID || child.InFlight != "" || child.Failed != "" || !slices.Equal(child.Completed, []string{r.ID}) || deploymentplan.Digest(jsonRawObject(history.Entries[n-2].Receipt)) != deploymentplan.Digest(absent) {
		return serverPublicationError("missing accepted retirement or absence receipt")
	}
	s := publicationSource{reader: r.ID}
	for _, owner := range environmentCreateApplicationOwners() {
		if "server-secret-"+owner.Name == stage {
			s.owner = owner
		}
	}
	if s.owner.Name == "" || decodeEnvironmentJSON(history.Entries[n-3].Receipt, &s.proof) != nil || s.proof.Client == nil || s.proof.State == nil {
		return serverPublicationError("original server proof missing")
	}
	s.service, err = exportServiceAuthorities(j, binding.ServiceRootSHA256)
	if err != nil {
		return err
	}
	if err = s.bindHost(cfg, e, parent, binding); err != nil {
		return err
	}
	s.pod, err = selectEnvironmentCreateExportPod(ctx, b, s.host, s.uid)
	if err != nil {
		return err
	}
	if err = s.verify(ctx, e, b); err != nil {
		return err
	}
	id := "Secret/" + s.pod.Namespace + "/" + s.owner.Name + "-tls"
	frozen, err := readEnvironmentCreateStageInput(e.Store, e, stage)
	if err != nil {
		return err
	}
	var prior deploymentplan.Journal
	if frozen != nil {
		if len(frozen.Resources) != 1 || frozen.Resources[0].ID != id || frozen.Resources[0].Action != "create" {
			return serverPublicationError("unexpected frozen publication plan")
		}
		prior, _, err = readEnvironmentCreateStageProgress(e.Store, e, stage, frozen)
		if err != nil {
			return err
		}
	} else if n != len(j.Entries) {
		return serverPublicationError("journal has no matching frozen publication plan")
	}
	live, err := b.Read(ctx, id)
	if err != nil {
		return err
	}
	uid := prior.Owners[id]
	if (uid == "" && live != nil) || (uid != "" && !originalPublicationSecret(live, uid, frozen.Resources[0].Desired)) {
		return serverPublicationError("unrecorded, missing or changed target Secret")
	}
	checker, err := environmentPreflightCheckerSHA256()
	if err != nil {
		return err
	}
	digest := deploymentplan.Digest([]any{"server-secret/v1", checker, e.owner, j, s.uid, s.pod, id, frozen, prior})
	if review == "" {
		fmt.Fprintf(out, "REVIEW environment=%s stage=%s retained=%d target=%s recorded=%t review-sha256=%s\n", cfg.Environment, stage, n, id, uid != "", digest)
		return nil
	}
	if digest != review {
		return serverPublicationError("review changed")
	}
	material, err := s.read(ctx, e, b)
	if err != nil {
		return err
	}
	defs := []deploymentplan.Definition{environmentCreateSecret(s.pod.Namespace, s.owner.Name+"-tls", map[string]string{"tls.crt": material.Certificate, "tls.key": material.Key, "ca.crt": s.service.Root.Certificate})}
	inputs := deploymentplan.Inputs{Environment: cfg.Environment, Stack: j.Stack, Operation: "scoped", ConfigurationSHA256: parent.ConfigurationSHA256, ReleaseSHA256: deploymentplan.Digest(parent.Release), BindingsSHA256: environmentCreateStageBindingsSHA(stage, defs)}
	plan, err := deploymentplan.Compile(inputs, defs, nil)
	if err != nil || len(plan.Resources) != 1 || plan.Resources[0].Action != "create" || plan.Resources[0].ID != id || frozen != nil && frozen.SHA256() != plan.SHA256() {
		return serverPublicationError("publication differs from the original single create")
	}
	prefix := deploymentplan.Digest(history.Entries)
	// Revalidate the source under the execution Lease immediately before writing.
	guard := publicationWriteGuard(func(ctx context.Context, action string, body deploymentplan.Object) error {
		if action != "create" || uid != "" || deploymentplan.ID(body) != id || deploymentplan.Digest(body) != deploymentplan.Digest(plan.Resources[0].Desired) {
			return serverPublicationError("unexpected mutation")
		}
		if err := s.verify(ctx, e, b); err != nil {
			return err
		}
		return verifyExportedServerIdentity(material, s.service)
	})
	if err := run(context.WithValue(ctx, publicationWriteGuardKey{}, guard), stage, plan); err != nil {
		return err
	}
	if err := e.Check(ctx); err != nil {
		return err
	}
	if len(e.Journal.Entries) != n+1 || deploymentplan.Digest(e.Journal.Entries[:n]) != prefix || e.Journal.Entries[n].Key != "kubernetes/"+stage || e.Journal.Entries[n].State != "completed" {
		return serverPublicationError("original history or final receipt changed")
	}
	accepted, exists, err := readEnvironmentCreateStageProgress(e.Store, e, stage, plan)
	if err != nil || !exists || !accepted.Accepted || accepted.InFlight != "" || accepted.Failed != "" || !slices.Equal(accepted.Completed, []string{id}) || uid != "" && uid != accepted.Owners[id] {
		return serverPublicationError("missing native acceptance")
	}
	live, err = b.Read(ctx, id)
	if err != nil {
		return err
	}
	if !originalPublicationSecret(live, accepted.Owners[id], plan.Resources[0].Desired) {
		return serverPublicationError("published Secret readback changed")
	}
	if err := e.Check(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "PASS environment=%s scope=server-secret retained=%d deployment-completed=false\n", cfg.Environment, n)
	return nil
}

func originalPublicationSecret(live deploymentplan.Object, uid string, want deploymentplan.Object) bool {
	m := deploymentplan.Map(live["metadata"])
	return environmentBootstrapOwnerUUID.MatchString(uid) && m["uid"] == uid && m["deletionTimestamp"] == nil && deploymentplan.Matches(want, live) && deploymentplan.Digest(want["data"]) == deploymentplan.Digest(live["data"])
}

type publicationWriteGuardKey struct{}
type publicationWriteGuard func(context.Context, string, deploymentplan.Object) error
