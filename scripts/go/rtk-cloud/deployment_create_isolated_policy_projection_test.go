package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This is the full flow's actual selected configuration, joined to the actual
// maintained bootstrap producers and the ordinary OpenBao custody renderer.
// Assigned API UIDs remain synthetic observation inputs, not native PKI proof.
func TestIsolatedFreshConfigurationReachesPermanentControllerRenderer(t *testing.T) {
	root, err := workspaceRoot()
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := readStrictEnv(filepath.Join(root, "cloud_deploy/architectures/kubernetes/architecture.env"))
	if err != nil {
		t.Fatal(err)
	}
	workspace := writeDeploymentFixture(t, "dev", "lke")
	selected := isolatedFreshDeploymentConfiguration(t, workspace, baseline, map[string][]byte{})
	for key, value := range baseline {
		if environmentControllerPolicySetting(key) && value != "" && selected.Values[key] == "" {
			t.Errorf("fresh fixture omitted selected maintained controller policy %s", key)
		}
	}
	checkFreshPermanentControllerRenderer(t, selected)
}

func TestStagingFreshPermanentControllerRenderer(t *testing.T) {
	makeIsolatedTestSecretStore(t, "staging")
	selected, err := resolveDeploymentConfig(mustWorkspaceRoot(t), "staging", "")
	if err != nil {
		t.Fatal(err)
	}
	selected.RuntimeRoot = t.TempDir()
	checkFreshPermanentControllerRenderer(t, selected)
}

func checkFreshPermanentControllerRenderer(t *testing.T, selected deploymentConfig) {
	t.Helper()
	before := deploymentplan.Digest(selected)
	cfg, _, release, runtime, _, original := createdNativeInventoryFixtureWithConfiguration(t, selected.Environment, &selected, true)
	if deploymentplan.Digest(selected) != before || deploymentplan.Digest(cfg) != before {
		t.Fatal("native inventory fixture changed selected fresh configuration")
	}
	live := make([]deploymentplan.Object, 0, len(original))
	for _, d := range original {
		live = append(live, d.Object)
	}
	bindings, err := observeEnvironmentBindings(cfg.Environment, release, live)
	if err != nil {
		t.Fatal("original created inventory cannot be observed", err)
	}
	bindings.Custody = runtime.Custody
	store := runtime.Backend.Store
	operator, err := store.readOperator()
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := environmentRuntimeSecretSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := environmentDeploymentSnapshot{Operator: operator, Secrets: secrets}
	if err := readEnvironmentCreateStorageRenderSnapshot(cfg, store, &snapshot); err != nil {
		t.Fatal(err)
	}
	var target, runtimeDependencies []deploymentplan.Definition
	err = withEnvironmentRenderInputs(cfg, store, release, snapshot, func(values map[string]string) error {
		controller := deploymentplan.Clone(createRecipeObject(t, original, "Deployment/"+release.Stack+"-video-cloud/pki-controller"))
		if err := applyEnvironmentControllerPolicy(values, controller); err != nil {
			t.Error("actual fresh configuration cannot qualify permanent controller policy", err)
		}
		var err error
		target, err = renderEnvironmentResources(values, bindings, release)
		if err == nil {
			runtimeDependencies, err = renderEnvironmentRuntimeDependencyDefinitions(values, snapshot.Secrets, snapshot.Operator)
			target = append(target, runtimeDependencies...)
		}
		return err
	})
	if err != nil {
		t.Fatal("actual fresh configuration cannot render post-bootstrap normal target", err)
	}
	if cfg.Environment == "staging" {
		if runtime.Custody == nil || len(runtime.Custody.Owners) != 14 {
			t.Fatal("missing staging owners")
		}
		for _, owner := range runtime.Custody.Owners {
			id := "Deployment/" + owner.Namespace + "/" + owner.ID
			o := createRecipeObject(t, target, id)
			if deploymentplan.Map(o["spec"])["replicas"] != float64(1) || environmentPKIPod(o)["serviceAccountName"] != owner.ServiceAccount {
				t.Errorf("%s must have one writer using its own service account", id)
			}
		}
	}
	controller := createRecipeObject(t, target, "Deployment/"+release.Stack+"-video-cloud/pki-controller")
	policyContainer := managedNamedField(environmentPKIPod(controller)["containers"], "pki-controller")
	for _, domain := range []string{"device", "app", "service", "mqtt", "openbao_tls"} {
		key := "PKI_REQUIRED_CONSUMERS_" + strings.ToUpper(domain)
		want := selected.Values[key]
		if domain == "service" {
			ids, err := managedTransportServiceConsumerIDs(strings.Split(want, ","))
			if err != nil {
				t.Fatal(err)
			}
			want = strings.Join(ids, ",")
		}
		if got := mqttFoundationEnv(policyContainer, key); got != want {
			t.Errorf("normal Controller policy changed %s: got=%s want=%s", key, got, want)
		}
	}
	brokerObject := createRecipeObject(t, target, "Deployment/"+release.Stack+"-video-cloud/mqtt-pki")
	brokerContainer := managedNamedField(environmentPKIPod(brokerObject)["containers"], "pkibroker")
	if mqttFoundationEnv(policyContainer, "PKI_ENVIRONMENT") != cfg.Environment || mqttFoundationEnv(brokerContainer, "PKI_ENVIRONMENT") != cfg.Environment {
		t.Fatal("normal Controller and broker lost their original PKI environment scope")
	}
	controllerOrigin := mqttFoundationEnv(brokerContainer, "PKI_BROKER_PKI_CONTROLLER_URL")
	if controllerOrigin == "" {
		t.Fatal("normal broker lost its original Controller origin")
	}
	for _, key := range []string{"PKI_BROKER_IDENTITY_PKI_CONTROLLER_URL", "PKI_BROKER_IDENTITY_RENEWAL_PKI_CONTROLLER_URL"} {
		if mqttFoundationEnv(brokerContainer, key) != controllerOrigin {
			t.Errorf("normal broker trust policy moved away from its original Controller: %s", key)
		}
	}
	for _, id := range []string{"Deployment/" + release.Stack + "-video-cloud/pki-controller", "Deployment/" + release.Stack + "-video-cloud/certissuer", "Deployment/" + release.Stack + "-video-cloud/mqtt-pki", "Deployment/" + release.Stack + "-account-manager/account-manager", "StatefulSet/" + release.Stack + "-secrets/openbao"} {
		object := createRecipeObject(t, target, id)
		if environmentPKIPod(object) == nil {
			t.Fatal("normal target lost selected native owner", id)
		}
	}
	target, err = bindEnvironmentRuntimeDependencyOwners(target, runtimeDependencies, live, bindings.Owners)
	if err != nil {
		t.Fatal("actual fresh target cannot bind canonical runtime dependency owners", err)
	}
	target, err = bindRetainedEnvironmentDependencies(target, live, bindings)
	if err != nil {
		t.Fatal("actual fresh target cannot bind original lifecycle dependencies", err)
	}
	_, err = deploymentplan.Compile(deploymentplan.Inputs{Environment: cfg.Environment, Stack: release.Stack, Operation: "create", ConfigurationSHA256: snapshot.Digest(cfg), ReleaseSHA256: deploymentplan.Digest(release), BindingsSHA256: deploymentplan.Digest(bindings)}, target, live, bindings.Owners)
	if err != nil {
		t.Fatal("actual fresh normal target cannot compile its complete dependency graph", err)
	}
	// Exercise the same final native Pod environment boundary as the complete
	// script flow, including every container and init container, before a long
	// fresh-create attempt. No environment values or Secret contents are logged.
	inventory := map[string]deploymentplan.Object{}
	for _, object := range live {
		inventory[deploymentplan.ID(object)] = deploymentplan.Clone(object)
	}
	for _, definition := range target {
		inventory[deploymentplan.ID(definition.Object)] = deploymentplan.Clone(definition.Object)
	}
	// This render-only fixture has not executed native secret producers. Fill
	// only absent referenced keys in cloned synthetic objects so the test
	// checks environment semantics, never claims actual secrets exist.
	for _, object := range inventory {
		pod := environmentPKIPod(object)
		if pod == nil {
			continue
		}
		ns := deploymentplan.String(deploymentplan.Map(object["metadata"])["namespace"])
		for _, raw := range append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...) {
			for _, rawEnv := range certIssuerObjectList(deploymentplan.Map(raw)["env"]) {
				ref := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(rawEnv)["valueFrom"])["secretKeyRef"])
				if len(ref) == 0 {
					continue
				}
				secret := inventory["Secret/"+ns+"/"+deploymentplan.String(ref["name"])]
				if secret == nil {
					continue
				}
				key := deploymentplan.String(ref["key"])
				if deploymentplan.Map(secret["data"])[key] == nil && deploymentplan.Map(secret["stringData"])[key] == nil {
					if secret["stringData"] == nil {
						secret["stringData"] = deploymentplan.Object{}
					}
					deploymentplan.Map(secret["stringData"])[key] = "isolated-render-fixture"
				}
			}
		}
	}
	nativeImages := map[string]bool{}
	for _, role := range []string{"LKE_VIDEO_CLOUD_IMAGE", "LKE_ACCOUNT_MANAGER_IMAGE", "LKE_MQTT_IMAGE", "LKE_MQTT_PKI_IMAGE", "LKE_OPENBAO_IMAGE", "LKE_OPENBAO_PKI_IMAGE"} {
		if image := release.Images[role].Reference; image != "" {
			nativeImages[image] = true
		}
	}
	objects, volumeRoot := t.TempDir(), t.TempDir()
	if os.Chmod(objects, 0700) != nil || os.Chmod(volumeRoot, 0700) != nil {
		t.Fatal("private render model directories unavailable")
	}
	claims := newIsolatedClaimController(t, objects, volumeRoot, release.Stack, "synthetic-render-only")
	model := newIsolatedKubernetesWorkloadModel(t, cfg, release, objects, claims)
	nativeOwners := 0
	for _, definition := range target {
		object := definition.Object
		if object["kind"] != "Deployment" && object["kind"] != "StatefulSet" {
			continue
		}
		pod := environmentPKIPod(object)
		selectedNative := false
		for _, raw := range certIssuerObjectList(pod["containers"]) {
			if nativeImages[deploymentplan.String(deploymentplan.Map(raw)["image"])] {
				selectedNative = true
			}
		}
		if !selectedNative {
			continue
		}
		nativeOwners++
		id := deploymentplan.ID(object)
		if err := isolatedNativeDeploymentContract(object, release); err != nil {
			modeled, exists := model.targets[id]
			if !exists || model.validate(object, modeled) != nil {
				t.Errorf("final selected owner is unsupported by native and modeled rollout: %s replicas=%v: %v", id, deploymentplan.Map(object["spec"])["replicas"], err)
			}
		}
		if pod == nil {
			t.Fatal("missing selected native final Pod", id)
		}
		ns := deploymentplan.String(deploymentplan.Map(object["metadata"])["namespace"])
		for _, raw := range append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...) {
			container := deploymentplan.Map(raw)
			if _, err := isolatedDeploymentEnvironment(container, ns, "native-fixture-pod", "127.0.0.1", inventory, "22222222-2222-4222-8222-222222222222"); err != nil {
				t.Errorf("final native Pod environment unsupported: %s container=%s: %v", id, deploymentplan.String(container["name"]), err)
			}
		}
	}
	if nativeOwners < 9 {
		t.Fatal("full catalog omitted native owners from environment validation", nativeOwners)
	}
	if deploymentplan.Digest(selected) != before {
		t.Fatal("rendering changed selected maintained configuration")
	}
}
