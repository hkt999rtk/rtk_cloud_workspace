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
		"initContainers": []any{deploymentplan.Object{"name": "permissions", "image": image.Reference}},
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
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			ctx := t.Context()
			cfg, a, _, current, _ := applicationRenewalFixture(t, env)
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
			p := environmentCreateBootstrapPlan{Environment: env, Stack: stack, Image: image.Reference, Domains: []environmentCreateIssuerPolicy{{Domain: "service", ServiceClientIDs: intent.Subjects}}}
			plan := environmentCreatePlan{Environment: env, Stack: stack, Bootstrap: p, Release: environmentRelease{Images: map[string]environmentReleaseImage{"LKE_VIDEO_CLOUD_IMAGE": image}}}
			runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: parent, applicationResume: app, Backend: environmentKubernetesBackend{Store: e.Store, KubeconfigContent: []byte("clusters:\n- cluster:\n    certificate-authority-data: " + base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t)) + "\n")}}
			fixture := filepath.Join(t.TempDir(), "fixture.json")
			t.Setenv("RTK_HANDOFF_DATA", fixture)
			deploymentRuntimeTestKubectl(t, applicationSessionKubectlFixture)
			original := a.source
			syncFixture := func() {
				data := map[string]any{"objects": b.objects, "old": original, "current": current, "clients": rows, "material": material, "policy": environmentCreateOpenBaoIssuerPolicies{Environment: env, IssuerID: intent.IssuerID, ServiceClientSignerPolicy: "test-only"}}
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
			stage(ctx, "service-session", []deploymentplan.Definition{{Phase: "bootstrap", Object: obj}})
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
			obs := createServiceSessionObserved{UIDs: uids, Session: mustProviderRecoveryJSON(original)}
			for name, body := range map[string][]byte{base + "session-intent.json": mustProviderRecoveryJSON(intent), base + "session-observed.json": mustProviderRecoveryJSON(obs), "openbao/root-token": []byte("synthetic-test-only")} {
				if err := e.Store.write(name, body, false); err != nil {
					t.Fatal(err)
				}
			}
			runtime.OpenBao.RootTokenPath = filepath.Join(e.Store.Root, "openbao/root-token")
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
			r := &a.recovery
			r.Candidate = compile(a.stage(), []deploymentplan.Definition{a.definition})
			app.proof = deploymentplan.Digest(r.Candidate)
			starts := 0
			app.execute = func(ctx context.Context, name string, child *deploymentplan.Plan) error {
				if name != a.stage() || starts != 0 {
					t.Fatal("unexpected signing operation", name)
				}
				starts++
				if err := apply(ctx, name, child); err != nil {
					return err
				}
				current.Session = r.RenewedIntent.SessionID
				original.Status, original.OtherActive = "expired", 1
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
				if err := app.apply(ctx, e, apply, activate); err == nil || starts != 0 || a.authorized != "" || len(e.Journal.Entries) != 168 || deploymentplan.Digest(b.writes) != originalWrites {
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
			if err := readExecutionJSON(e.JournalPath, &saved); err != nil || len(saved.Entries) < 168 || deploymentplan.Digest(saved.Entries[:168]) != app.prefixSHA || len(original.Installed) != 8 || len(current.Installed) != 6 || len(next.CredentialUIDs) != 3 {
				t.Fatal("changed receipt prefix or ACK inventory", err)
			}
			for id, n := range b.writes {
				if n != 1 && id != "Deployment/"+ns+"/"+service.CustodyReader {
					t.Fatal("repeated write", id, n)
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
if args[0]=="get":
    kind,name=args[1:3]
    ns=args[args.index("--namespace")+1] if "--namespace" in args else ""
    if kind.lower()=="namespace": obj={"apiVersion":"v1","kind":"Namespace","metadata":{"name":name,"uid":"eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"}}
    elif name=="pki-verifier-database": obj={"apiVersion":"v1","kind":"Secret","metadata":{"name":name,"namespace":ns,"uid":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"},"data":{"test":"dGVzdA=="}}
    else: obj=next(v for k,v in d["objects"].items() if k.lower()==(kind+"/"+ns+"/"+name).lower())
    if "stringData" in obj:
        obj["data"]={k:base64.b64encode(v.encode()).decode() for k,v in obj.pop("stringData").items()}
    print(json.dumps(obj))
elif "registry-read SELECT " in cmd and "default_transaction_read_only=on" in cmd:
    if "pki_service_client_issuances" in cmd: result=d["clients"]
    else:
        result=next(d[k] for k in ["old","current"] if d[k]["session_id"] in cmd)
        if "installed_subjects" in cmd and "other_active" not in cmd:
            result["installed"]=result.pop("installed_subjects")
            result.pop("other_active",None)
            result.pop("bootstrap_fingerprint",None)
        if "installed_subjects" not in cmd:
            result.pop("other_active",None)
            result.pop("installed_subjects",None)
    print(json.dumps(result))
elif "cat" in args: sys.stdout.write(d["material"][args[-1]])
elif "render-openbao-policy" in args: print(json.dumps(d["policy"]))
elif "bao policy write " in cmd: print(sys.stdin.read().split("\n",1)[1])
elif "bao write auth/kubernetes/role/" in cmd:
    data={key:val.split(",") for key,val in re.findall(r"(bound_service_account_names|bound_service_account_namespaces|token_policies)=([^ ]+)",cmd)}
    data.update(audience="openbao",token_no_default_policy=True,token_ttl=900,token_max_ttl=900)
    print(json.dumps({"data":data}))
else: sys.exit(99)
' "$@"
`
