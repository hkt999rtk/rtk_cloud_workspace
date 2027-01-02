package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestProductRetainedCRL(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			defs, session := actualManagedMQTTConsumersFixture(t, env)
			if err := bindEnvironmentManagedMQTTConsumers(defs, session); err != nil {
				t.Fatal(err)
			}
			cfg, p, rt, s := createServiceRecipeFixture(t, env)
			cfg.Values["PKI_STATE_BACKEND"], cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "identities", "30s"
			cfg.Values["MQTT_FOUNDATION_REGISTRATION_ENABLED"], cfg.Values["SHADOW_WORKER_REGISTRATION_ENABLED"] = "true", "true"
			var err error
			p.ProductIdentities, err = environmentCreateProductIdentityIntent(cfg)
			if err != nil {
				t.Fatal(err)
			}
			cm := createRecipeObject(t, defs, "ConfigMap/"+p.Stack+"-video-cloud/pki-create-mqtt-consumer-trust")
			// Use the same accepted native child and journal reader as recovery.
			e, r, backend, run := applicationResumeFixture(t, env)
			delete(deploymentplan.Map(cm["metadata"]), "uid")
			producer := []deploymentplan.Definition{{Object: cm, Phase: "configuration"}}
			source := r.stages[0].plan.Inputs
			source.BindingsSHA256 = environmentCreateStageBindingsSHA("managed-application-owners", producer)
			child, err := deploymentplan.Compile(source, producer, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err = run(t.Context(), "managed-application-owners", child); err != nil {
				t.Fatal(err)
			}
			rt.Execution, rt.ExecutionSHA256 = e, e.Journal.PlanSHA256
			cm = backend.objects[deploymentplan.ID(cm)]
			meta := deploymentplan.Map(cm["metadata"])
			stub := deploymentplan.Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": deploymentplan.Object{"namespace": meta["namespace"], "name": meta["name"]}}
			journalBefore := deploymentplan.Digest(e.Journal)
			var entries []struct {
				Issuer deploymentplan.Object `json:"issuer"`
			}
			if err := json.Unmarshal([]byte(deploymentplan.String(deploymentplan.Map(cm["data"])["crls.json"])), &entries); err != nil || len(entries) != 2 {
				t.Fatal("mqtt issuer fixture", err, len(entries))
			}
			registry := map[string]environmentCreateRegisteredIssuer{}
			for _, entry := range entries {
				doc := entry.Issuer
				id := deploymentplan.String(doc["issuer_id"])
				registry[id] = environmentCreateRegisteredIssuer{ID: id, Environment: env, Domain: "mqtt", Status: "active", Document: deploymentplan.Clone(doc)}
			}
			root := registry[deploymentplan.String(entries[0].Issuer["issuer_id"])]
			intermediate := registry[deploymentplan.String(entries[1].Issuer["issuer_id"])]
			rt.applicationResume = &createApplicationResume{products: &applicationProducts{}, roots: map[string]environmentCreateRegisteredIssuer{"mqtt": root}, intermediates: map[string]environmentCreateRegisteredIssuer{"mqtt": intermediate}}
			if _, err := verifiedProductMQTTTrust(e, rt.applicationResume, []deploymentplan.Object{cm}); err != nil {
				t.Fatal(err)
			}
			// Neither the live projection nor a valid issuer from a different
			// publication can replace the accepted producer or its registry pair.
			live := []deploymentplan.Object{cm}
			wrong := rt
			wrong.ExecutionSHA256 = deploymentplan.Digest("another parent")
			if _, err := productCRLInputs(p, wrong, defs, live, false); err == nil {
				t.Fatal("foreign execution accepted")
			}
			receipt := &e.Journal.Entries[len(e.Journal.Entries)-1]
			saved := receipt.Receipt
			receipt.Receipt = []byte("{}")
			if _, err := productCRLInputs(p, rt, defs, live, false); err == nil {
				t.Fatal("missing producer receipt accepted")
			}
			receipt.Receipt = saved
			foreign := intermediate
			foreign.Document = deploymentplan.Clone(intermediate.Document)
			foreign.Document["certificate_fingerprint_sha256"] = deploymentplan.Digest("substituted certificate")
			rt.applicationResume.intermediates["mqtt"] = foreign
			if _, err := verifiedProductMQTTTrust(e, rt.applicationResume, live); err == nil || !strings.Contains(err.Error(), intermediate.ID) {
				t.Fatal("changed intermediate", err)
			}
			rt.applicationResume.intermediates["mqtt"] = root
			if _, err := renderCreateProductPublicCRLs(t.Context(), cfg, p, rt, s, defs); err == nil {
				t.Fatal("duplicate issuer accepted")
			}
			rt.applicationResume.intermediates["mqtt"] = intermediate
			without := p
			without.ProductIdentities = nil
			if got, err := productCRLInputs(without, rt, defs, nil, false); err != nil || deploymentplan.Digest(got) != deploymentplan.Digest(defs) {
				t.Fatal("unrelated catalog changed")
			}
			for _, missing := range []environmentCreateRegisteredIssuer{root, intermediate} {
				if err := rt.applicationResume.verifyMQTTManifest(environmentCreateServiceCRLManifest(missing, "/var/lib/mqtt-trust/root-crl.json")); err == nil {
					t.Fatal("accepted partial issuer set")
				}
			}

			var pair []deploymentplan.Definition
			frozen := &deploymentplan.Plan{}
			for _, name := range []string{"video-cloud-mqttfoundation", "video-cloud-shadowworker"} {
				t.Run(name, func(t *testing.T) {
					worker := mqttFoundationTarget(defs, "Deployment", name)
					owner := deploymentplan.Clone(worker)
					delete(deploymentplan.Map(owner["metadata"]), "uid")
					plan, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: env, Stack: p.Stack, Operation: "create", ReleaseSHA256: deploymentplan.Digest(session), ConfigurationSHA256: deploymentplan.Digest(env), BindingsSHA256: deploymentplan.Digest(meta)}, []deploymentplan.Definition{
						{Object: owner, Phase: "workload", Dependencies: []string{deploymentplan.ID(cm)}},
						{Object: stub, Phase: "configuration", Retain: true},
					}, []deploymentplan.Object{cm})
					if err != nil {
						t.Fatal(err)
					}
					if plan.Resources[0].Action != "retain" || plan.Resources[0].ID != deploymentplan.ID(cm) {
						t.Fatal("lost retained trust")
					}

					before := deploymentplan.Digest(plan)
					input := environmentCreateDefinitions(plan)
					if _, err := renderCreateProductPublicCRLs(t.Context(), cfg, p, rt, s, input); err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "crls.json") {
						t.Fatal("missing source diagnostic", err)
					}
					project := func(compiled bool) ([]deploymentplan.Definition, error) {
						local := p
						local.ProductIdentities = nil
						for _, product := range p.ProductIdentities {
							if environmentCustodyProductWorkload(product.Service) == name {
								local.ProductIdentities = append(local.ProductIdentities, product)
							}
						}
						if len(local.ProductIdentities) != 1 {
							t.Fatal("missing product", name)
						}
						if compiled {
							return compiledProductCRLInputs(local, rt, plan)
						}
						return productCRLInputs(local, rt, input[1:], []deploymentplan.Object{plan.Resources[0].Baseline}, false)
					}
					source := plan.Resources[0]
					plan.Resources[0].UID = "00000000-1111-4222-8333-123456789abc"
					if _, err := project(true); err == nil {
						t.Fatal("compiled owner substitution accepted")
					}
					plan.Resources[0] = source
					plan.Resources[0].Baseline = deploymentplan.Clone(cm)
					deploymentplan.Map(plan.Resources[0].Baseline["metadata"])["name"] = "other"
					if _, err := project(true); err == nil {
						t.Fatal("mismatched baseline accepted")
					}
					plan.Resources[0] = source
					old := plan.Resources[1].Desired
					plan.Resources[1].Desired = deploymentplan.Clone(old)
					managedNamedField(mqttFoundationPrimary(plan.Resources[1].Desired)["volumeMounts"], "mqtt-pki-crls")["readOnly"] = false
					if _, err := project(true); err == nil {
						t.Fatal("writable trust accepted")
					}
					plan.Resources[1].Desired = old
					preview, err := project(false)
					if err != nil {
						t.Fatal(err)
					}
					expected, err := renderCreateProductPublicCRLs(t.Context(), cfg, p, rt, s, preview)
					if err != nil {
						t.Fatal(err)
					}
					actual, err := project(true)
					if err != nil {
						t.Fatal(err)
					}
					jobs, err := renderCreateProductPublicCRLs(t.Context(), cfg, p, rt, s, actual)
					if productCRLProof(expected) != productCRLProof(jobs) || before != deploymentplan.Digest(plan) || input[0].Object["data"] != nil {
						t.Fatal("proof or target changed")
					}
					if err != nil || len(jobs) != 1 {
						t.Fatalf("jobs=%d err=%v", len(jobs), err)
					}
					if len(frozen.Resources) == 0 {
						frozen.Resources = append(frozen.Resources, plan.Resources[0])
					}
					frozen.Resources = append(frozen.Resources, plan.Resources[1])
					pair = append(pair, expected...)
					rt.ServiceCeremony = &s
					rt.applicationResume.productCRLSHA = productCRLProof(expected)
					parent := &environmentCreatePlan{Bootstrap: p}
					calls := 0
					apply := func(_ context.Context, stage string, got []deploymentplan.Definition) error {
						calls++
						if stage != productPublicCRLStage || productCRLProof(got) != productCRLProof(expected) {
							t.Fatal("different initializer")
						}
						return nil
					}
					if err := initializeCreateProductPublicCRLs(t.Context(), cfg, parent, rt, actual, apply); err != nil || calls != 1 {
						t.Fatal("valid proof", err)
					}
					rt.applicationResume.productCRLSHA = deploymentplan.Digest("stale")
					if err := initializeCreateProductPublicCRLs(t.Context(), cfg, parent, rt, actual, apply); err == nil || calls != 1 {
						t.Fatal("stale proof ran a Job")
					}

					cmd := certIssuerObjectList(managedNamedField(environmentPKIPod(jobs[0].Object)["containers"], "enroll")["command"])
					if len(cmd) != 8 || cmd[1] != "initialize-public-crl" {
						t.Fatal("unexpected job")
					}
					issuer := cmd[3].(string)
					delete(rt.applicationResume.roots, "mqtt")
					if _, err := renderCreateProductPublicCRLs(t.Context(), cfg, p, rt, s, preview); err == nil || !strings.Contains(err.Error(), issuer) || !strings.Contains(err.Error(), name) {
						t.Fatal("issuer mismatch diagnostic", err)
					}
					rt.applicationResume.roots["mqtt"] = root
					for _, field := range []string{"uid", "namespace", "deletionTimestamp", "data"} {
						bad := deploymentplan.Projection(cm)
						if field == "data" {
							bad["data"] = deploymentplan.Object{"crls.json": "[]"}
						} else {
							deploymentplan.Map(bad["metadata"])[field] = "foreign"
						}
						plan.Resources[0].Baseline = bad
						for _, compiled := range []bool{true, false} {
							if _, err := project(compiled); err == nil {
								t.Fatal("accepted drift", field)
							}
						}
					}

				})
			}
			if deploymentplan.Digest(e.Journal) != journalBefore || backend.writes[deploymentplan.ID(cm)] != 1 {
				t.Fatal("replayed managed owner stage")
			}
			parent := &environmentCreatePlan{Bootstrap: p, Stack: p.Stack, Environment: env}
			seedApplicationACKCustody(t, cfg, p, &rt, s.Root.Certificate)
			rt.ServiceCeremony = &s
			ctx := withEnvironmentCreateBootstrapRuntime(t.Context(), rt)
			app := rt.applicationResume
			bind := func() error { return app.bindProductCRLJobs(ctx, cfg, parent, rt, pair) }
			if err := bind(); err != nil || app.productCRLSHA != productCRLProof(pair) {
				t.Fatal("first apply changed", err)
			}
			app.products.interrupted = true
			if err := bind(); err == nil || app.productCRLSHA != "" {
				t.Fatal("missing receipt")
			}
			projected, err := projectEnvironmentCreateCustodyStage(ctx, cfg, e.Store, parent, e, pair, nil)
			if err != nil {
				t.Fatal(err)
			}
			compiled, err := deploymentplan.Compile(source, projected, nil)
			if err != nil {
				t.Fatal(err)
			}
			app.workload = &applicationWorkloadRecovery{CRLs: compiled}
			rt.AcceptedIssuerEnrollment = &s
			check := func(obj deploymentplan.Object) error { return app.reviewProductInitializers(ctx, cfg, parent, rt, obj) }
			if err := check(cm); err == nil {
				t.Fatal("missing management authority")
			}
			if err := e.Store.write("deployment/create/material/"+e.Journal.PlanSHA256+"/management-transport/ca.crt", []byte(rt.TransportCAPEM), false); err != nil {
				t.Fatal(err)
			}
			snapshot := createBootstrapStateSnapshot(t, e.Store.Root)
			if err := check(cm); err == nil {
				t.Fatal("missing original workload")
			}
			app.workload.Plan = frozen
			if err := check(cm); err != nil {
				t.Fatal("scoped review", err)
			}
			scoped := app.productCRLSHA
			if err := app.qualifyProductCRLs(ctx, cfg, parent, rt, environmentIdentityBindings{}, live); err != nil || scoped != app.productCRLSHA {
				t.Fatal("scoped/preflight proof differs", err)
			}
			if err := check(stub); err == nil || app.productCRLSHA != "" {
				t.Fatal("trust drift")
			}
			for i := 1; i < len(frozen.Resources); i++ {
				orig := frozen.Resources[i].Desired
				changed := deploymentplan.Clone(orig)
				security := deploymentplan.Map(environmentPKIPod(changed)["securityContext"])
				security["fsGroup"] = float64(10001)
				frozen.Resources[i].Desired = changed
				if err := check(cm); err == nil || app.productCRLSHA != "" {
					t.Fatal("changed fsGroup and token mode")
				}
				frozen.Resources[i].Desired = orig
			}
			if err := check(cm); err != nil || app.productCRLSHA != scoped {
				t.Fatal("unstable frozen inputs", err)
			}
			recorded := productInitializerJobs(environmentCreateDefinitions(compiled))
			if len(recorded) != 2 || len(projected) <= 2 || productCRLProof(pair) == productCRLProof(recorded) {
				t.Fatal("missing custody projection")
			}
			if err := bind(); err != nil || app.productCRLSHA != productCRLProof(recorded) {
				t.Fatal("completed initializer", err)
			}
			for i := range compiled.Resources {
				d := compiled.Resources[i].Desired
				if d["kind"] != "Job" {
					continue
				}
				for _, field := range []string{"serviceAccountName", "command", "image", "securityContext", "volumes"} {
					changed := deploymentplan.Clone(d)
					pod := environmentPKIPod(changed)
					if field == "command" || field == "image" {
						pod = managedNamedField(pod["containers"], "enroll")
					}
					pod[field] = "foreign"
					compiled.Resources[i].Desired = changed
					if err := bind(); err == nil || app.productCRLSHA != "" {
						t.Fatal("accepted changed " + field)
					}
					compiled.Resources[i].Desired = d
				}
			}
			rt.OpenBao.CACertPath += ".foreign"
			if err := bind(); err == nil || app.productCRLSHA != "" {
				t.Fatal("wrong foundation authority")
			}
			ciOpenBaoAssertReadOnly(t, e.Store, snapshot)
		})
	}
}
