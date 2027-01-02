package main

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const productMQTTTrust = "pki-create-mqtt-consumer-trust"

// Render the actual catalog with the enrolled product bindings. Use the
// original allocation observations, never allocate or refresh them here.
func (r *createApplicationResume) qualifyProductCRLs(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt environmentCreateBootstrapRuntime, b environmentIdentityBindings, live []deploymentplan.Object) error {
	r.productCRLSHA = ""
	// A completed initializer was rendered from the compiled workload.
	// Re-rendering from current observation bindings can invent an fsGroup
	// and a different token mode. Authenticate both the live trust and the
	// exact frozen consumer inputs before comparing the complete Pod specs.
	if r.products != nil && r.products.interrupted {
		if r.workload == nil || r.workload.Plan == nil || rt.Execution == nil || rt.applicationResume != r || rt.ServiceCeremony == nil {
			return productHistoryError("missing original product workload for CRL verification")
		}
		if _, err := verifiedProductMQTTTrust(rt.Execution, r, live); err != nil {
			return err
		}
		defs, err := compiledProductCRLInputs(parent.Bootstrap, rt, r.workload.Plan)
		if err != nil {
			return err
		}
		return r.verifyProductCRLJobs(ctx, cfg, parent, rt, defs)
	}
	store := rt.Execution.Store
	snapshot, err := readEnvironmentDeploymentSnapshot(cfg, store)
	if err != nil {
		return err
	}
	release, err := accountRegistrationCRLRefreshRelease(cfg, parent.Release, snapshot.Operator)
	if err != nil {
		return err
	}
	support, err := renderEnvironmentZammad(ctx, cfg, store, release, "create", snapshot.ZammadValues, snapshot.ZammadChart)
	if err != nil {
		return err
	}
	var defs []deploymentplan.Definition
	err = withEnvironmentRenderInputs(cfg, store, release, snapshot, func(values map[string]string) error {
		var err error
		defs, err = renderEnvironmentResources(values, b, release, support)
		return err
	})
	if err != nil {
		return err
	}
	defs, err = bindFreshProductTargetDefinitions(ctx, cfg, store, b, defs)
	if err != nil {
		return err
	}
	defs, err = productCRLInputs(parent.Bootstrap, rt, defs, live, false)
	if err != nil {
		return err
	}
	return r.verifyProductCRLJobs(ctx, cfg, parent, rt, defs)
}

func (r *createApplicationResume) verifyProductCRLJobs(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt environmentCreateBootstrapRuntime, defs []deploymentplan.Definition) error {
	jobs, err := renderCreateProductPublicCRLs(ctx, cfg, parent.Bootstrap, rt, *rt.ServiceCeremony, defs)
	if err != nil {
		return err
	}
	return r.bindProductCRLJobs(ctx, cfg, parent, rt, jobs)
}

// Before the first apply, initializeCreateProductPublicCRLs compares the
// rendered Jobs. Recovery instead compares with the compiled child, which
// already includes the generation-specific OpenBao identity and TLS mode.
func (r *createApplicationResume) bindProductCRLJobs(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt environmentCreateBootstrapRuntime, jobs []deploymentplan.Definition) error {
	r.productCRLSHA = ""
	if r.products != nil && r.products.interrupted {
		if r.workload == nil || r.workload.CRLs == nil || rt.Execution == nil || len(jobs) != 2 {
			return productHistoryError("missing completed product CRL initializer scope")
		}
		projected, err := projectEnvironmentCreateCustodyStage(withEnvironmentCreateBootstrapRuntime(ctx, rt), cfg, rt.Execution.Store, parent, rt.Execution, jobs, r.workload.CRLs)
		if err != nil {
			return err
		}
		jobs = productInitializerJobs(projected)
		if len(jobs) != 2 || productCRLProof(jobs) != productCRLProof(productInitializerJobs(environmentCreateDefinitions(r.workload.CRLs))) {
			return productHistoryError("product initializer Pods differ from the completed CRL receipt after custody projection")
		}
	}
	r.productCRLSHA = productCRLProof(jobs)
	return nil
}

func productInitializerJobs(defs []deploymentplan.Definition) []deploymentplan.Definition {
	var jobs []deploymentplan.Definition
	for _, d := range defs {
		if d.Object["kind"] == "Job" {
			jobs = append(jobs, d)
		}
	}
	return jobs
}

// The grant can change between enrollment and cleanup. Only the generated
// Job name carries that session suffix. Bind every public initializer Pod,
// including its owner scope, command, image and security context.
func productCRLProof(jobs []deploymentplan.Definition) string {
	hashes := make([]string, 0, len(jobs))
	for _, job := range jobs {
		hashes = append(hashes, deploymentplan.Digest(environmentPKIPod(job.Object)))
	}
	sort.Strings(hashes)
	return deploymentplan.Digest(hashes)
}

func compiledProductCRLInputs(p environmentCreateBootstrapPlan, rt environmentCreateBootstrapRuntime, plan *deploymentplan.Plan) ([]deploymentplan.Definition, error) {
	var live []deploymentplan.Object
	for _, res := range plan.Resources {
		if res.Action == "retain" && res.ID == "ConfigMap/"+p.Stack+"-video-cloud/"+productMQTTTrust {
			if res.ID != deploymentplan.ID(res.Desired) || res.ID != deploymentplan.ID(res.Baseline) {
				return nil, productHistoryError("retained ConfigMap ID changed: " + res.ID)
			}
			live = append(live, res.Baseline)
		}
	}
	return productCRLInputs(p, rt, environmentCreateDefinitions(plan), live, true)
}

func productCRLInputs(p environmentCreateBootstrapPlan, rt environmentCreateBootstrapRuntime, defs []deploymentplan.Definition, live []deploymentplan.Object, compiled bool) ([]deploymentplan.Definition, error) {
	var owners []string
	for _, product := range p.ProductIdentities {
		if product.Subject == "service:mqtt" || product.Subject == "service:shadow" {
			owners = append(owners, environmentCustodyProductWorkload(strings.TrimPrefix(product.Subject, "service:")))
		}
	}
	if len(owners) == 0 {
		return defs, nil
	}
	e := rt.Execution
	if e == nil || e.Journal.Stack != p.Stack || e.Journal.Environment != p.Environment || e.Journal.PlanSHA256 != rt.ExecutionSHA256 {
		return nil, productHistoryError("missing original product CRL execution")
	}
	source, err := verifiedProductMQTTTrust(e, rt.applicationResume, live)
	if err != nil {
		return nil, err
	}
	ns := p.Stack + "-video-cloud"
	id := deploymentplan.ID(source.Object)
	uid := deploymentplan.Map(source.Object["metadata"])["uid"]
	bad := func(reason string) ([]deploymentplan.Definition, error) {
		return nil, environmentCreateBootstrapBlocker("product public CRL owner=" + strings.Join(owners, ",") + " manifest=" + id + "/crls.json reason=" + reason)
	}
	out := make([]deploymentplan.Definition, 0, len(defs)+1)
	retained := false
	for _, d := range defs {
		if deploymentplan.ID(d.Object) != id {
			out = append(out, d)
			continue
		}
		m := deploymentplan.Map(d.Object["metadata"])
		if retained || d.Retire || compiled && (!d.Retain || m["uid"] != uid) || m["uid"] != nil && m["uid"] != uid || d.Object["data"] != nil && deploymentplan.Digest(d.Object["data"]) != deploymentplan.Digest(source.Object["data"]) {
			return bad("conflicting-target")
		}
		retained = true
	}
	if compiled && !retained {
		return bad("missing-retained-target")
	}
	for _, owner := range owners {
		worker := mqttFoundationTarget(out, "Deployment", owner)
		container := mqttFoundationPrimary(worker)
		file, err := managedMQTTConsumerFile(worker, container, "mqtt-pki-crls", "crls.json")
		if err != nil || deploymentplan.ID(worker) != "Deployment/"+ns+"/"+owner || file.kind != "ConfigMap" || file.reference != productMQTTTrust || file.file != mqttFoundationEnv(container, "VIDEO_CLOUD_MQTT_SERVER_CRL_MANIFEST") {
			return bad("missing-consumer-" + owner)
		}
	}
	// The initializer needs only the public manifest. Keep the apply target intact.
	source.Object["data"] = deploymentplan.Object{"crls.json": deploymentplan.Map(source.Object["data"])["crls.json"]}
	return append(out, source), nil
}

// Resolve only the original public producer. The scoped review, Bootstrap
// and the compiled workload must all see the same UID and both MQTT issuers.
func verifiedProductMQTTTrust(e *environmentCreateExecution, app *createApplicationResume, live []deploymentplan.Object) (deploymentplan.Definition, error) {
	original, j, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/managed-application-owners")
	if err != nil {
		return deploymentplan.Definition{}, err
	}
	stack := e.Journal.Stack
	ns := stack + "-video-cloud"
	id := "ConfigMap/" + ns + "/" + productMQTTTrust
	bad := func(reason string) (deploymentplan.Definition, error) {
		return deploymentplan.Definition{}, environmentCreateBootstrapBlocker("product public CRL owner=mqtt,shadow manifest=" + id + "/crls.json reason=" + reason)
	}
	uid := j.Owners[id]
	if !environmentBootstrapOwnerUUID.MatchString(uid) || original.Stack != stack {
		return bad("unverified-owner")
	}
	var data deploymentplan.Object
	for _, res := range original.Resources {
		if res.ID != id {
			continue
		}
		if data != nil || deploymentplan.ID(res.Desired) != id || (res.Action != "retain" && res.Action != "create" && res.Action != "update") {
			return bad("invalid-producer")
		}
		data = deploymentplan.Map(res.Desired["data"])
	}
	manifest := deploymentplan.String(data["crls.json"])
	if manifest == "" {
		return bad("missing-original-manifest")
	}
	found := false
	for _, o := range live {
		if deploymentplan.ID(o) != id {
			continue
		}
		m := deploymentplan.Map(o["metadata"])
		if found || o["apiVersion"] != "v1" || m["uid"] != uid || m["deletionTimestamp"] != nil || deploymentplan.Digest(o["data"]) != deploymentplan.Digest(data) {
			return bad("owner-or-content-drift")
		}
		found = true
	}
	if !found {
		return bad("missing-retained-source")
	}
	if app != nil && app.products != nil {
		if err := app.verifyMQTTManifest(manifest); err != nil {
			return deploymentplan.Definition{}, err
		}
	}
	return deploymentplan.Definition{Retain: true, Object: deploymentplan.Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": deploymentplan.Object{"namespace": ns, "name": productMQTTTrust, "uid": uid}, "data": data}}, nil
}

func (r *createApplicationResume) verifyMQTTManifest(manifest string) error {
	root, intermediate := r.roots["mqtt"], r.intermediates["mqtt"]
	expected := environmentCreateServiceCRLManifest(root, "/var/lib/mqtt-trust/root-crl.json", intermediate)
	var actual, want []json.RawMessage
	if root.ID == "" || intermediate.ID == "" || root.ID == intermediate.ID || root.Domain != "mqtt" || intermediate.Domain != "mqtt" || json.Unmarshal([]byte(manifest), &actual) != nil || len(actual) != 2 || json.Unmarshal([]byte(expected), &want) != nil || len(want) != 2 {
		return environmentCreateBootstrapBlocker("product public CRL owner=mqtt,shadow manifest=" + productMQTTTrust + "/crls.json expected_root=" + root.ID + " expected_intermediate=" + intermediate.ID + " reason=issuer-count-or-registry-mismatch")
	}
	for i, issuer := range []environmentCreateRegisteredIssuer{root, intermediate} {
		if !samePersistedJSONReceipt(actual[i], want[i]) {
			return environmentCreateBootstrapBlocker("product public CRL owner=mqtt,shadow manifest=" + productMQTTTrust + "/crls.json expected_issuer=" + issuer.ID + " reason=issuer-or-state-mismatch")
		}
	}
	return nil
}

func (r *createApplicationResume) reviewProductInitializers(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt environmentCreateBootstrapRuntime, trust deploymentplan.Object) error {
	e := rt.Execution
	ca, pem, err := readIssuerEnrollmentInitialTrust(e.Store, e.Journal.PlanSHA256)
	if err != nil {
		return err
	}
	cert, err := parseFirstCertificatePEM([]byte(pem))
	if err != nil {
		return err
	}
	rt.OpenBao.CACertPath = ca
	rt.TransportTrustConfigMap = "pki-create-transport-trust"
	rt.TransportCAPEM = pem
	rt.TransportRootSHA256 = environmentPreflightBytesSHA256(cert.Raw)
	rt.TransportSecrets = map[string]string{}
	for _, role := range []string{"pki-controller", "certissuer", "account-manager"} {
		rt.TransportSecrets[role] = "pki-create-" + role + "-transport"
	}
	rt.ServiceCeremony = rt.AcceptedIssuerEnrollment
	return r.qualifyProductCRLs(ctx, cfg, parent, rt, environmentIdentityBindings{}, []deploymentplan.Object{trust})
}
