package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Render real registration projections. The fake backend only permits public
// issuance lookups, the pinned ConfigMap and the Account Manager listener.
type registrationFixture struct {
	cfg               deploymentConfig
	binding           *environmentCustodyBinding
	live              []deploymentplan.Object
	plan              *deploymentplan.Plan
	states            map[string][]environmentCustodyPublicState
	rows              []map[string]string
	root              []byte
	listener, account deploymentplan.Object
	issuer            *x509.Certificate
	rootKey           *ecdsa.PrivateKey
	key               *ecdsa.PrivateKey
	now               time.Time
	queries           int
}

func newRegistrationFixture(t *testing.T) *registrationFixture {
	t.Helper()
	type obj = deploymentplan.Object
	const ns = "video-cloud-dev-video-cloud"
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "identities", "PKI_STATE_LEASE_DURATION": "30s"}}
	for _, flag := range []string{"MQTT_FOUNDATION", "SHADOW_WORKER", "OTA_SERVICE", "VIDEO_STORAGE_SERVICE", "WEBRTC_SERVICE"} {
		cfg.Values[flag+"_REGISTRATION_ENABLED"] = "true"
	}
	products, err := environmentCreateProductIdentityIntent(cfg)
	if err != nil || len(products) != 5 {
		t.Fatal(products, err)
	}
	b, err := createEnvironmentCustodyBinding(cfg, environmentCreateBootstrapPlan{Environment: "dev", Stack: "video-cloud-dev", ProductIdentities: products}, strings.Repeat("a", 64), strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	ca := newLKEPlatformCertificateFixture(t, cfg.Values)
	b.ServiceRootSHA256 = environmentPreflightBytesSHA256(ca.issuer.Raw)
	root, err := kubernetesSecretBytes(ca.listener, "client-ca.crt")
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(22), Subject: pkix.Name{CommonName: "registration issuer"}, NotBefore: ca.now.Add(-time.Hour), NotAfter: ca.now.Add(6 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, SubjectKeyId: []byte{7, 8, 9}}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.issuer, &key.PublicKey, ca.issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	chain := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) + string(root)
	f := &registrationFixture{rootKey: ca.issuerKey, cfg: cfg, binding: b, states: map[string][]environmentCustodyPublicState{}, root: root, listener: ca.listener, issuer: issuer, key: key, now: ca.now, plan: &deploymentplan.Plan{Inputs: deploymentplan.Inputs{Operation: "upgrade", Environment: "dev", Stack: "video-cloud-dev"}}}
	f.crl(t, ca.now, nil)
	var defs []deploymentplan.Definition
	for i, p := range products {
		id := environmentCustodyProductWorkload(strings.TrimPrefix(p.Subject, "service:"))
		name := strings.TrimPrefix(id, "video-cloud-")
		_, leaf := lkeTestLeaf(t, issuer, key, big.NewInt(int64(i+30)), pkix.Name{CommonName: p.Subject}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, ca.now.Add(-15*time.Minute))
		cert, err := parseFirstCertificatePEM(leaf)
		if err != nil {
			t.Fatal(err)
		}
		f.rows = append(f.rows, map[string]string{"subject": p.Subject, "leaf": string(leaf), "chain": chain})
		f.states[ns+"/"+id] = []environmentCustodyPublicState{{Subject: p.Subject, RootSHA256: b.ServiceRootSHA256, Fingerprint: environmentPreflightBytesSHA256(cert.Raw), PublicKeySHA256: environmentPreflightBytesSHA256(cert.RawSubjectPublicKeyInfo), StateSHA256: strings.Repeat("c", 64)}}
		c := obj{"name": name, "command": []any{"/app/" + name}, "image": "candidate", "volumeMounts": []any{environmentCreateServiceMount("platform-service-identity", "/etc/video_cloud/platform-service", true)}}
		prefix := registrationFilePrefix(p.Service)
		c["env"] = environmentCreateEnv(map[string]string{prefix + "CLIENT_CERT": "old.crt", prefix + "CLIENT_KEY": "old.key", prefix + "SERVER_CA": "old.pem"})
		pod := obj{"securityContext": obj{"runAsUser": float64(12345), "fsGroup": float64(23456)}, "containers": []any{c}, "volumes": []any{environmentCreateServiceVolume("platform-service-identity", "secret", strings.Split(p.ID, "/")[2])}}
		defs = append(defs, deploymentplan.Definition{Object: obj{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": obj{"name": id, "namespace": ns}, "spec": obj{"template": obj{"spec": pod}}}})
	}
	rendered, err := projectEnvironmentCustodyResources(cfg.Values, "dev", b, "", defs)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range rendered {
		if d.Object["kind"] != "Deployment" {
			continue
		}
		live := deploymentplan.Clone(d.Object)
		for _, product := range products {
			if deploymentplan.Map(live["metadata"])["name"] != environmentCustodyProductWorkload(product.Service) {
				continue
			}
			if !nativeRegistrationProjection(d.Object, mqttFoundationPrimary(d.Object), product.Service) {
				t.Fatal("missing managed projection", product.Subject)
			}
			// The live side is still on the old release until rollout.
			pod := environmentPKIPod(live)
			pod["volumes"] = append(certIssuerObjectList(pod["volumes"]), environmentCreateServiceVolume("platform-service-identity", "secret", strings.Split(product.ID, "/")[2]))
			c := mqttFoundationPrimary(live)
			prefix := registrationFilePrefix(product.Service)
			c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{prefix + "CLIENT_CERT": "/etc/video_cloud/platform-service/client.crt", prefix + "CLIENT_KEY": "/etc/video_cloud/platform-service/client.key", prefix + "SERVER_CA": "/etc/video_cloud/platform-service/server-ca.crt"}))
			c["volumeMounts"] = append(certIssuerObjectList(c["volumeMounts"]), environmentCreateServiceMount("platform-service-identity", "/etc/video_cloud/platform-service", true))
		}
		uid := "uid-" + deploymentplan.ID(live)
		deploymentplan.Map(live["metadata"])["uid"] = uid
		mqttFoundationPrimary(live)["image"] = "current"
		f.live = append(f.live, live)
		f.plan.Resources = append(f.plan.Resources, deploymentplan.Resource{ID: deploymentplan.ID(live), UID: uid, Action: "update", Desired: d.Object})
	}
	c := obj{"name": "app", "env": environmentCreateEnv(map[string]string{"ACCOUNT_MANAGER_SERVICE_REGISTRATION_CLIENT_CRL": staticRegistrationCRLPath}), "volumeMounts": []any{environmentCreateServiceMount("tls", "/etc/rtk-account-manager/service-registration", true)}}
	pod := obj{"containers": []any{c}, "volumes": []any{environmentCreateServiceVolume("tls", "secret", serviceRegistrationTLSSecretName)}}
	f.account = obj{"kind": "Deployment", "metadata": obj{"namespace": "video-cloud-dev-account-manager", "name": "account-manager", "uid": "account"}, "spec": obj{"template": obj{"spec": pod}}}
	f.plan.Resources = append(f.plan.Resources, deploymentplan.Resource{ID: deploymentplan.ID(f.account), Action: "retain", UID: "account", Desired: deploymentplan.Clone(f.account)})
	return f
}

func (f *registrationFixture) crl(t *testing.T, at time.Time, revoked []*big.Int) {
	deploymentplan.Map(f.listener["data"])["client.crl"] = base64.StdEncoding.EncodeToString(lkeTestCRL(t, f.issuer, f.key, at, revoked))
}
func (f *registrationFixture) runtime(t *testing.T, upgrade bool) *deploymentCheckRuntime {
	r := newDeploymentCheckRuntime(t.Context(), "dev")
	r.custodyRequired = true
	r.custodyReader = &maintenanceRuntime{cfg: f.cfg}
	pod := registrationTestPod(f.account)
	r.custodyReader.readOverride = func(_ context.Context, id string) (deploymentplan.Object, error) {
		switch id {
		case deploymentplan.ID(pod):
			return pod, nil
		case "ReplicaSet/video-cloud-dev-account-manager/account-rs":
			return registrationTestRS(deploymentplan.String(deploymentplan.Map(f.account["metadata"])["uid"])), nil
		case "ConfigMap/video-cloud-dev-video-cloud/pki-create-service-trust":
			return deploymentplan.Object{"data": deploymentplan.Object{"root.pem": string(f.root)}}, nil
		case "Deployment/video-cloud-dev-account-manager/account-manager":
			return f.account, nil
		case "Secret/video-cloud-dev-account-manager/" + serviceRegistrationTLSSecretName:
			return f.listener, nil
		default:
			t.Fatalf("unexpected read %s", id)
			return nil, nil
		}
	}
	r.custodyReader.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if args[len(args)-1] == "json" && strings.Contains(strings.Join(args, " "), "get pods") {
			return json.Marshal(map[string]any{"items": []any{pod}})
		}
		if args[len(args)-1] == staticRegistrationCRLPath {
			return kubernetesSecretBytes(f.listener, "client.crl")
		}
		f.queries++
		q := args[len(args)-1]
		if !strings.HasPrefix(q, "SELECT ") || !strings.Contains(q, "c.revoked_at IS NULL") || !strings.Contains(q, "c.status='succeeded'") || strings.Contains(q, "private_key") {
			t.Fatal("unexpected registry query")
		}
		for _, ss := range f.states {
			for _, s := range ss {
				if !strings.Contains(q, s.Fingerprint) {
					t.Fatal("fingerprint omitted")
				}
			}
		}
		return json.Marshal(f.rows)
	}
	if upgrade {
		r.preflightPlan = f.plan
	} else {
		r.devHealth = &devHealthChecks{}
		r.admitRegistration = sync.OnceValue(func() error { return f.admit(r, f.now) })
	}
	return r
}
func (f *registrationFixture) admit(r *deploymentCheckRuntime, until time.Time) error {
	var err error
	r.registrations, err = r.registrationAdmission(f.binding, f.live, f.states, until)
	return err
}
func TestManagedRegistrationHealthAndUpgrade(t *testing.T) {
	f := newRegistrationFixture(t)
	s, err := newSecretStore(t.TempDir(), "dev")
	if err != nil {
		t.Fatal(err)
	}
	s.checkRuntime = f.runtime(t, false)
	if !s.checkRuntime.managedRegistrationScope() {
		t.Fatal("health did not select custody")
	}
	if err := verifyAccountRegistrationPublicCRLRuntime(s, f.now, liveDeploymentList{}); err != nil {
		t.Fatal(err)
	}
	if len(s.checkRuntime.registrations.clients) != 5 {
		t.Fatal("missing health clients")
	}
	r := f.runtime(t, true)
	upgrade := s
	upgrade.checkRuntime = r
	check := func(at time.Time) error {
		return verifyAccountRegistrationPublicCRLRuntime(upgrade, at, liveDeploymentList{})
	}
	if !r.managedRegistrationScope() {
		t.Fatal("upgrade did not select custody")
	}
	until := f.now.Add(45 * time.Minute)
	if err := check(f.now); err == nil {
		t.Fatal("missing admission accepted")
	}
	if err := f.admit(r, until); err != nil {
		t.Fatal(err)
	}
	if len(r.registrations.clients) != 5 {
		t.Fatal("missing upgrade clients")
	}
	for _, at := range []time.Time{f.now, f.now.Add(30 * time.Minute)} {
		if err := check(at); err != nil {
			t.Fatal(err)
		}
	}
	if f.queries != 2 {
		t.Fatalf("expected one issuance read per run, got %d", f.queries)
	}
	if err := check(until); err == nil || !strings.Contains(err.Error(), "validity period") {
		t.Fatal("expired managed clients at exact cutoff", err)
	}
	if err := check(until.Add(time.Second)); err == nil {
		t.Fatal("accepted short proof")
	}
	for i, row := range f.rows {
		t.Run(row["subject"], func(t *testing.T) {
			f.crl(t, f.now, []*big.Int{big.NewInt(int64(i + 30))})
			for _, rt := range []*deploymentCheckRuntime{s.checkRuntime, r} {
				err := rt.verifyManagedRegistrationAt(t.Context(), s, f.now, false)
				if err == nil || !strings.Contains(err.Error(), row["subject"]) || !strings.Contains(err.Error(), "revoked") {
					t.Fatal("revoked client accepted", err)
				}
			}
		})
	}
	f.crl(t, f.now.Add(-40*time.Minute), nil)
	if err := check(f.now); err != nil {
		t.Fatal(err)
	}
	if err := check(f.now.Add(20 * time.Minute)); err == nil || !strings.Contains(err.Error(), "CRL") {
		t.Fatal("expired CRL accepted", err)
	}
	f.crl(t, f.now, nil)
	other := newLKEPlatformCertificateFixture(t, f.cfg.Values)
	deploymentplan.Map(f.listener["data"])["client-ca.crt"] = deploymentplan.Map(other.listener["data"])["client-ca.crt"]
	if err := check(f.now); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Fatal("wrong client CA accepted", err)
	}
}

func TestManagedRegistrationRefusesDrift(t *testing.T) {
	for _, mode := range []string{"owner-uid", "missing-mount", "candidate-file", "current-file", "candidate-root", "missing-admission", "fingerprint", "public-key", "missing-issuance", "same-subject-new-leaf", "duplicate-issuance", "wrong-root", "issuer-swapped", "missing-target", "missing-trust", "foreign-generation", "wrong-operation"} {
		t.Run(mode, func(t *testing.T) {
			f := newRegistrationFixture(t)
			r := f.runtime(t, true)
			target := f.plan.Resources[0].Desired
			key := strings.TrimPrefix(f.plan.Resources[0].ID, "Deployment/")
			record := &f.states[key][0]
			switch mode {
			case "owner-uid":
				f.plan.Resources[0].UID = "other"
			case "missing-mount":
				mqttFoundationPrimary(target)["volumeMounts"] = nil
			case "candidate-file":
				managedNamedField(mqttFoundationPrimary(target)["env"], "PKI_STATE_BACKEND")["value"] = "file"
			case "current-file":
				managedNamedField(mqttFoundationPrimary(f.live[0])["env"], "PKI_STATE_BACKEND")["value"] = "file"
			case "candidate-root":
				managedNamedField(mqttFoundationPrimary(target)["env"], "PKI_REGISTRATION_ROOT_SHA256")["value"] = strings.Repeat("d", 64)
			case "missing-admission":
				delete(f.states, key)
			case "fingerprint":
				record.Fingerprint = strings.Repeat("d", 64)
			case "public-key":
				record.PublicKeySHA256 = strings.Repeat("d", 64)
			case "missing-issuance":
				f.rows = f.rows[1:]
			case "duplicate-issuance":
				f.rows = append(f.rows, f.rows[0])
			case "same-subject-new-leaf":
				_, another := lkeTestLeaf(t, f.issuer, f.key, big.NewInt(902), pkix.Name{CommonName: f.rows[0]["subject"]}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, f.now)
				f.rows[0]["leaf"] = string(another)
			case "wrong-root":
				record.RootSHA256 = strings.Repeat("e", 64)
			case "issuer-swapped":
				f.rows[0]["chain"] = string(f.root) + string(f.root)
			case "missing-target":
				f.plan.Resources = f.plan.Resources[1:]
			case "missing-trust":
				f.root = nil
			case "foreign-generation":
				f.binding.Generation = strings.Repeat("f", 64)
			case "wrong-operation":
				f.plan.Operation = "create"
			}
			if err := f.admit(r, f.now); err == nil || r.registrations != nil {
				t.Fatal("unsafe registration accepted")
			}
		})
	}
}

func TestManagedRegistrationReferenceUnion(t *testing.T) {
	f := newRegistrationFixture(t)
	products, err := environmentCreateProductIdentityIntent(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	all, err := runtimeSecretReferenceIndex("video-cloud-dev", f.live)
	if err != nil {
		t.Fatal(err)
	}
	for _, plan := range []*deploymentplan.Plan{nil, f.plan} {
		refs, err := registrationConsumerReferences(f.cfg, f.binding, f.live, plan)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range products {
			if !all[p.ID] || refs[p.ID] {
				t.Fatalf("unexpected client/other Secret scope %s", p.ID)
			}
		}
	}
	if deploymentplan.Map(f.plan.Resources[0].Desired["metadata"])["uid"] != nil {
		t.Fatal("modified candidate")
	}
	old := products[0].ID
	extra := deploymentplan.Object{"kind": "Pod", "metadata": deploymentplan.Object{"namespace": "video-cloud-dev-video-cloud", "name": "another"}, "spec": deploymentplan.Object{"volumes": []any{environmentCreateServiceVolume("extra", "secret", strings.Split(old, "/")[2])}}}
	refs, err := registrationConsumerReferences(f.cfg, f.binding, append(f.live, extra), f.plan)
	if err != nil || !refs[old] {
		t.Fatal("additional active reference lost", err)
	}
	f.plan.Resources = append(f.plan.Resources, deploymentplan.Resource{ID: deploymentplan.ID(extra), Action: "create", Desired: extra})
	refs, err = registrationConsumerReferences(f.cfg, f.binding, f.live, f.plan)
	if err != nil || !refs[old] {
		t.Fatal("additional candidate reference lost", err)
	}
}

func TestManagedRegistrationListenerFailure(t *testing.T) {
	for _, mode := range []string{"server-trust", "dns", "CRL-signature", "wrong-purpose", "listener-uid", "listener-profile", "unverified-export"} {
		t.Run(mode, func(t *testing.T) {
			f := newRegistrationFixture(t)
			r := f.runtime(t, true)
			if err := f.admit(r, f.now); err != nil {
				t.Fatal(err)
			}
			other := newLKEPlatformCertificateFixture(t, f.cfg.Values)
			data := deploymentplan.Map(f.listener["data"])
			switch mode {
			case "server-trust":
				r.registrations.serverCA, _ = kubernetesSecretBytes(other.listener, "client-ca.crt")
			case "dns":
				if err := r.registrations.verify(f.listener, "foreign.invalid", f.now); err == nil {
					t.Fatal("wrong DNS accepted")
				}
				return
			case "CRL-signature":
				data["client.crl"] = deploymentplan.Map(other.listener["data"])["client.crl"]
			case "wrong-purpose":
				client := &r.registrations.clients[0]
				_, raw := lkeTestLeaf(t, f.issuer, f.key, big.NewInt(109), pkix.Name{CommonName: client.subject}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, f.now)
				client.chain[0], _ = parseFirstCertificatePEM(raw)
			case "listener-uid":
				deploymentplan.Map(f.account["metadata"])["uid"] = "replaced"
			case "listener-profile":
				mqttFoundationPrimary(f.account)["volumeMounts"] = nil
			case "unverified-export":
				mqttFoundationPrimary(f.account)["env"] = environmentCreateEnv(map[string]string{"ACCOUNT_MANAGER_SERVICE_REGISTRATION_CLIENT_CRL": accountRegistrationCRLBundlePath})
			}
			if err := r.verifyManagedRegistrationAt(t.Context(), secretStore{}, f.now, false); err == nil {
				t.Fatal("listener accepted")
			}
		})
	}
}

func TestManagedRegistrationRejectsMissingOrUnrelatedRuntime(t *testing.T) {
	f := newRegistrationFixture(t)
	c := compiledEnvironmentDeployment{Configuration: f.cfg, Plan: f.plan}
	if err := c.verifyRuntimePKIWindow(t.Context(), secretStore{}, f.now, f.now, nil); err == nil || !strings.Contains(err.Error(), "missing registration custody") {
		t.Fatal(err)
	}
	r := f.runtime(t, true)
	if err := f.admit(r, f.now); err != nil {
		t.Fatal(err)
	}
	r.frozenBackend = &environmentKubernetesBackend{}
	unrelated := *f.plan
	r.preflightPlan = &unrelated
	if err := c.verifyRuntimePKIWindow(t.Context(), secretStore{checkRuntime: r}, f.now, f.now, nil); err == nil {
		t.Fatal("borrowed another check's proof")
	}
}

func TestManagedRegistrationOTAApproval(t *testing.T) {
	f := newRegistrationFixture(t)
	// Use one plan for all five managed clients and the OTA compatibility
	// check. Its legacy OTA Secret was signed by an unrelated issuer.
	p, release, store, objects, state := otaRegistrationPrerequisiteFixture(t, "dev")
	for _, managed := range f.plan.Resources {
		if managed.ID == deploymentplan.ID(f.account) {
			continue
		}
		if client := otaStartupContainer(managed.Desired); client != nil {
			for i, res := range p.Resources {
				if res.ID != managed.ID {
					continue
				}
				ota := otaStartupContainer(res.Desired)
				client["image"] = ota["image"]
				client["env"] = append(certIssuerObjectList(client["env"]), certIssuerObjectList(ota["env"])...)
				removeRegistrationFiles(environmentPKIPod(managed.Desired), client, "ota")
				managed.Baseline = res.Baseline
				p.Resources[i] = managed
			}
		} else {
			p.Resources = append(p.Resources, managed)
		}
	}
	for _, res := range p.Resources {
		if res.ID == deploymentplan.ID(f.account) {
			deploymentplan.Map(f.account["metadata"])["uid"] = res.UID
			mount := managedNamedField(mqttFoundationPrimary(res.Desired)["volumeMounts"], "account-manager-service-registration-tls")
			mount["mountPath"] = "/etc/rtk-account-manager/service-registration"
			mount["readOnly"] = true
		}
	}
	f.plan = p
	r := f.runtime(t, true)
	until := f.now.Add(15 * time.Minute)
	if err := f.admit(r, until); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{f.now, until} {
		if err := r.verifyManagedRegistrationAt(t.Context(), store, at, false); err != nil {
			t.Fatal(err)
		}
	}
	proof := r.otaRegistrationProof()
	read := func(_ context.Context, id string) (deploymentplan.Object, error) {
		if strings.HasSuffix(id, "/"+otaServiceIdentitySecretName) {
			t.Fatal("used the legacy OTA Secret for authorization")
		}
		return deploymentplan.Clone(objects[id]), nil
	}
	queries := 0
	command := func(_ context.Context, args ...string) ([]byte, error) {
		queries++
		q := args[len(args)-1]
		if !strings.Contains(q, "'service:ota'") || !strings.Contains(q, "'"+environmentPreflightBytesSHA256(f.issuer.Raw)+"'") {
			t.Fatal("authorization query did not use the admitted issuer")
		}
		return json.Marshal(state)
	}
	check := func(e *otaRegistrationProof) error {
		return checkEnvironmentOTARegistration(t.Context(), p, release, store, e, read, command)
	}
	if err := check(nil); err == nil {
		t.Fatal("accepted static fallback")
	}
	if err := check(&otaRegistrationProof{}); err == nil {
		t.Fatal("accepted missing proof")
	}
	if queries != 0 {
		t.Fatal("queried before PKI admission")
	}
	if err := check(&proof); err != nil {
		t.Fatal(err)
	}
	state["workload"].(map[string]any)["revoked"] = true
	if err := check(&proof); err == nil {
		t.Fatal("accepted revoked workload")
	}
	p.Resources[0].UID = "replaced"
	rebound := r.otaRegistrationProof()
	if err := check(&rebound); err == nil || queries != 2 {
		t.Fatal("used proof from another plan", err, queries)
	}
}

func TestManagedRegistrationPublicExporterOnUpgrade(t *testing.T) {
	f := newRegistrationPublicHealthFixture(t)
	deploymentplan.Map(f.pod["metadata"])["uid"] = "a1234567-0000-4000-8000-000000000001"
	r := newDeploymentCheckRuntime(t.Context(), "dev")
	r.custodyReader = &maintenanceRuntime{cfg: f.cfg, readOverride: f.read, commandOverride: func(ctx context.Context, _ []byte, args ...string) ([]byte, error) {
		if len(args) == 9 && args[5] == "app" && args[8] == accountRegistrationCRLBundlePath {
			return f.public, nil
		}
		return f.command(ctx, args...)
	}}
	f.objects["Secret/video-cloud-dev-account-manager/"+serviceRegistrationTLSSecretName] = f.listener
	target := deploymentplan.Clone(f.account)
	app := managedNamedField(environmentPKIPod(target)["containers"], "app")
	app["image"] = "example.org/account-manager@sha256:" + strings.Repeat("b", 64)
	r.preflightPlan = &deploymentplan.Plan{Inputs: deploymentplan.Inputs{Environment: "dev", Stack: "video-cloud-dev", Operation: "upgrade"}, Resources: []deploymentplan.Resource{{ID: deploymentplan.ID(target), UID: "account-uid", Desired: target, Action: "update"}}}
	current, err := r.managedRegistrationListener(t.Context(), f.store, f.now, true)
	if err != nil || f.execs != 1 {
		t.Fatal("live exporter rejected candidate app image", f.execs, err)
	}
	if err := validateRegistrationServerMaterialAt(current, lkeRegistrationServerDNS(f.cfg.Values), f.now); err != nil {
		t.Fatal(err)
	}
	managedNamedField(app["env"], "ACCOUNT_MANAGER_SERVICE_REGISTRATION_CLIENT_CRL")["value"] = "/other"
	if _, err = r.managedRegistrationListener(t.Context(), f.store, f.now, true); err == nil || f.execs != 1 {
		t.Fatal("accepted candidate exporter drift")
	}
}
