package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestOpenBaoFirstCreateOptionsPreserveExplicitScope(t *testing.T) {
	parent := strings.Repeat("a", 64)
	for _, mode := range []string{"original", "explicit-parent", "foreign-parent", "total-timeout", "email-repair", "helper-image", "controller-image", "preflight-confirm", "preflight-plan"} {
		t.Run(mode, func(t *testing.T) {
			o := unifiedDeploymentOptions{Action: "preflight", Operation: "create"}
			switch mode {
			case "explicit-parent":
				o.ParentPlanSHA256 = parent
			case "foreign-parent":
				o.ParentPlanSHA256 = strings.Repeat("b", 64)
			case "total-timeout":
				o.TotalTimeout = time.Hour
			case "email-repair":
				o.EmailKeyRepairProof = "foreign"
			case "helper-image":
				o.PostCleanupHelperImage = "foreign"
			case "controller-image":
				o.PostCleanupControllerImage = "foreign"
			case "preflight-confirm":
				o.Confirm = "video-cloud-dev"
			case "preflight-plan":
				o.PlanSHA256 = parent
			}
			err := validateOpenBaoFirstCreateOptions(o, parent)
			if (err == nil) != (mode == "original" || mode == "explicit-parent") {
				t.Fatal("explicit checkpoint scope was not enforced", err)
			}
		})
	}
}

// The production dispatcher must reject absent ordinary GO or source evidence
// before any native API call. Original plans, keys and parent bytes stay exact.
func TestOpenBaoFirstCreateEntryRequiresOrdinaryGOAndSourceProof(t *testing.T) {
	for _, mode := range []string{"missing-go", "invalid-source-binding", "missing-source", "foreign-parent", "failed-preflight"} {
		t.Run(mode, func(t *testing.T) {
			providerCfg, operator := createProviderTestFixture(t, "dev")
			mutations := createProviderTestAPI(t, nil)
			provider, err := buildEnvironmentCreateProviderPlan(t.Context(), providerCfg, operator)
			if err != nil {
				t.Fatal(err)
			}
			cfg, store, _, prior := createStateFixture(t, "dev")
			cfg.Values["DEPLOYMENT_ROLLOUT_TIMEOUT_SECONDS"] = "300"
			for key, value := range operator {
				if err := store.write(filepath.Join("operator/env", key), []byte(value), false); err != nil {
					t.Fatal(err)
				}
			}
			var plan environmentCreatePlan
			if err := json.Unmarshal(prior.Plan, &plan); err != nil {
				t.Fatal(err)
			}
			plan.OpenBaoFirst, plan.Provider = true, provider
			plan.ConfigurationSHA256, plan.OperatorSHA256 = deploymentplan.Digest(cfg), deploymentplan.Digest(operator)
			raw := mustProviderRecoveryJSON(plan)
			sha, err := environmentCreatePlanSHA256(raw)
			if err != nil {
				t.Fatal(err)
			}
			q := prior.Qualification
			q.PlanSHA256 = sha
			generation, err := invalidateEnvironmentPreflightProofWithToken(cfg)
			if err != nil {
				t.Fatal(err)
			}
			a, err := publishEnvironmentCreateArtifact(t.Context(), cfg, generation, raw, plan.OperatorSHA256, q, prior.ReleaseProofs, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			e, err := startEnvironmentCreateExecution(t.Context(), cfg, a, plan.OperatorSHA256, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			recordOpenBaoFirstTestTransport(t, cfg, store, e, lkeOpenBaoDNSNames(environmentCreateProviderValues(cfg)), "completed")
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			kube, err := yaml.Marshal(frozenKubernetesFixture(t))
			t.Setenv("RTK_CLOUD_CONFIG_ROOT", store.ConfigRoot)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.write("kube/kubeconfig.yaml", kube, false); err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(t.TempDir(), "native-calls")
			shim := filepath.Join(t.TempDir(), "kubectl")
			writeTestFile(t, shim, "#!/bin/sh\nprintf attempted > \"$RTK_ENTRY_NATIVE_CALLS\"\nexit 1\n")
			if err := os.Chmod(shim, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("RTK_CLOUD_KUBECTL", shim)
			t.Setenv("RTK_ENTRY_NATIVE_CALLS", calls)
			o := unifiedDeploymentOptions{Action: "create", Operation: "create", Environment: "dev", Confirm: plan.Stack, PlanSHA256: sha, Timeout: time.Hour}
			switch mode {
			case "missing-go":
				if err := invalidateEnvironmentPreflightProof(cfg); err != nil {
					t.Fatal(err)
				}
			case "invalid-source-binding":
				generation, err := invalidateEnvironmentPreflightProofWithToken(cfg)
				if err != nil {
					t.Fatal(err)
				}
				a, err = publishEnvironmentCreateArtifact(t.Context(), cfg, generation, raw, plan.OperatorSHA256, q, prior.ReleaseProofs, time.Now().UTC())
				if err != nil {
					t.Fatal(err)
				}
				// An invalid immutable artifact must be rejected even if the pointer's
				// outer digest was updated to match it.
				for i := range a.Qualification.Gates {
					if a.Qualification.Gates[i].ID == "deployment.create.bootstrap" {
						a.Qualification.Gates[i].EvidenceSHA256 = ""
					}
				}
				if err := os.WriteFile(filepath.Join(a.Directory, "artifact.json"), mustProviderRecoveryJSON(a), 0600); err != nil {
					t.Fatal(err)
				}
				active, err := readEnvironmentPreflightActive(store)
				if err != nil {
					t.Fatal(err)
				}
				active.ProofSHA256 = deploymentplan.Digest(a)
				if err := writeEnvironmentPreflightActive(store, active); err != nil {
					t.Fatal(err)
				}
				if err := store.write("deployment/create/preflight/active.json", mustProviderRecoveryJSON(active), true); err != nil {
					t.Fatal(err)
				}
			case "foreign-parent":
				o.ParentPlanSHA256 = strings.Repeat("e", 64)
			case "failed-preflight":
				o.Action = "preflight"
				o.Confirm = ""
				o.PlanSHA256 = ""
				if err := os.Remove(store.KubeconfigPath()); err != nil {
					t.Fatal(err)
				}
			}
			before := createBootstrapStateSnapshot(t, store.Root)
			var out bytes.Buffer
			report := unifiedDeploymentReport{Environment: "dev", Operation: "create", Decision: "NO-GO"}
			handled, err := tryUnifiedOpenBaoFirstCreate(t.Context(), cfg, o, &report, &out, io.Discard)
			if !handled || err == nil || report.Completed || report.Decision == "GO" || !strings.Contains(out.String(), "NO-GO environment=dev") {
				t.Fatal("dispatcher authorized incomplete evidence", handled, err, out.String())
			}
			if _, err := os.Lstat(calls); !os.IsNotExist(err) {
				t.Fatal("failed authorization reached native API", err)
			}
			if *mutations != 0 {
				t.Fatal("failed authorization mutated provider")
			}
			if mode == "failed-preflight" {
				active, err := readEnvironmentPreflightActive(store)
				if err != nil || active.Decision == "GO" {
					t.Fatal("failed qualification retained previous GO", err)
				}
				for name, bytes := range before {
					if strings.HasPrefix(name, "deployment/preflight/") || strings.HasPrefix(name, "deployment/create/preflight/") {
						continue
					}
					if createBootstrapStateSnapshot(t, store.Root)[name] != bytes {
						t.Fatal("failed preflight changed original material", name)
					}
				}
			} else {
				assertRecoveryContractReadOnly(t, store, before)
			}
		})
	}
}
