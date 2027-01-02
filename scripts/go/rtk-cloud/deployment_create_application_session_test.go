package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func applicationExpiredFixture(t *testing.T, env string) (deploymentConfig, createServiceSessionIntent, managedSessionState, managedSessionState, time.Time) {
	t.Helper()
	cfg := deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-" + env, "PKI_STATE_BACKEND": "openbao"}}
	core, err := environmentCreateBootstrapSubjects(cfg)
	if err != nil {
		t.Fatal(err)
	}
	all := append(slices.Clone(core), "service:mqtt", "service:ota", "service:shadow", "service:video-storage", "service:webrtc")
	slices.Sort(all)
	intent := createServiceSessionIntent{SessionID: "33333333-3333-4333-8333-333333333333", IssuerID: "44444444-4444-4444-8444-444444444444", RootSHA: deploymentplan.Digest(env), Subjects: all}
	now := time.Now().UTC()
	observed := managedSessionState{Session: intent.SessionID, Issuer: intent.IssuerID, Root: intent.RootSHA, Fingerprint: deploymentplan.Digest("bootstrap"), Subjects: all, Expires: now.Add(-time.Minute), Status: "active"}
	state := observed
	for _, subject := range core {
		if subject != "service:factory-enroll" {
			state.Installed = append(state.Installed, subject)
		}
	}
	slices.Reverse(state.Installed)
	return cfg, intent, observed, state, now
}

func TestApplicationSessionExactRemainder(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, intent, observed, old, now := applicationExpiredFixture(t, env)
			before := deploymentplan.Digest(old)
			for _, mode := range []string{"elapsed", "expired", "active", "duplicate", "foreign", "product-ack", "issuer", "fingerprint", "other-session", "changed-expiry", "sealed", "missing-ack", "wrong-eight"} {
				state := old
				state.Installed = slices.Clone(old.Installed)
				switch mode {
				case "expired":
					state.Status = "expired"
				case "active":
					state.Expires = now.Add(time.Hour)
				case "duplicate":
					state.Installed[0] = state.Installed[1]
				case "foreign":
					state.Installed[0] = "service:unknown"
				case "product-ack":
					state.Installed[0] = "service:ota"
				case "issuer":
					state.Issuer = "other"
				case "fingerprint":
					state.Fingerprint = deploymentplan.Digest("other")
				case "other-session":
					state.OtherActive = 1
				case "changed-expiry":
					state.Expires = now.Add(-time.Hour)
				case "sealed":
					state.Status = "sealed"
				case "missing-ack":
					state.Installed = state.Installed[:7]
				case "wrong-eight":
					state.Installed[0] = "service:factory-enroll"
				}
				pending, err := applicationSessionRemainder(cfg, intent, observed, state, now)
				if mode == "elapsed" || mode == "expired" {
					if err != nil || strings.Join(pending, ",") != "service:factory-enroll,service:mqtt,service:ota,service:shadow,service:video-storage,service:webrtc" {
						t.Fatal(mode, pending, err)
					}
				} else if err == nil {
					t.Fatal("unsafe renewal", mode)
				}
			}
			if deploymentplan.Digest(old) != before {
				t.Fatal("rewrote prior acknowledgments")
			}
		})
	}
}

func applicationRenewalFixture(t *testing.T, env string) (deploymentConfig, *applicationSessionRenewal, environmentCreateServiceCeremony, managedSessionState, time.Time) {
	t.Helper()
	cfg, intent, observed, old, now := applicationExpiredFixture(t, env)
	pending, err := applicationSessionRemainder(cfg, intent, observed, old, now)
	if err != nil {
		t.Fatal(err)
	}
	review := deploymentplan.Digest(old)
	intent.Claim = "pki-service-bootstrap-state"
	next := intent
	next.Subjects = slices.Clone(pending)
	next.SessionID = sessionRenewalUUID(deploymentplan.Digest(env), review, intent.SessionID)
	a := &applicationSessionRenewal{source: old, pending: pending, recovery: createServiceSessionRecovery{Review: review, Intent: intent, RenewedIntent: next, Renewal: true, RenewedCertPath: "/run/pki-bootstrap/renew-" + review[:12] + "/bootstrap.crt"}}
	s := environmentCreateServiceCeremony{BootstrapSessionID: next.SessionID, Root: environmentCreateRegisteredIssuer{RootFingerprint: next.RootSHA}, Intermediate: environmentCreateRegisteredIssuer{ID: next.IssuerID}}
	current := managedSessionState{Session: next.SessionID, Issuer: next.IssuerID, Root: next.RootSHA, Subjects: next.Subjects, Status: "active", Fingerprint: deploymentplan.Digest("successor"), Expires: now.Add(time.Hour)}
	return cfg, a, s, current, now
}

func TestApplicationSessionSeparateACKs(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			_, a, s, newState, now := applicationRenewalFixture(t, env)
			before := deploymentplan.Digest(a.source)
			if err := a.checkOriginal(a.source, now, false); err != nil {
				t.Fatal(err)
			}
			old := a.source
			old.Status = "expired"
			old.OtherActive = 1
			if err := a.checkPair(s, old, newState, now, false); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"complete", "expired-complete", "missing", "wrong-original", "wrong-session", "replayed-ack", "duplicate", "other-active", "another-successor", "wrong-issuer", "expanded"} {
				previous, current := old, newState
				current.Installed = slices.Clone(a.pending)
				slices.Reverse(current.Installed)
				switch mode {
				case "expired-complete":
					previous.OtherActive = 0
					current.Status = "expired"
					current.Expires = now
				case "missing":
					current.Installed = current.Installed[:5]
				case "wrong-original":
					previous.Installed = previous.Installed[:7]
				case "wrong-session":
					current.Session = previous.Session
				case "replayed-ack":
					current.Installed[0] = previous.Installed[0]
				case "duplicate":
					current.Installed[0] = current.Installed[1]
				case "other-active":
					current.OtherActive = 1
				case "another-successor":
					previous.OtherActive = 2
				case "wrong-issuer":
					current.Issuer = "other"
				case "expanded":
					current.Subjects = previous.Subjects
					current.Installed = previous.Subjects
				}
				if err := a.checkPair(s, previous, current, now, true); (err == nil) != (mode == "complete" || mode == "expired-complete") {
					t.Fatal(mode, err)
				}
			}
			if deploymentplan.Digest(a.source) != before {
				t.Fatal("changed historical session")
			}
		})
	}
}

func TestApplicationSessionOwnerRouting(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, a, s, _, _ := applicationRenewalFixture(t, env)
			deploy := func(name string, container deploymentplan.Object) deploymentplan.Definition {
				return deploymentplan.Definition{Object: deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": name}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{container}}}}}}
			}
			var apps []deploymentplan.Definition
			for _, owner := range environmentCreateApplicationOwners() {
				apps = append(apps, deploy(owner.Name, deploymentplan.Object{"name": owner.Container, "env": environmentCreateEnv(map[string]string{"PKI_BOOTSTRAP_SESSION_ID": a.source.Session})}))
			}
			if err := a.routeFactory(apps); err != nil {
				t.Fatal(err)
			}
			for _, d := range apps {
				c := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(d.Object)["containers"])[0])
				want := a.source.Session
				if c["name"] == "factoryenroll" {
					want = s.BootstrapSessionID
				}
				if mqttFoundationEnv(c, "PKI_BOOTSTRAP_SESSION_ID") != want {
					t.Fatal("wrong ACK owner", c["name"])
				}
			}
			if err := a.routeFactory(apps); err == nil {
				t.Fatal("accepted a changed factory owner")
			}
			p := environmentCreateBootstrapPlan{Environment: env, Stack: cfg.Values["CLOUD_STACK_NAME"], Domains: []environmentCreateIssuerPolicy{{Domain: "service", ServiceClientIDs: a.source.Subjects}}}
			issuer := deploymentplan.Object{"name": "certissuer", "env": mergeEnvironmentNamedFields(environmentCreateServiceIssuerEnv(cfg, p, s), environmentCreateEnv(map[string]string{"CERT_ISSUER_REGISTRY_ONLY_ENABLED": "true", "PKI_BOOTSTRAP_SESSION_ID": s.BootstrapSessionID}))}
			core := []deploymentplan.Definition{deploy("certissuer", issuer)}
			if err := a.routeCore(core); err != nil {
				t.Fatal(err)
			}
			if mqttFoundationEnv(issuer, "PKI_BOOTSTRAP_SESSION_ID") != a.source.Session || mqttFoundationEnv(issuer, "CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_SESSION_ID") != s.BootstrapSessionID || mqttFoundationEnv(issuer, "CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_SUBJECTS") != "service:mqtt,service:ota,service:shadow,service:video-storage,service:webrtc" {
				t.Fatal("issuer grants more than five product clients")
			}
			if err := closeFreshProductIssuerEnrollment(core[0].Object, p, s); err == nil {
				t.Fatal("ordinary fourteen-subject closure accepted limited authority")
			}
			if err := closeQualifiedProductIssuerEnrollment(core[0].Object, a.products(), s); err != nil {
				t.Fatal(err)
			}
			if mqttFoundationEnv(issuer, "CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_SUBJECTS") != "" {
				t.Fatal("temporary issuance still open")
			}
		})
	}
}

func applicationOriginalSessionFixture(t *testing.T, env string, a *applicationSessionRenewal) (deploymentplan.Object, environmentReleaseImage, map[string]string) {
	t.Helper()
	stack := "video-cloud-" + env
	image := environmentReleaseImage{Reference: "ghcr.io/example/api@sha256:" + strings.Repeat("a", 64)}
	r := &a.recovery
	fields := map[string]string{
		"PKI_BOOTSTRAP_KEY_PATH": "/run/pki-bootstrap/bootstrap.key", "PKI_BOOTSTRAP_CSR_PATH": "/run/pki-bootstrap/bootstrap.csr", "PKI_BOOTSTRAP_CERT_PATH": "/run/pki-bootstrap/bootstrap.crt",
		"PKI_BOOTSTRAP_SESSION_ID": r.Intent.SessionID, "PKI_BOOTSTRAP_SUBJECTS": strings.Join(r.Intent.Subjects, ","), "PKI_BOOTSTRAP_SUBJECT": "service:deployment-bootstrap",
		"PKI_BOOTSTRAP_ROOT_SHA256": r.Intent.RootSHA, "PKI_BOOTSTRAP_ISSUER_ID": r.Intent.IssuerID,
		"OPENBAO_ADDR": "https://openbao." + stack + "-secrets.svc:8200", "OPENBAO_CACERT": "/run/openbao-ca/ca.crt"}
	pod := deploymentplan.Object{
		"serviceAccountName": "pki-service-bootstrap", "restartPolicy": "Never",
		"containers":     []any{deploymentplan.Object{"name": "bootstrap", "image": image.Reference, "command": []any{"/app/serviceidentity-bootstrap"}, "args": []any{"bootstrap"}, "env": environmentCreateEnv(fields), "volumeMounts": []any{deploymentplan.Object{"name": "openbao-ca", "mountPath": "/run/openbao-ca", "readOnly": true}, deploymentplan.Object{"name": "bootstrap-state", "mountPath": "/run/pki-bootstrap"}}}},
		"initContainers": []any{deploymentplan.Object{"name": "permissions", "image": image.Reference, "volumeMounts": []any{deploymentplan.Object{"name": "bootstrap-state", "mountPath": "/run/pki-bootstrap"}}}},
		"volumes":        []any{deploymentplan.Object{"name": "openbao-ca", "configMap": deploymentplan.Object{"name": "pki-openbao-transport-ca"}}, deploymentplan.Object{"name": "bootstrap-state", "persistentVolumeClaim": deploymentplan.Object{"claimName": r.Intent.Claim}}}}
	obj := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"name": "original", "namespace": stack + "-video-cloud", "labels": deploymentplan.Object{"rtk.realtek.com/stack": stack, "app.kubernetes.io/managed-by": "rtk-cloud"}}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": pod}}}
	return obj, image, fields
}

func applicationSessionDefinitionFixture(t *testing.T, env string, a *applicationSessionRenewal) deploymentplan.Definition {
	t.Helper()
	obj, image, fields := applicationOriginalSessionFixture(t, env, a)
	r, stack, pod := &a.recovery, "video-cloud-"+env, environmentPKIPod(obj)
	before := deploymentplan.Digest(obj)
	d, err := applicationSessionJob(obj, deploymentplan.Digest(env), stack, image, r)
	if err != nil {
		t.Fatal(err)
	}
	c := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(d.Object)["containers"])[0])
	for _, name := range []string{"PKI_BOOTSTRAP_KEY_PATH", "PKI_BOOTSTRAP_CSR_PATH", "PKI_BOOTSTRAP_ISSUER_ID", "PKI_BOOTSTRAP_ROOT_SHA256"} {
		if mqttFoundationEnv(c, name) != fields[name] {
			t.Fatal("changed bootstrap identity", name)
		}
	}
	if deploymentplan.Digest(obj) != before || mqttFoundationEnv(c, "PKI_BOOTSTRAP_SESSION_ID") == r.Intent.SessionID || mqttFoundationEnv(c, "PKI_BOOTSTRAP_SUBJECTS") != strings.Join(a.pending, ",") || mqttFoundationEnv(c, "PKI_BOOTSTRAP_CERT_PATH") != r.RenewedCertPath {
		t.Fatal("unexpected renewal Job")
	}
	again, err := applicationSessionJob(obj, deploymentplan.Digest(env), stack, image, r)
	if err != nil || deploymentplan.Digest(d) != deploymentplan.Digest(again) {
		t.Fatal("replacement renewal", err)
	}
	pod["serviceAccountName"] = "another"
	if _, err := applicationSessionJob(obj, deploymentplan.Digest(env), stack, image, r); err == nil {
		t.Fatal("accepted another service account")
	}
	return d
}

// Exercise the real staged journal writer and its Job acceptance/readback.
// A lost reply after acceptance must never create another signing Job.
func TestApplicationSession168JobReplay(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		for _, lost := range []bool{false, true} {
			t.Run(env+map[bool]string{true: "-lost-reply", false: "-success"}[lost], func(t *testing.T) {
				e, app, b, apply := applicationResumeFixture(t, env)
				cfg, a, _, _, _ := applicationRenewalFixture(t, env)
				def := applicationSessionDefinitionFixture(t, env, a)
				stage := a.stage()
				input := deploymentplan.Inputs{Environment: env, Stack: e.Journal.Stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest(cfg), ReleaseSHA256: deploymentplan.Digest("release"), BindingsSHA256: environmentCreateStageBindingsSHA(stage, []deploymentplan.Definition{def})}
				job, err := deploymentplan.Compile(input, []deploymentplan.Definition{def}, nil)
				if err != nil {
					t.Fatal(err)
				}
				r := &a.recovery
				r.Candidate = job
				app.renewal = a
				starts := 0
				interrupted := errors.New("lost receipt transport")
				app.execute = func(ctx context.Context, name string, p *deploymentplan.Plan) error {
					starts++
					if p.SHA256() != job.SHA256() || name != stage || len(p.Resources) != 1 || p.Resources[0].Action != "create" {
						t.Fatal("unexpected mutation", name)
					}
					if err := apply(ctx, name, p); err != nil {
						return err
					}
					if lost {
						return interrupted
					}
					return nil
				}
				runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, applicationResume: app, ServiceSessionRecovery: r}
				scoped := func() environmentCreateBootstrapApply {
					return a.sessionStages(runtime, func(context.Context, string, []deploymentplan.Definition) error {
						t.Fatal("unexpected generic mutation")
						return nil
					})
				}
				writer := scoped()
				defs := []deploymentplan.Definition{{Phase: job.Resources[0].Phase, Object: deploymentplan.Clone(job.Resources[0].Desired)}}
				if err := writer(t.Context(), "service-session", defs); err == nil {
					t.Fatal("allowed a fresh bootstrap")
				}
				if err := scoped()(t.Context(), stage, nil); err == nil || starts != 0 {
					t.Fatal("authorized missing recipe")
				}
				send := func() error { return writer(t.Context(), stage, defs) }
				if err := send(); lost && !errors.Is(err, interrupted) || !lost && err != nil {
					t.Fatal(err)
				}
				if err := send(); err == nil {
					t.Fatal("allowed second Job in process")
				}
				if err := scoped()(t.Context(), stage, defs); err == nil {
					t.Fatal("replayed accepted Job")
				}
				if err := app.apply(t.Context(), e, apply, send); err == nil {
					t.Fatal("old proof survived journal progress")
				}
				var journal environmentCreateJournal
				if err := readExecutionJSON(e.JournalPath, &journal); err != nil || len(journal.Entries) != 169 || deploymentplan.Digest(journal.Entries[:168]) != app.prefixSHA || starts != 1 || len(b.writes) != 1 || b.writes[job.Resources[0].ID] != 1 {
					t.Fatal("original receipts changed or repeated mutation", starts, b.writes, err)
				}
				if got, _, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+stage); err != nil || got.SHA256() != job.SHA256() {
					t.Fatal("accepted receipt unavailable", err)
				}
			})
		}
	}
}

func TestApplicationSessionRegistryReadback(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, a, s, current, _ := applicationRenewalFixture(t, env)
			e, app, backend, _ := applicationResumeFixture(t, env)
			app.renewal = a
			original := a.source
			original.Status = "expired"
			original.OtherActive = 1
			runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, Backend: environmentKubernetesBackend{Store: e.Store, KubeconfigContent: []byte("isolated fixture")}, applicationResume: app}
			s.CredentialUIDs = map[string]string{e.Journal.Stack + "-video-cloud": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
			s.CleanupBinding = environmentBootstrapCleanupBinding{SessionID: s.BootstrapSessionID, Environment: env}
			observation := createServiceSessionObserved{Cleanup: s.CleanupBinding, UIDs: s.CredentialUIDs, Session: mustProviderRecoveryJSON(current)}
			path := "deployment/create/" + e.Journal.PlanSHA256 + "/bootstrap/service/session-renewal/" + a.recovery.Review + "/observed.json"
			if err := e.Store.write(path, mustProviderRecoveryJSON(observation), false); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"before", "complete", "extra-session", "moved-expiry", "changed-key", "prior-ack-lost", "partial"} {
				old, state := original, current
				if mode != "before" {
					state.Installed = slices.Clone(a.pending)
				}
				switch mode {
				case "extra-session":
					state.OtherActive = 1
				case "moved-expiry":
					state.Expires = state.Expires.Add(time.Minute)
				case "changed-key":
					state.Fingerprint = deploymentplan.Digest("replacement")
				case "prior-ack-lost":
					old.Installed = old.Installed[1:]
				case "partial":
					state.Installed = state.Installed[1:]
				}
				calls := deploymentRuntimeTestKubectl(t, "case \"$*\" in\n"+
					" *'PGOPTIONS=-c default_transaction_read_only=on'*'registry-read SELECT '*\"environment='"+env+"' AND session_id='"+old.Session+"'\"*) printf '%s' '"+string(mustProviderRecoveryJSON(old))+"' ;;\n"+
					" *'PGOPTIONS=-c default_transaction_read_only=on'*'registry-read SELECT '*\"environment='"+env+"' AND session_id='"+state.Session+"'\"*) printf '%s' '"+string(mustProviderRecoveryJSON(state))+"' ;;\n *) exit 99 ;;\nesac\n")
				err := a.verifyPair(t.Context(), cfg, runtime, s, mode != "before")
				if (err == nil) != (mode == "before" || mode == "complete") || deploymentRuntimeCallCount(t, calls) != 2 {
					t.Fatal(mode, err)
				}
			}
			if len(backend.writes) != 0 || len(e.Journal.Entries) != 168 || app.check(t.Context(), e) != nil {
				t.Fatal("readback mutated original owners")
			}
		})
	}
}

// Rehearse the boundary between the frozen parent journal, the original
// credential owners and the successor. All external reads use fixture data.
func TestApplicationSessionNativeHandoff(t *testing.T) {
	for _, tc := range []struct {
		env          string
		retry, twice bool
	}{{"dev", false, false}, {"staging", false, false}, {"dev", true, false}, {"staging", true, false}, {"dev", true, true}, {"staging", true, true}} {
		env, retry := tc.env, tc.retry
		name := env + map[bool]string{false: "-fresh", true: "-171"}[retry]
		if tc.twice {
			name = env + "-180"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			cfg, a, _, current, _ := applicationRenewalFixture(t, env)
			var admissionPlan environmentCreateBootstrapPlan
			if tc.twice {
				_, admissionPlan, _, _ = createServiceRecipeFixture(t, env)
				cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "identities", "30s"
			}
			e, app, b, apply := applicationResumeFixture(t, env)
			service, core, rows, now, ca, signer := managedSessionClientFixtureWithCA(t)
			if !validateManagedSessionClients(rows, service, core, now) || len(rows) != 11 {
				t.Fatal("missing original clients")
			}
			parent, stack := e.Journal.PlanSHA256, e.Journal.Stack
			ns := stack + "-video-cloud"
			intent := a.recovery.Intent
			intent.Namespaces = []string{ns, stack + "-account-manager", stack + "-secrets"}
			intent.IssuerID = service.Intermediate.ID
			intent.RootSHA = environmentPreflightBytesSHA256(ca.Raw)
			service.Intermediate.Status = "active"
			service.Intermediate.Environment = env
			service.Intermediate.Kind = "intermediate"
			service.Intermediate.Domain = "service"
			service.Intermediate.RootFingerprint = intent.RootSHA
			service.Intermediate.ChainPEM = service.Intermediate.Certificate
			service.Intermediate.BundleVersion = environmentPreflightBytesSHA256([]byte(service.Intermediate.ChainPEM))
			service.Root = service.Intermediate
			service.Root.Kind = "root"
			service.Root.ID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
			service.BootstrapSessionID = intent.SessionID
			service.BootstrapCredentialNamespaces = intent.Namespaces
			service.BootstrapCredentialNamespace = ns
			service.BootstrapCredentialSecret = "service-bootstrap-" + intent.SessionID
			service.BootstrapClaim = intent.Claim
			service.CustodyReader = "pki-bootstrap-custody-" + parent[:12]
			a.recovery.Intent = intent
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			subject := pkix.Name{CommonName: "service:deployment-bootstrap"}
			encode := func(kind string, der []byte, err error) string {
				if err != nil {
					t.Fatal(err)
				}
				return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
			}
			der, err := x509.MarshalECPrivateKey(key)
			keyPEM := encode("EC PRIVATE KEY", der, err)
			der, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: subject}, key)
			csrPEM := encode("CERTIFICATE REQUEST", der, err)
			leaf := func(state *managedSessionState, serial int64) string {
				state.Root, state.Issuer = intent.RootSHA, intent.IssuerID
				state.Expires = state.Expires.Truncate(time.Second)
				der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: subject, NotBefore: now.Add(-time.Hour), NotAfter: state.Expires, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, ca, &key.PublicKey, signer)
				state.Fingerprint = environmentPreflightBytesSHA256(der)
				return encode("CERTIFICATE", der, err) + service.Root.Certificate
			}
			oldPEM := leaf(&a.source, 101)
			newPEM := leaf(&current, 102)
			material := map[string]string{"/run/pki-bootstrap/bootstrap.key": keyPEM, "/run/pki-bootstrap/bootstrap.csr": csrPEM, "/run/pki-bootstrap/bootstrap.crt": oldPEM}
			obj, image, _ := applicationOriginalSessionFixture(t, env, a)
			deploymentplan.Map(obj["spec"])["backoffLimit"] = 0
			p := environmentCreateBootstrapPlan{Environment: env, Stack: stack, Image: image.Reference, Domains: []environmentCreateIssuerPolicy{{Domain: "service", ServiceClientIDs: intent.Subjects}}}
			plan := environmentCreatePlan{Environment: env, Stack: stack, Bootstrap: p, Release: environmentRelease{Images: map[string]environmentReleaseImage{"LKE_VIDEO_CLOUD_IMAGE": image}}}
			runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: parent, applicationResume: app, Backend: environmentKubernetesBackend{Store: e.Store, KubeconfigContent: []byte("clusters:\n- cluster:\n    certificate-authority-data: " + base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t)) + "\n")}}
			fixture := filepath.Join(t.TempDir(), "fixture.json")
			t.Setenv("RTK_HANDOFF_DATA", fixture)
			deploymentRuntimeTestKubectl(t, applicationSessionKubectlFixture)
			original := a.source
			var factory, product managedSessionState
			syncFixture := func() {
				data := map[string]any{"objects": b.objects, "old": original, "factory": factory, "product": product, "current": current, "clients": rows, "material": material, "policy": environmentCreateOpenBaoIssuerPolicies{Environment: env, IssuerID: intent.IssuerID, ServiceClientSignerPolicy: "test-only"}}
				if err := os.WriteFile(fixture, mustProviderRecoveryJSON(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			compile := func(name string, defs []deploymentplan.Definition) *deploymentplan.Plan {
				in := deploymentplan.Inputs{Environment: env, Stack: stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest(cfg), ReleaseSHA256: deploymentplan.Digest(plan.Release), BindingsSHA256: environmentCreateStageBindingsSHA(name, defs)}
				var live []deploymentplan.Object
				for _, d := range defs {
					if o := b.objects[deploymentplan.ID(d.Object)]; o != nil {
						live = append(live, o)
					}
				}
				child, err := deploymentplan.Compile(in, defs, live)
				if err != nil {
					t.Fatal(name, err)
				}
				return child
			}
			stage := func(ctx context.Context, name string, defs []deploymentplan.Definition) error {
				if err := apply(ctx, name, compile(name, defs)); err != nil {
					t.Fatal(name, err)
				}
				syncFixture()
				return nil
			}
			e.Journal.Entries = nil
			if err := e.save(); err != nil {
				t.Fatal(err)
			}
			claim := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"namespace": ns, "name": intent.Claim}, "spec": deploymentplan.Object{"accessModes": []any{"ReadWriteOnce"}, "resources": deploymentplan.Object{"requests": deploymentplan.Object{"storage": "1Gi"}}}}
			stage(ctx, "service-session", []deploymentplan.Definition{{Phase: "bootstrap", Object: obj}, {Phase: "bootstrap", Object: claim}, {Phase: "bootstrap", Object: deploymentplan.Object{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": deploymentplan.Object{"namespace": ns, "name": "pki-service-bootstrap"}}}})
			pvc := b.objects[deploymentplan.ID(claim)]
			deploymentplan.Map(pvc["spec"])["volumeName"] = "pv-original"
			pvc["status"] = deploymentplan.Object{"phase": "Bound"}
			stage(ctx, "service-custody-reader", []deploymentplan.Definition{renderEnvironmentCreateCustodyReader(cfg, p, service)})
			var credentials []deploymentplan.Definition
			for _, n := range intent.Namespaces {
				d := environmentCreateSecret(n, service.BootstrapCredentialSecret, map[string]string{"tls.crt": oldPEM, "tls.key": keyPEM, "ca.crt": service.Root.Certificate})
				d.Object["immutable"] = true
				credentials = append(credentials, d)
			}
			stage(ctx, "service-credential-secrets", credentials)
			uids := map[string]string{}
			for _, n := range intent.Namespaces {
				id := "Secret/" + n + "/" + service.BootstrapCredentialSecret
				uids[n] = deploymentplan.String(deploymentplan.Map(b.objects[id]["metadata"])["uid"])
			}
			base := "deployment/create/" + parent + "/bootstrap/service/"
			t.Setenv("RTK_RWO_DIR", filepath.Join(e.Store.Root, base, "session-renewal"))
			obs := createServiceSessionObserved{UIDs: uids, Session: mustProviderRecoveryJSON(original)}
			for name, body := range map[string][]byte{base + "session-intent.json": mustProviderRecoveryJSON(intent), base + "session-observed.json": mustProviderRecoveryJSON(obs), "openbao/root-token": []byte("synthetic-test-only")} {
				if err := e.Store.write(name, body, false); err != nil {
					t.Fatal(err)
				}
			}
			runtime.OpenBao.RootTokenPath = filepath.Join(e.Store.Root, "openbao/root-token")
			if tc.twice {
				seedApplicationACKCustody(t, cfg, admissionPlan, &runtime, service.Root.Certificate)
			}
			seedApplicationResumeJournal(t, e)
			app.prefixSHA = deploymentplan.Digest(e.Journal.Entries)
			app.renewal, app.clients = a, deploymentplan.Digest(rows)
			originalWrites := deploymentplan.Digest(b.writes)
			if err := a.prepare(ctx, cfg, &plan, runtime, service, app.clients, io.Discard); err != nil {
				t.Fatal(err)
			}
			if deploymentplan.Digest(b.writes) != originalWrites || len(e.Journal.Entries) != 168 {
				t.Fatal("qualification wrote resources")
			}
			if retry {
				old := &a.recovery
				prior := runtime
				prior.ServiceSessionRecovery = old
				old.Candidate = compile(a.stage(), []deploymentplan.Definition{a.original})
				b.failure = "after-write-bootstrap"
				if _, err := executeOriginalKeySessionRenewal(ctx, cfg, e.Store, prior, service, func(ctx context.Context, name string, _ []deploymentplan.Definition) error {
					return apply(ctx, name, old.Candidate)
				}); err == nil || !b.failed {
					t.Fatal("expected readiness failure", err)
				}
				id := old.Candidate.Resources[0].ID
				obj := b.objects[id]
				obj["status"] = applicationDeadlineStatus()
				if len(e.Journal.Entries) != 171 || e.Journal.Entries[170].State != "pending" {
					t.Fatal("missing pending child")
				}
				if cp, err := inspectCreateRecoveryCheckpoint(cfg, e.Store); err != nil || cp.Profile != applicationResumeProfile {
					t.Fatal("pending checkpoint", err, cp.Profile)
				}
				a = &applicationSessionRenewal{source: a.source, pending: a.pending}
				app.renewal = a
				app.count = 171
				originalWrites = deploymentplan.Digest(b.writes)
				app.prefixSHA = deploymentplan.Digest(e.Journal.Entries)
				syncFixture()
				if err := a.prepare(ctx, cfg, &plan, runtime, service, app.clients, io.Discard); err != nil {
					t.Fatal("171 admission", err)
				}
				if a.failed == nil || a.failed.Plan != old.Candidate.SHA256() || a.recovery.RenewedIntent.SessionID != old.RenewedIntent.SessionID || deploymentplan.ID(a.definition.Object) == id {
					t.Fatal("invalid retry lineage")
				}
				for _, fault := range []string{"session", "dir", "changed-node", "timeout", "other-holder", "wrong-uid", "role", "unbound", "not-rwo", "cordoned", "foreign-reader", "not-ready", "taint", "node-uid"} {
					t.Setenv("RTK_RWO_FAULT", fault)
					if err := a.recheckPlacement(ctx, cfg, runtime); err == nil {
						t.Fatalf("accepted %s", fault)
					}
				}
				t.Setenv("RTK_RWO_FAULT", "")
			}
			keep := 168
			if retry {
				keep = 170
			}
			prefix := deploymentplan.Digest(e.Journal.Entries[:keep])
			r := &a.recovery
			r.Candidate = compile(a.stage(), []deploymentplan.Definition{a.definition})
			if environmentPKIPod(r.Candidate.Resources[0].Desired)["affinity"] == nil {
				t.Fatal("unpinned candidate")
			}
			app.proof = deploymentplan.Digest(r.Candidate)
			starts := 0
			app.execute = func(ctx context.Context, name string, child *deploymentplan.Plan) error {
				if name != a.stage() || starts != 0 {
					t.Fatal("unexpected signing operation", name)
				}
				guard, ok := ctx.Value(publicationWriteGuardKey{}).(publicationWriteGuard)
				if !ok {
					t.Fatal("missing Lease guard")
				}
				if err := guard(ctx, "create", child.Resources[0].Desired); err != nil {
					return err
				}
				starts++
				if err := apply(ctx, name, child); err != nil {
					return err
				}
				current.Session = r.RenewedIntent.SessionID
				original.Status, original.OtherActive = "expired", 1
				if a.expiredProduct != nil {
					product.Status, product.OtherActive = "expired", 1
				}
				if a.prior != nil {
					factory.Status, factory.OtherActive = "expired", 1
				}
				material[r.RenewedCertPath] = newPEM
				syncFixture()
				return nil
			}
			var next environmentCreateServiceCeremony
			activate := func() error {
				var err error
				next, err = a.activate(ctx, cfg, p, runtime, stage)
				return err
			}
			if err := app.apply(ctx, e, apply, activate); err == nil || starts != 0 {
				t.Fatal("missing authorization accepted")
			}
			for _, drift := range []string{"lost ACK", "client", "CSR"} {
				a.authorized = app.proof
				switch drift {
				case "lost ACK":
					original.Installed = original.Installed[1:]
				case "client":
					rows[0].Request += "-changed"
				case "CSR":
					material["/run/pki-bootstrap/bootstrap.csr"] = "invalid"
				}
				syncFixture()
				if err := app.apply(ctx, e, apply, activate); err == nil || starts != 0 || a.authorized != "" || len(e.Journal.Entries) != app.count || deploymentplan.Digest(b.writes) != originalWrites {
					t.Fatal("drift accepted", drift, err)
				}
				original = a.source
				rows[0].Request = strings.TrimSuffix(rows[0].Request, "-changed")
				material["/run/pki-bootstrap/bootstrap.csr"] = csrPEM
			}
			syncFixture()
			a.authorized = app.proof
			if err := app.apply(ctx, e, apply, activate); err != nil {
				t.Fatal(err)
			}
			if err := app.apply(ctx, e, apply, activate); err == nil || starts != 1 {
				t.Fatal("renewal replay")
			}
			if retry {
				current.Installed = []string{factoryACKSubject}
				syncFixture()
				if applicationRecoveryCheckpoint(e.Journal) {
					t.Fatal("owners without the routing proof admitted")
				}
				if len(e.Journal.Entries) != 178 {
					t.Fatalf("unexpected application handoff: %d", len(e.Journal.Entries))
				}
				recordStage := func(name string) {
					if name == "managed-complete-issuer" {
						envMap, ctrl, _ := cleanupDiagnosticFixture(t, env)
						managedNamedField(environmentPKIPod(ctrl)["containers"], "pki-controller")["image"] = "ghcr.io/example/provider@sha256:" + strings.Repeat("a", 64)
						defs, err := applyEnvironmentBootstrapCleanup(envMap, ctrl, next.CleanupBinding)
						if err != nil {
							t.Fatal(err)
						}
						defs = append(defs, deploymentplan.Definition{Object: ctrl, Phase: "workload"})
						for _, service := range []string{"account-manager", "certissuer"} {
							dep := deploymentplan.Clone(ctrl)
							meta := deploymentplan.Map(dep["metadata"])
							meta["name"] = service
							if service == "account-manager" {
								meta["namespace"] = stack + "-account-manager"
							}
							defs = append(defs, deploymentplan.Definition{Object: dep, Phase: "workload"})
						}
						// The accepted core already owns the shared custody dependencies.
						defs, err = projectEnvironmentCreateCustodyStage(withEnvironmentCreateBootstrapRuntime(ctx, runtime), cfg, e.Store, &plan, e, defs, nil)
						if err != nil {
							t.Fatal("seed projected core", err)
						}
						if err = stage(ctx, name, defs); err != nil {
							t.Fatal(err)
						}
						return
					}
					d := deploymentplan.Definition{Phase: "configuration", Object: deploymentplan.Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": deploymentplan.Object{"namespace": ns, "name": "fixture-" + deploymentplan.Digest(name)[:12]}, "data": deploymentplan.Object{"stage": name}}}
					if err := stage(ctx, name, []deploymentplan.Definition{d}); err != nil {
						t.Fatal(err)
					}
				}
				recordStage("native-app-routing-profile")
				k := "native-app-routing-profile-proof"
				data := mustProviderRecoveryJSON(map[string]string{"id": k})
				if e.BeginEntry(k, "bootstrap", data, time.Now()) != nil || e.RecordReceipt(k, data) != nil || e.CompleteEntry(k, time.Now()) != nil {
					t.Fatal("routing fixture")
				}
				review := applicationRoutingReview(e.Journal)
				if review != r.Review {
					t.Fatal("180 receipt sequence did not select original renewal")
				}
				priorService := service
				priorService.CleanupBinding.NamespaceUID = next.CleanupBinding.NamespaceUID
				priorService.CleanupBinding.KubernetesCA = next.CleanupBinding.KubernetesCA
				resumed := &createApplicationResume{routed: true, count: 180, prefixSHA: deploymentplan.Digest(e.Journal.Entries), clients: app.clients}
				before := deploymentplan.Digest(b.writes)
				restore := func() (environmentCreateServiceCeremony, error) {
					return resumed.restoreApplicationCredentials(ctx, cfg, runtime, priorService, review, intent.Subjects, jsonRawObject(e.Journal.Entries[170].Receipt))
				}
				restored, err := restore()
				if err != nil || restored.BootstrapSessionID != next.BootstrapSessionID || resumed.renewal.recovery.OriginalKeySHA != r.OriginalKeySHA || resumed.renewal.recovery.OriginalCSRSHA != r.OriginalCSRSHA {
					t.Fatal("read back original credential and nine ACKs", err)
				}
				material[r.RenewedCertPath] = oldPEM
				syncFixture()
				if _, err := restore(); err == nil {
					t.Fatal("substituted certificate accepted")
				}
				material[r.RenewedCertPath] = newPEM
				syncFixture()
				if starts != 1 || before != deploymentplan.Digest(b.writes) || resumed.check(ctx, e) != nil {
					t.Fatal("replayed signing or configuration")
				}
				if tc.twice {
					// Model the same custody at a later checkpoint, without sleeps.
					original.OtherActive = 0
					current.Expires = now.Add(-30 * time.Second)
					material[r.RenewedCertPath] = leaf(&current, 102)
					for _, n := range intent.Namespaces {
						obj := b.objects["Secret/"+n+"/"+next.BootstrapCredentialSecret]
						if fields := deploymentplan.Map(obj["stringData"]); fields != nil {
							fields["tls.crt"] = material[r.RenewedCertPath]
						} else if fields := deploymentplan.Map(obj["data"]); fields != nil {
							fields["tls.crt"] = base64.StdEncoding.EncodeToString([]byte(material[r.RenewedCertPath]))
						} else {
							t.Fatal("missing test Secret data", n)
						}

					}
					path := filepath.Join(e.Store.Root, base, "session-renewal", review, "observed.json")
					var recorded createServiceSessionObserved
					if err := readExecutionJSON(path, &recorded); err != nil {
						t.Fatal(err)
					}
					factory = current
					current.Installed = nil
					recorded.Session = mustProviderRecoveryJSON(current)
					if err := os.WriteFile(path, mustProviderRecoveryJSON(recorded), 0600); err != nil {
						t.Fatal(err)
					}
					current = factory
					syncFixture()
					if _, err := restore(); err != nil {
						t.Fatal("expired Factory credential", err)
					}
					previous := r
					app, a = resumed, resumed.renewal
					app.execute = runtime.applicationResume.execute
					runtime.applicationResume = app
					r = &a.recovery
					if err := a.prepare(ctx, cfg, &plan, runtime, priorService, app.clients, io.Discard); err != nil {
						t.Fatal("180 admission", err)
					}
					want := []string{"service:mqtt", "service:ota", "service:shadow", "service:video-storage", "service:webrtc"}
					if a.prior == nil || !slices.Equal(a.pending, want) || !slices.Equal(r.RenewedIntent.Subjects, want) || r.Review == review || r.OriginalKeySHA != previous.OriginalKeySHA || r.OriginalCSRSHA != previous.OriginalCSRSHA || r.RenewedIntent.SessionID == factory.Session || r.RenewedCertPath == previous.RenewedCertPath || before != deploymentplan.Digest(b.writes) {
						t.Fatal("product renewal lineage")
					}
					plan.ConfigurationSHA256 = deploymentplan.Digest(cfg)
					admissionPlan.Image = image.Reference
					for i := range admissionPlan.Domains {
						if admissionPlan.Domains[i].Domain == "service" {
							admissionPlan.Domains[i].ServiceClientIDs = slices.Clone(intent.Subjects)
						}
					}
					plan.Bootstrap = admissionPlan
					app.publicCRLReview = deploymentplan.Digest("public-crls")
					app.routingSHA = deploymentplan.Digest("routing")
					app.crls = &applicationCRLs{digests: map[string]string{"service": deploymentplan.Digest("crl")}}
					admit := func(proof string) error {
						return app.planOwners(ctx, cfg, &plan, runtime, nil, func(context.Context, string) ([]deploymentplan.Object, error) { return nil, nil }, proof)
					}
					if err := admit(""); err != nil {
						t.Fatal("product admission", err)
					}
					proof := app.proof
					if a.authorized != "" || r.Candidate == nil || len(e.Journal.Entries) != 180 || deploymentplan.Digest(b.writes) != before {
						t.Fatal("admission mutated checkpoint")
					}
					if err := admit(deploymentplan.Digest("old GO")); err == nil {
						t.Fatal("stale proof accepted")
					}
					if err := admit(proof); err != nil {
						t.Fatal("proof readback", err)
					}
					container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(r.Candidate.Resources[0].Desired)["containers"])[0])
					if mqttFoundationEnv(container, "PKI_BOOTSTRAP_SUBJECTS") != strings.Join(want, ",") {
						t.Fatal("overbroad signing job")
					}
					current = managedSessionState{Session: r.RenewedIntent.SessionID, Subjects: a.pending, Status: "active", Expires: now.Add(time.Hour)}
					newPEM = leaf(&current, 103)
					starts = 0
					for _, fault := range []string{"lost-factory", "session", "dir", "key", "csr", "lost-original"} {
						t.Setenv("RTK_RWO_FAULT", fault)
						switch fault {
						case "lost-factory":
							factory.Installed = nil
						case "key":
							material["/run/pki-bootstrap/bootstrap.key"] = "changed"
						case "csr":
							material["/run/pki-bootstrap/bootstrap.csr"] = "changed"
						case "lost-original":
							original.Installed = nil
						}
						syncFixture()
						a.authorized = app.proof
						if err := app.apply(ctx, e, apply, activate); err == nil || starts != 0 || a.authorized != "" || len(e.Journal.Entries) != 180 || before != deploymentplan.Digest(b.writes) {
							t.Fatal("accepted drift", fault, err)
						}
						original.Installed = a.source.Installed
						factory = a.prior.State
						material["/run/pki-bootstrap/bootstrap.key"] = keyPEM
						material["/run/pki-bootstrap/bootstrap.csr"] = csrPEM
					}
					t.Setenv("RTK_RWO_FAULT", "")
					syncFixture()
					a.authorized = app.proof
					if err := app.apply(ctx, e, apply, activate); err != nil {
						t.Fatal("product activation", err)
					}
					if err := app.apply(ctx, e, apply, activate); err == nil || starts != 1 {
						t.Fatal("repeated product authorization")
					}
					keep, prefix = 180, app.prefixSHA
					// Cross the actual second activation with a new recovery object. Only
					// downstream publication receipts are synthetic. The three Secrets,
					// accepted reader and native session rows come from the handoff above.
					l := &createNormalTailProductLifecycle{ParentSHA256: parent, OwnerSHA256: deploymentplan.Digest(e.owner), Root: service.Root, Bootstrap: p}
					for _, subject := range want {
						l.Outputs = append(l.Outputs, environmentCreateProductIdentity{Subject: subject})
					}
					seedApplicationProductStages(t, e, productIdentityScope(l), recordStage)
					resumed = &createApplicationResume{routed: true, products: completedApplicationProducts(e.Journal), count: 217, prefixSHA: deploymentplan.Digest(e.Journal.Entries), clients: app.clients}
					if resumed.products == nil {
						t.Fatal("product checkpoint did not recognize original session grants")
					}
					nativeWrites := deploymentplan.Digest(b.writes)
					snapshot := deploymentplan.Digest(e.Journal)
					syncFixture()
					inherited, err := restore()
					if err != nil {
						t.Fatal("217 restore", err)
					}
					if deploymentplan.Digest(inherited) != deploymentplan.Digest(next) || resumed.renewal.recovery.Candidate != nil || resumed.renewal.recovery.OriginalKeySHA != r.OriginalKeySHA || resumed.renewal.recovery.OriginalCSRSHA != r.OriginalCSRSHA || !slices.Equal(resumed.renewal.pending, want) {
						t.Fatal("lost original product credential")
					}
					if _, err := bindApplicationProductReader(e, inherited, resumed.renewal); err != nil {
						t.Fatal("217 reader", err)
					}
					if starts != 1 || nativeWrites != deploymentplan.Digest(b.writes) || snapshot != deploymentplan.Digest(e.Journal) {
						t.Fatal("217 replayed signing or configuration")
					}
					// Expire the product authorization in the isolated registry while
					// retaining all nine ACKs and the previously accepted reader.
					original.OtherActive, factory.OtherActive = 0, 0
					current.Expires = now.Add(-time.Second)
					material[r.RenewedCertPath] = leaf(&current, 103)
					for _, n := range intent.Namespaces {
						obj := b.objects["Secret/"+n+"/"+next.BootstrapCredentialSecret]
						if fields := deploymentplan.Map(obj["stringData"]); fields != nil {
							fields["tls.crt"] = material[r.RenewedCertPath]
						} else {
							deploymentplan.Map(obj["data"])["tls.crt"] = base64.StdEncoding.EncodeToString([]byte(material[r.RenewedCertPath]))
						}
					}
					path = filepath.Join(e.Store.Root, base, "session-renewal", r.Review, "observed.json")
					if err = readExecutionJSON(path, &recorded); err != nil {
						t.Fatal(err)
					}
					recorded.Session = mustProviderRecoveryJSON(current)
					if err = os.WriteFile(path, mustProviderRecoveryJSON(recorded), 0600); err != nil {
						t.Fatal(err)
					}
					product = current
					syncFixture()
					if _, err = restore(); err != nil || resumed.renewal.expiredProduct == nil {
						t.Fatal("217 elapsed", err)
					}
					if deploymentplan.Digest(b.writes) != nativeWrites || deploymentplan.Digest(e.Journal) != snapshot {
						t.Fatal("recovery wrote during inspection")
					}
					app, a = resumed, resumed.renewal
					app.execute = runtime.applicationResume.execute
					runtime.applicationResume = app
					r = &a.recovery
					for i, subject := range want {
						key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
						if err != nil {
							t.Fatal(err)
						}
						name := pkix.Name{CommonName: subject}
						request, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: name}, key)
						csr := encode("CERTIFICATE REQUEST", request, err)
						body, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(int64(120 + i)), Subject: name, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, ca, &key.PublicKey, signer)
						rows = append(rows, managedSessionClient{Subject: subject, Caller: "service:deployment-bootstrap", Request: subject, Issuer: intent.IssuerID, Status: "succeeded", CSR: csr, Certificate: encode("CERTIFICATE", body, err), Fingerprint: environmentPreflightBytesSHA256(body)})
					}
					app.allClients = deploymentplan.Digest(rows)
					syncFixture()
					if err = a.prepare(ctx, cfg, &plan, runtime, priorService, app.allClients, io.Discard); err != nil {
						t.Fatal("217 prepare", err)
					}
					if err = a.qualify(ctx, cfg, &plan, runtime, nil); err != nil {
						t.Fatal("217 qualify", err)
					}
					if !slices.Equal(r.RenewedIntent.Subjects, want) || r.OriginalKeySHA != previous.OriginalKeySHA || r.OriginalCSRSHA != previous.OriginalCSRSHA || len(r.StaleSeeds) != 2 || r.RenewedIntent.SessionID == product.Session {
						t.Fatal("wrong ACK successor")
					}
					keep, prefix = 217, app.prefixSHA
					current = managedSessionState{Session: r.RenewedIntent.SessionID, Subjects: slices.Clone(want), Status: "active", Expires: now.Add(time.Hour)}
					newPEM = leaf(&current, 104)
					starts = 0
					app.proof = deploymentplan.Digest(r.Candidate)
					a.authorized = app.proof
					product.Installed = []string{want[0]}
					syncFixture()
					if err = activate(); err == nil || starts != 0 || a.authorized != "" || nativeWrites != deploymentplan.Digest(b.writes) {
						t.Fatal("competing product installation", err)
					}
					product.Installed = nil
					syncFixture()
					runtime.ServiceCeremony = &inherited
					installed := &environmentProductIdentitySession{Schema: productIdentitySessionSchema, ParentSHA256: parent, OwnerSHA256: l.OwnerSHA256, PlanSHA256: productIdentityScope(l), Ceremony: inherited}
					for _, row := range rows[len(rows)-5:] {
						installed.Outputs = append(installed.Outputs, environmentProductIdentityReceipt{Subject: row.Subject, CertificateSHA256: row.Fingerprint})
					}
					if _, err = writeProductArtifact(e.Store, productIdentitySessionPath(l), installed); err != nil {
						t.Fatal(err)
					}
					app.records = &applicationProductRecords{installed: installed, readerSHA: a.expiredProduct.Birth.PlanSHA256}
					app.crls = &applicationCRLs{digests: map[string]string{"service": deploymentplan.Digest("crl")}}
					app.productCRLSHA = deploymentplan.Digest("qualified-product-crls")
					app.publicCRLReview, app.routingSHA = deploymentplan.Digest("public"), deploymentplan.Digest("routing")
					bindings := environmentIdentityBindings{ProductIdentities: &environmentFreshProductBinding{ParentSHA256: parent, ScopeSHA256: app.products.scope, SessionID: product.Session, IssuerID: intent.IssuerID}}
					if err = app.authorizeProductWorkload(ctx, runtime, &plan, bindings, ""); err != nil {
						t.Fatal("217 proof", err)
					}
					if err = app.authorizeProductWorkload(ctx, runtime, &plan, bindings, app.proof); err != nil {
						t.Fatal("217 readback", err)
					}
					// Fail exactly where the original handoff lost the execution context.
					checked := false
					stop := errors.New("isolated stop before Controller handoff")
					assertRuntime := func(inner context.Context) {
						got, ok := inner.Value(environmentCreateBootstrapRuntimeKey{}).(environmentCreateBootstrapRuntime)
						if !ok || got.Execution != e || got.ExecutionSHA256 != parent || got.Backend.Store != e.Store || got.Custody != runtime.Custody || got.OpenBao.CACertPath != runtime.OpenBao.CACertPath || got.applicationResume != app {
							t.Fatal("missing original Custody runtime")
						}
					}
					interrupt := func(inner context.Context, name string, defs []deploymentplan.Definition) error {
						if name != productACKStage(a) {
							return stage(inner, name, defs)
						}
						assertRuntime(inner)
						checked = true
						return stop
					}
					if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &runtime, interrupt); ok || !errors.Is(err, stop) || !checked || starts != 1 || len(e.Journal.Entries) != 224 {
						t.Fatal("expected clean 224 checkpoint", err, len(e.Journal.Entries))
					}
					keep, prefix = 224, deploymentplan.Digest(e.Journal.Entries)
					if deploymentplan.Digest(e.Journal.Entries[:217]) != app.prefixSHA {
						t.Fatal("217 changed")
					}
					cp, err := inspectCreateRecoveryCheckpoint(cfg, e.Store)
					if err != nil || cp.Profile != applicationResumeProfile || deploymentplan.Digest(cp.Journal.Entries) != prefix {
						t.Fatal("224 dispatch", err, cp.Profile)
					}
					h := completedApplicationProducts(cp.Journal)
					if h == nil || h.ackReview != r.Review || h.session != product.Session {
						t.Fatal("224 selected the wrong session")
					}
					for n := 218; n < 224; n++ {
						partial := cp.Journal
						partial.Entries = partial.Entries[:n]
						if applicationRecoveryCheckpoint(partial) {
							t.Fatal("partial grant accepted", n)
						}
					}
					for i := 217; i < 224; i++ {
						bad := cp.Journal
						bad.Entries = slices.Clone(bad.Entries)
						bad.Entries[i].State = "pending"
						if applicationRecoveryCheckpoint(bad) {
							t.Fatal("uncertain outcome accepted", i)
						}
						bad.Entries[i] = cp.Journal.Entries[i]
						bad.Entries[i].Key += "-foreign"
						if applicationRecoveryCheckpoint(bad) {
							t.Fatal("wrong grant accepted", i)
						}
					}
					// Reconstruct from disk without reusing the in-memory renewal or its proof.
					beforeResume := deploymentplan.Digest(b.writes)
					jobID := r.Candidate.Resources[0].ID
					b.objects[jobID]["status"] = deploymentplan.Object{"conditions": []any{deploymentplan.Object{"type": "Complete", "status": "True"}}}
					syncFixture()
					restart := func() {
						resumed = &createApplicationResume{
							routed: true, products: completedApplicationProducts(e.Journal),
							count: keep, prefixSHA: prefix, clients: app.clients, allClients: app.allClients,
							records: app.records, crls: app.crls, productCRLSHA: app.productCRLSHA, publicCRLReview: app.publicCRLReview, routingSHA: app.routingSHA,
						}
						runtime.applicationResume = resumed
					}
					restart()
					b.objects[jobID]["status"] = deploymentplan.Object{}
					syncFixture()
					if _, err := restore(); err == nil || resumed.recordedACK != nil {
						t.Fatal("accepted incomplete signing Job")
					}
					b.objects[jobID]["status"] = deploymentplan.Object{"conditions": []any{deploymentplan.Object{"type": "Complete", "status": "True"}}}
					syncFixture()
					reconstruct := func() {
						t.Helper()
						restart()
						var restored environmentCreateServiceCeremony
						var report strings.Builder
						err := reportApplicationReview(ctx, e, &report, func() error {
							var err error
							restored, err = restore()
							return err
						})
						completed, stage := "224", "application-product-ack-cleanup"
						if keep == 225 {
							completed, stage = "225", productPublicCRLStage
						}
						if err != nil || !strings.Contains(report.String(), "journal=unchanged completed="+completed+" deployment_authorized=false pending=0") || !strings.Contains(report.String(), "next="+stage+" ") {
							t.Fatal("224 review", err, report.String())
						}
						if resumed.recordedACK == nil || deploymentplan.Digest(restored) != deploymentplan.Digest(inherited) {
							t.Fatal("restore 224", err)
						}
						app, a = resumed, resumed.renewal
						r = &a.recovery
						runtime.ServiceCeremony = &restored
						if r.RenewedIntent.SessionID != product.Session || r.Candidate != nil || r.OriginalKeySHA != previous.OriginalKeySHA || r.OriginalCSRSHA != previous.OriginalCSRSHA || app.recordedACK.Ceremony.BootstrapSessionID != current.Session {
							t.Fatal("reissued or replaced 224 credential")
						}
						var live []deploymentplan.Object
						for _, o := range b.objects {
							live = append(live, o)
						}
						if err := app.qualifyRecordedACK(withEnvironmentCreateBootstrapRuntime(ctx, runtime), cfg, &plan, runtime, live); err != nil {
							t.Fatal("224 cleanup admission", err)
						}
					}
					reconstruct()
					admitACK := func(sha string) error { return app.authorizeProductWorkload(ctx, runtime, &plan, bindings, sha) }
					if err := admitACK(""); err != nil {
						t.Fatal("224 proof", err)
					}
					ackProof := app.proof
					// Deployment reconstructs custody and the admitted cleanup independently.
					reconstruct()
					runs := 0
					app.execute = func(inner context.Context, name string, child *deploymentplan.Plan) error {
						assertRuntime(inner)
						if name != productACKStage(a) || runs != 0 {
							t.Fatal("unexpected execution", name)
						}
						runs++
						for _, res := range child.Resources {
							if res.Action == "retain" {
								continue
							}
							switch res.Desired["kind"] {
							case "Deployment", "Role", "RoleBinding", "ConfigMap":
							default:
								t.Fatal("unexpected cleanup write", res.ID)
							}
						}
						err := apply(inner, name, child)
						syncFixture()
						return err
					}
					reject := func(context.Context, string, []deploymentplan.Definition) error {
						t.Fatal("replayed signing or provisioning")
						return nil
					}
					if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &runtime, reject); ok || err == nil || runs != 0 {
						t.Fatal("224 ran without GO")
					}
					if err := admitACK(deploymentplan.Digest("obsolete proof")); err == nil || a.authorized != "" {
						t.Fatal("224 stale proof accepted")
					}
					expires := app.recordedACK.State.Expires
					app.recordedACK.State.Expires = time.Now().Add(-time.Second)
					if err := admitACK(""); err == nil || !strings.Contains(err.Error(), "renewal.expired") {
						t.Fatal("224 expired grant", err)
					}
					app.recordedACK.State.Expires = expires
					if err := admitACK(ackProof); err != nil {
						t.Fatal("224 proof readback", err)
					}
					if len(r.StaleSeeds) != 2 || r.StaleSeeds[0].Cleanup.SessionID != factory.Session || r.StaleSeeds[1].Cleanup.SessionID != product.Session {
						t.Fatal("lost original cleanup lineage")
					}
					foreign := runtime
					custody := *runtime.Custody
					custody.OpenBaoRootSHA256 = deploymentplan.Digest("foreign-root")
					foreign.Custody = &custody
					if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &foreign, reject); ok || err == nil || runs != 0 {
						t.Fatal("224 accepted changed custody after qualification")
					}
					replay := *a
					replay.recovery.Review = a.prior.Review
					if replay.selectSuccessor(e, app.allClients) == nil {
						t.Fatal("224 permitted another renewal")
					}
					resource := &app.recordedACK.Cleanup.Resources[0]
					savedID := resource.ID
					resource.ID = "Job/" + ns + "/replay"
					if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &runtime, reject); ok || err == nil || runs != 0 {
						t.Fatal("changed cleanup plan accepted")
					}
					resource.ID = savedID
					if starts != 1 || len(original.Installed) != 8 || !slices.Equal(factory.Installed, []string{factoryACKSubject}) || len(product.Installed)+len(current.Installed) != 0 {
						t.Fatal("224 qualification changed grant or ACK ownership")
					}
					if beforeResume != deploymentplan.Digest(b.writes) || deploymentplan.Digest(e.Journal.Entries) != prefix {
						t.Fatal("224 qualification wrote resources")
					}
					if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &runtime, reject); err != nil || !ok || runs != 1 {
						t.Fatal("224 handoff", err)
					}
					if h := completedApplicationProducts(e.Journal); h == nil || !h.cleanupDone || len(e.Journal.Entries) != 225 {
						t.Fatal("missing completed cleanup")
					}
					checkInterruptedApplicationWorkloadFixture(t, e.Journal)

					for _, field := range []string{"key", "state", "receipt", "phase"} {
						bad := e.Journal
						bad.Entries = slices.Clone(bad.Entries)
						last := &bad.Entries[224]
						switch field {
						case "key":
							last.Key += "x"
						case "state":
							last.State = "pending"
						case "receipt":
							last.Receipt = []byte("{}")
						case "phase":
							last.Phase += "x"
						}
						if applicationRecoveryCheckpoint(bad) {
							t.Fatal("accepted invalid cleanup", field)
						}
					}
					if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &runtime, stage); err == nil || ok || starts != 1 || deploymentplan.Digest(rows) != app.allClients {
						t.Fatal("duplicate product activation")
					}
					keep, prefix = 225, deploymentplan.Digest(e.Journal.Entries)
					beforeResume = deploymentplan.Digest(b.writes)
					reconstruct()
					if err := admitACK(""); err == nil {
						t.Fatal("225 accepted previous session")
					}
					view := app.productWorkloadContext(ctx, runtime)
					observed, err := workloadProductSession(view, e.Store, e, l)
					if err != nil || observed.EnrollmentSessionID != product.Session || observed.Ceremony.BootstrapSessionID != current.Session || app.ackSession != nil || runtime.ServiceCeremony.BootstrapSessionID != product.Session {
						t.Fatal("225 observation lost session isolation", err)
					}
					bindings.ProductIdentities.EnrollmentSessionID = observed.EnrollmentSessionID
					bindings.ProductIdentities.SessionID = current.Session
					if err := admitACK(""); err != nil {
						t.Fatal("225 proof", err)
					}
					afterCleanup := app.proof
					reconstruct()
					app.execute = func(context.Context, string, *deploymentplan.Plan) error { t.Fatal("replayed cleanup"); return nil }
					if err := admitACK(ackProof); err == nil {
						t.Fatal("225 accepted 224 proof")
					}
					changedPlan := plan
					changedPlan.ConfigurationSHA256 = deploymentplan.Digest("changed configuration")
					if err := app.qualifyRecordedACK(ctx, cfg, &changedPlan, runtime, nil); err == nil {
						t.Fatal("225 accepted changed configuration")
					}
					childCopy := *app.recordedACK.Cleanup
					childCopy.Resources = slices.Clone(childCopy.Resources)
					for i, res := range childCopy.Resources {
						if res.Action == "retain" {
							continue
						}
						poisoned := deploymentplan.Clone(res.Desired)
						switch poisoned["kind"] {
						case "ConfigMap":
							deploymentplan.Map(poisoned["data"])["binding.json"] = "{}"
						case "Role":
							poisoned["rules"] = []any{}
						case "Deployment":
							deploymentplan.Map(managedNamedField(environmentPKIPod(poisoned)["volumes"], "bootstrap-cleanup")["configMap"])["name"] = "wrong-session"
						}
						childCopy.Resources[i].Desired = poisoned
						copyGrant := *app.recordedACK
						if err := copyGrant.acceptCleanup(e.Journal.Stack, &childCopy); err == nil {
							t.Fatal("225 accepted changed cleanup", res.ID)
						}
						childCopy.Resources[i] = res
					}
					savedCRL := app.productCRLSHA
					app.productCRLSHA = ""
					if err := admitACK(""); err == nil {
						t.Fatal("225 admitted missing product CRL proof")
					}
					app.productCRLSHA = deploymentplan.Digest("different product CRL")
					if err := admitACK(afterCleanup); err == nil {
						t.Fatal("225 accepted changed product CRL proof")
					}
					app.productCRLSHA = savedCRL
					if err := admitACK(afterCleanup); err != nil {
						t.Fatal("225 readback", err)
					}
					if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &runtime, reject); err != nil || !ok {
						t.Fatal("225 continuation", err)
					}
					if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &runtime, reject); err == nil || ok {
						t.Fatal("225 duplicate continuation")
					}
					if deploymentplan.Digest(b.writes) != beforeResume || deploymentplan.Digest(e.Journal.Entries) != prefix || starts != 1 || runs != 1 || len(original.Installed) != 8 || !slices.Equal(factory.Installed, []string{factoryACKSubject}) || deploymentplan.Digest(rows) != app.allClients {
						t.Fatal("225 replayed effects")
					}
					next = *runtime.ServiceCeremony
					effective, err := workloadProductSession(withEnvironmentCreateBootstrapRuntime(ctx, runtime), e.Store, e, l)
					if err != nil || effective.EnrollmentSessionID != product.Session || effective.Ceremony.BootstrapSessionID != current.Session || deploymentplan.Digest(effective.Outputs) != deploymentplan.Digest(installed.Outputs) {
						t.Fatal("workload lost enrollment bindings", err)
					}
					birthRecord, err := readProductInstalled(e.Store, l)
					if err != nil || deploymentplan.Digest(birthRecord) != deploymentplan.Digest(installed) {
						t.Fatal("original installation changed", err)
					}
					if _, err = a.ackReader(e, next); err != nil {
						t.Fatal("ACK reader", err)
					}
					// Exercise the same interrupted history in both isolated registries.
					{
						defer func() {
							if t.Failed() {
								return
							}
							runtime.ServiceSessionRecovery = nil
							original.Installed = slices.Clone(a.source.Installed)
							original.OtherActive, factory.OtherActive, product.OtherActive = 0, 0, 0
							current.Installed = nil
							syncFixture()
							stage(ctx, productPublicCRLStage, []deploymentplan.Definition{{Phase: "bootstrap", Object: deploymentplan.Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": deploymentplan.Object{"namespace": ns, "name": "public-crl-evidence"}, "data": deploymentplan.Object{"issuer": "mqtt"}}}})
							defs := applicationWorkloadTestDefinitions(ns)
							providers := map[string]deploymentplan.Object{}
							for _, name := range []string{"certissuer", "pki-controller"} {
								id := "Deployment/" + ns + "/" + name
								providers[id] = deploymentplan.Clone(b.objects[id])
								d := deploymentplan.Clone(providers[id])
								m := deploymentplan.Map(d["metadata"])
								delete(m, "uid")
								delete(m, "resourceVersion")
								container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(d)["containers"])[0])
								container["image"] = "ghcr.io/example/provider@sha256:" + strings.Repeat("c", 64)
								defs = append(defs, deploymentplan.Definition{Object: d, Phase: "bootstrap"})
							}
							source := compile("workload", defs)
							b.failure, b.failed = "after-write-workload", false
							if err := apply(ctx, "workload", source); err == nil {
								t.Fatal("missing workload interruption")
							}
							syncFixture()
							checkpoint := applicationProductCheckpoint(e.Journal)
							if checkpoint == nil || !checkpoint.interrupted || len(e.Journal.Entries) != 227 {
								t.Fatal("interrupted checkpoint missing")
							}
							pending := map[string]completedRecordedSuccessorStage{}
							if err := includeApplicationWorkloadWrites(e, pending); err != nil || !pending["kubernetes/workload"].Written {
								t.Fatal("pending child", err)
							}
							snapshot := createBootstrapStateSnapshot(t, e.Store.Root)
							checkProviders := func() error {
								_, _, owners, err := openBaoPublicCRLSource(ctx, cfg, e.Store, e, b, defs)
								if err == nil && len(owners) != 2 {
									t.Fatal("provider UID missing")
								}
								return err
							}
							if err := checkProviders(); err != nil {
								t.Fatal("227 public CRL source", err)
							}
							for id, old := range providers {
								now := b.objects[id]
								if _, err := readLatestAcceptedCreateResource(ctx, e.Store, e, b, id); err == nil {
									t.Fatal("unfinished workload treated as accepted")
								}
								b.objects[id] = old
								if err := checkProviders(); err == nil {
									t.Fatal("rolled back provider", id)
								}
								b.objects[id] = deploymentplan.Clone(now)
								deploymentplan.Map(b.objects[id]["metadata"])["uid"] = "87654321-1234-4234-8234-123456789012"
								if err := checkProviders(); err == nil {
									t.Fatal("replaced provider", id)
								}
								b.objects[id] = now
							}
							ciOpenBaoAssertReadOnly(t, e.Store, snapshot)
							keep, prefix = 227, deploymentplan.Digest(e.Journal.Entries)
							restart()
							resumed.products = checkpoint
							plan.ConfigurationSHA256 = source.ConfigurationSHA256
							if err := resumed.startWorkloadReview(ctx, cfg, &plan, &runtime, checkpoint, io.Discard); err == nil {
								t.Fatal("missing lifecycle was accepted")
							}
							resumed.workload = &applicationWorkloadRecovery{Plan: source, Journal: pending["kubernetes/workload"].Journal}
							before := deploymentplan.Digest(b.writes)
							// Even a real accepted reader, credential stage and Controller handoff
							// cannot move an incomplete product program into workload execution.
							prior := *app
							prior.workload = resumed.workload
							prior.count, prior.prefixSHA = keep, prefix
							if _, err := prior.forwardWorkload(ctx, runtime); err == nil || !strings.Contains(err.Error(), "workload continuation scope changed") {
								t.Fatal("incomplete product plan", err)
							}
							// Move only the observation time. The accepted Secrets and the
							// on-disk certificate must stay byte-identical to the original Job.
							renewal := *app.renewal
							resumed.renewal = &renewal
							runtime.ServiceCeremony = &inherited
							if err := resumed.restoreProductACK(ctx, cfg, runtime, inherited, time.Now().UTC()); err == nil {
								t.Fatal("live authorization replaced")
							}
							future := current.Expires.Add(time.Minute)
							var output strings.Builder
							if err := reportApplicationReview(ctx, e, &output, func() error { return resumed.restoreProductACK(ctx, cfg, runtime, inherited, future) }); err != nil {
								t.Fatal("227 restore", err)
							}
							if !strings.Contains(output.String(), "completed=226 deployment_authorized=false pending=1") {
								t.Fatal(output.String())
							}
							if err := resumed.checkACKWindow(future); err != nil {
								t.Fatal("227 window", err)
							}
							if err := renewal.prepare(ctx, cfg, &plan, runtime, priorService, resumed.allClients, io.Discard); err != nil {
								t.Fatal("227 prepare", err)
							}
							if err := renewal.recheckPlacement(ctx, cfg, runtime); err == nil {
								t.Fatal("write fence accepted still-live session")
							}
							if err := renewal.qualify(ctx, cfg, &plan, runtime, nil); err != nil {
								t.Fatal("227 qualify", err)
							}
							if err := resumed.checkProductCandidate(e, &inherited); err != nil {
								t.Fatal("227 grant", err)
							}
							if err := resumed.authorizeProductWorkload(ctx, runtime, &plan, bindings, ""); err == nil || resumed.proof != "" || renewal.authorized != "" {
								t.Fatal("missing CRL child authorized")
							}
							if ok, err := resumeApplicationProducts(ctx, cfg, &plan, e, &runtime, reject); ok || err == nil || starts != 1 {
								t.Fatal("unauthorized renewal started")
							}
							rec := &renewal.recovery
							if len(rec.StaleSeeds) != 3 || rec.RenewedIntent.SessionID == current.Session || rec.OriginalKeySHA != previous.OriginalKeySHA || rec.OriginalCSRSHA != previous.OriginalCSRSHA || !slices.Equal(rec.RenewedIntent.Subjects, want) || len(original.Installed) != 8 || len(factory.Installed) != 1 || before != deploymentplan.Digest(b.writes) || prefix != deploymentplan.Digest(e.Journal.Entries) {
								t.Fatal("unsafe 227 grant")
							}
							checkElapsedRegistrationCandidate(t, e.Journal, *resumed, inherited)
							rec.RenewedIntent.SessionID = current.Session
							if resumed.checkProductCandidate(e, &inherited) == nil {
								t.Fatal("expired grant replayed")
							}
							// An existing fifth row forbids another attempt even if its
							// observed material is missing. The fourth must be historical.
							cp := *checkpoint
							cp.forwardReview = rec.Review
							resumed.products = &cp
							if err := resumed.restoreProductACK(ctx, cfg, runtime, inherited, future); err == nil {
								t.Fatal("absent live grant")
							}
							current.OtherActive = 1
							current.Status = "expired"
							syncFixture()
							if err := resumed.restoreProductACK(ctx, cfg, runtime, inherited, future); err == nil || resumed.workload.Previous == nil || resumed.recordedACK != nil {
								t.Fatal("missing successor evidence", err)
							}
							g := *resumed.workload.Previous
							g.Intent = rec.RenewedIntent
							g.Intent.SessionID = sessionRenewalUUID(parent, cp.forwardReview, current.Session)
							g.Ceremony.BootstrapSessionID = g.Intent.SessionID
							g.State.Session = g.Intent.SessionID
							g.State.Status = "active"
							g.State.OtherActive = 0
							g.State.Expires = time.Now().UTC().Add(time.Hour)
							g.State.Fingerprint = deploymentplan.Digest("active credential")
							resumed.recordedACK = &g
							runtime.AcceptedIssuerEnrollment = &inherited
							rec.Candidate = nil
							renewal.failed = nil
							if err := resumed.qualifyRecordedACK(ctx, cfg, &plan, runtime, nil); err != nil {
								t.Fatal("retained ACK", err)
							}
							if err := resumed.checkRecordedACK(e, &inherited); err != nil {
								t.Fatal("valid grant", err)
							}
							if err := resumed.reviewRetainedWorkload(ctx, cfg, &plan, runtime, nil); err == nil || !strings.Contains(err.Error(), "missing workload continuation evidence") {
								t.Fatal("unproven workload accepted", err)
							}
							resumed.workload.Previous.Intent.SessionID = "foreign"
							if err := resumed.checkRecordedACK(e, &inherited); err == nil {
								t.Fatal("foreign predecessor")
							}
							renewal.expiredACK = nil
							if err := resumed.reviewRetainedWorkload(ctx, cfg, &plan, runtime, nil); err == nil {
								t.Fatal("lost previous grant")
							}
							if starts != 1 || before != deploymentplan.Digest(b.writes) {
								t.Fatal("repeated effect")
							}
						}()
					}
					current.Installed = slices.Clone(want)
					factory.Installed = nil
					syncFixture()
					if err := waitFreshProductInstallations(ctx, cfg, &runtime, next, intent.Subjects); err == nil || runtime.ServiceSessionRecovery != nil {
						t.Fatal("lost Factory ACK allowed cleanup")
					}
					factory.Installed = []string{factoryACKSubject}
				}
			}
			current.Installed = slices.Clone(a.pending)
			syncFixture()
			if err := waitFreshProductInstallations(ctx, cfg, &runtime, next, a.pending); err == nil {
				t.Fatal("accepted a narrowed original policy")
			}
			original.Installed = original.Installed[1:]
			syncFixture()
			if err := waitFreshProductInstallations(ctx, cfg, &runtime, next, intent.Subjects); err == nil || runtime.ServiceSessionRecovery != nil {
				t.Fatal("lost historical ACK allowed cleanup")
			}
			original.Installed = a.source.Installed
			syncFixture()
			if err := waitFreshProductInstallations(ctx, cfg, &runtime, next, intent.Subjects); err != nil || runtime.ServiceSessionRecovery != r {
				t.Fatal("finalization missing pair proof", err)
			}
			var saved environmentCreateJournal
			if err := readExecutionJSON(e.JournalPath, &saved); err != nil || len(saved.Entries) < keep || deploymentplan.Digest(saved.Entries[:keep]) != prefix || len(original.Installed) != 8 || len(current.Installed) != len(a.pending) || len(current.Installed)+len(factory.Installed) != 6 || len(next.CredentialUIDs) != 3 {
				t.Fatal("changed receipt prefix or ACK inventory", err)
			}
			if tc.twice {
				if a.failed != nil || !slices.Equal(factory.Installed, []string{factoryACKSubject}) || a.recheckPlacement(ctx, cfg, runtime) == nil {
					t.Fatal("reused Factory job or product authorization")
				}
			} else if retry {
				entry := saved.Entries[170]
				receipt := jsonRawObject(entry.Receipt)
				if entry.State != "completed" || receipt["original_failed_plan_sha256"] != a.failed.Plan || receipt["actual_qualified_forward_plan_sha256"] != r.Candidate.SHA256() {
					t.Fatal("missing link to failed child")
				}
				source, err := readEnvironmentCreateStageInput(e.Store, e, entry.Phase)
				if err != nil || source == nil {
					t.Fatal("no failed source", err)
				}
				original, ok, err := readEnvironmentCreateStageProgress(e.Store, e, entry.Phase, source)
				if err != nil || !ok || original.Accepted || original.Failed == "" || deploymentplan.Digest(original) != a.failed.Journal {
					t.Fatal("failed child not preserved", err)
				}
				receipt["original_job_uid"] = "other"
				if verifyApplicationForwardReceipt(e.Store, e, entry.Phase, source, original, receipt) == nil {
					t.Fatal("tampered receipt accepted")
				}
				if applicationResumeCheckpoint(saved) {
					t.Fatal("accepted a second replacement")
				}
				if err := a.recheckPlacement(ctx, cfg, runtime); err == nil {
					t.Fatal("signed outcome reusable")
				}
			}
			for id, n := range b.writes {
				if id == "Deployment/"+ns+"/"+service.CustodyReader {
					continue
				}
				want := 1
				// The original core creates these owners. The ACK handoff updates
				// only the controller mount and the Role's single allowed Secret.
				if tc.twice && (id == "Deployment/"+ns+"/pki-controller" || id == "Role/"+ns+"/bootstrap-cleanup") {
					want = 2
				}
				if n != want {
					t.Fatal("unexpected writes", id, n, "want", want)
				}
			}
		})
	}
}

const applicationSessionKubectlFixture = `exec python3 -c '
import base64,json,os,re,sys
with open(os.environ["RTK_HANDOFF_DATA"]) as f: d=json.load(f)
args=sys.argv[4:]
cmd=" ".join(args)
fault=os.environ.get("RTK_RWO_FAULT","")
reader=next(v for k,v in d["objects"].items() if k.startswith("Deployment/") and "pki-bootstrap-custody" in k)
ns=reader["metadata"]["namespace"]
def ref(kind,name,uid):return [{"kind":kind,"name":name,"uid":uid,"controller":True}]
rsuid="aacceeff-1111-4111-8111-111111111111"
if args[:2]==["get","pods"]:
    pod={"kind":"Pod","apiVersion":"v1","metadata":{"uid":"eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee","namespace":ns,"name":"custody","labels":reader["spec"]["template"]["metadata"]["labels"],"ownerReferences":ref("ReplicaSet","rs",rsuid)},"spec":{"containers":reader["spec"]["template"]["spec"]["containers"],"volumes":reader["spec"]["template"]["spec"]["volumes"],"nodeName":"moved" if fault=="changed-node" else "broker"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}
    items=[pod]
    if fault=="other-holder":items.append(dict(pod,metadata={"name":"other","uid":"99999999-9999-4999-8999-999999999999","namespace":ns}))
    print(json.dumps({"kind":"List","apiVersion":"v1","items":items}))
elif args[0] in ("create","replace") and "--dry-run=server" in args:
    job=json.load(sys.stdin)
    assert job["kind"] in ("Job","ConfigMap","Role","RoleBinding","Deployment")
    print(json.dumps(job))
elif args[0]=="get":
    kind,name=args[1:3]
    if kind.lower() in ("job","configmap","networkpolicy") and not any(k.endswith("/"+name) for k in d["objects"]):sys.exit(0)
    ns=args[args.index("--namespace")+1] if "--namespace" in args else ""
    if kind.lower()=="namespace": obj={"apiVersion":"v1","kind":"Namespace","metadata":{"name":name,"uid":"eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"}}
    elif name=="pki-verifier-database": obj={"apiVersion":"v1","kind":"Secret","metadata":{"name":name,"namespace":ns,"uid":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"},"data":{"test":"dGVzdA=="}}
    elif kind=="ReplicaSet":obj={"kind":kind,"apiVersion":"apps/v1","metadata":{"namespace":ns,"name":name,"uid":rsuid,"ownerReferences":ref("Deployment",reader["metadata"]["name"],reader["metadata"]["uid"])}}
    elif kind=="Node":obj={"kind":kind,"apiVersion":"v1","metadata":{"name":name,"uid":"ccaaffbb-1111-4111-8111-111111111111"},"spec":{},"status":{"conditions":[{"type":"Ready","status":"True"}]}}
    else: obj=next(v for k,v in d["objects"].items() if k.lower()==(kind+"/"+ns+"/"+name).lower())
    if kind=="Job" and fault=="wrong-uid":obj["metadata"]["uid"]=rsuid
    if kind=="Node":
        if fault=="cordoned":obj["spec"]["unschedulable"]=True
        if fault=="not-ready":obj["status"]["conditions"]=[]
        if fault=="taint":obj["spec"]["taints"]=[{"effect":"NoSchedule"}]
        if fault=="node-uid":obj["metadata"]["uid"]=rsuid
    if kind=="ReplicaSet" and fault=="foreign-reader":obj["metadata"]["ownerReferences"][0]["uid"]=rsuid
    if kind=="PersistentVolumeClaim":
        if fault=="unbound":obj["status"]["phase"]="Pending"
        if fault=="not-rwo":obj["spec"]["accessModes"]=["ReadWriteMany"]
    if "stringData" in obj:
        obj["data"]={k:base64.b64encode(v.encode()).decode() for k,v in obj.pop("stringData").items()}
    print(json.dumps(obj))
elif "registry-read SELECT " in cmd and "default_transaction_read_only=on" in cmd:
    if "NOT EXISTS" in cmd: result={"absent":fault!="session"}
    elif "pki_service_client_issuances" in cmd: result=d["clients"]
    else:
        result=next(d[k] for k in ["old","current","factory","product"] if d.get(k,{}).get("session_id") and d[k]["session_id"] in cmd)
        if "installed_subjects" in cmd and "other_active" not in cmd:
            result["installed"]=result.pop("installed_subjects")
            result.pop("other_active",None)
            result.pop("bootstrap_fingerprint",None)
        if "installed_subjects" not in cmd:
            result.pop("other_active",None)
            result.pop("installed_subjects",None)
    print(json.dumps(result))
elif "printf absent" in cmd:
    if "pod/custody" not in args:sys.exit(2)
    if fault in ["dir","timeout"]:sys.exit(1)
    sys.stdout.write("absent")
elif "cat" in args: sys.stdout.write(d["material"][args[-1]])
elif "render-openbao-policy" in args: print(json.dumps(d["policy"]))
elif "bao policy write " in cmd: print(sys.stdin.read().split("\n",1)[1])
elif "bao policy read " in cmd: print("test-only")
elif "bao read -format=json auth/kubernetes/role/" in cmd and "bao write " not in cmd:
    sid=next(f for f in os.listdir(os.environ["RTK_RWO_DIR"]) if len(f)==64)
    with open(os.path.join(os.environ["RTK_RWO_DIR"],sid,"intent.json")) as f: session=json.load(f)["session_id"]
    data=dict(bound_service_account_names=["pki-service-bootstrap"],bound_service_account_namespaces=[ns],token_policies=["rtk-"+d["policy"]["environment"]+"-service-bootstrap-"+session],audience="openbao",token_no_default_policy=True,token_ttl=900,token_max_ttl=900)
    if fault=="role":data["token_ttl"]=100
    print(json.dumps({"data":data}))
elif "bao write auth/kubernetes/role/" in cmd:
    data={key:val.split(",") for key,val in re.findall(r"(bound_service_account_names|bound_service_account_namespaces|token_policies)=([^ ]+)",cmd)}
    data.update(audience="openbao",token_no_default_policy=True,token_ttl=900,token_max_ttl=900)
    print(json.dumps({"data":data}))
else: sys.exit(99)
' "$@"
`

// Populate the same custody evidence that a real application handoff reads.
// An in-memory runtime alone cannot satisfy the stage projection.
func seedApplicationACKCustody(t *testing.T, cfg deploymentConfig, p environmentCreateBootstrapPlan, rt *environmentCreateBootstrapRuntime, root string) {
	t.Helper()
	e, g := rt.Execution, rt.ExecutionSHA256
	b, err := createEnvironmentCustodyBinding(cfg, p, g, "")
	if err != nil {
		t.Fatal(err)
	}
	rt.Custody = b
	ca := filepath.Join("deployment/create/material", g, "openbao-transport/ca.crt")
	rt.OpenBao.CACertPath = filepath.Join(e.Store.Root, ca)
	trust, err := renderEnvironmentCustodyTrust(cfg, g, root, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	intent := deploymentplan.Object{"schema": "rtk.custody.bootstrap/v1", "environment": cfg.Environment, "generation": g, "mount": cfg.Values["PKI_STATE_KV_MOUNT"], "cas_required": true, "owners": b.Owners}
	dir := filepath.Join("deployment/create", g, "custody")
	body := mustProviderRecoveryJSON(intent)
	for path, data := range map[string][]byte{ca: []byte(root), filepath.Join(dir, "owners.json"): body, filepath.Join(dir, "transport.json"): []byte(deploymentplan.String(deploymentplan.Map(trust[0].Object["data"])["transport.json"]))} {
		if err := e.Store.write(path, data, false); err != nil {
			t.Fatal(err)
		}
	}
	const key = "workload-custody-initialize"
	if err := e.BeginEntry(key, "bootstrap", body, time.Now()); err != nil {
		t.Fatal(err)
	}
	scope, err := environmentCreatePlanSHA256(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.RecordReceipt(key, mustProviderRecoveryJSON(map[string]string{"scope_sha256": scope})); err != nil {
		t.Fatal(err)
	}
	if err := e.CompleteEntry(key, time.Now()); err != nil {
		t.Fatal(err)
	}
}
