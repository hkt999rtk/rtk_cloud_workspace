package main

import (
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Use the maintained API/logingester renderers and the same official compiler
// that freezes consecutive MQTT trust stages. No native Ready/ACK is modeled.
func TestIsolatedNativeBaselineMaintainedMQTTConsumerDefaults(t *testing.T) {
	cfg, store, release, snapshot := runtimeDependencyFixture(t, "dev")
	var definitions []deploymentplan.Definition
	err := withEnvironmentRenderInputs(cfg, store, release, snapshot, func(values map[string]string) error {
		for _, workload := range k8sWorkloads(values) {
			if workload.Name != "video-cloud-api" {
				continue
			}
			parsed, err := decodeEnvironmentCreateManifests(lkeDeploymentManifest(values, workload, nil))
			if err != nil {
				return err
			}
			definitions = append(definitions, parsed...)
		}
		for _, workload := range lkeVideoCloudAuxiliaryServices() {
			if workload.Name != "video-cloud-logingester" {
				continue
			}
			parsed, err := decodeEnvironmentCreateManifests(lkeVideoCloudAuxiliaryDeploymentManifest(values, workload))
			if err != nil {
				return err
			}
			definitions = append(definitions, parsed...)
		}
		return nil
	})
	if err != nil || len(definitions) != 2 {
		t.Fatal("maintained MQTT consumers unavailable", err, len(definitions))
	}
	inputs := deploymentplan.Inputs{Environment: "dev", Stack: "video-cloud-dev", Operation: "scoped", ConfigurationSHA256: "config", ReleaseSHA256: "release", BindingsSHA256: "bindings"}
	for _, definition := range definitions {
		t.Run(deploymentplan.ID(definition.Object), func(t *testing.T) {
			first, err := deploymentplan.Compile(inputs, []deploymentplan.Definition{definition}, nil)
			if err != nil {
				t.Fatal(err)
			}
			current := deploymentplan.Clone(first.Resources[0].Desired)
			deploymentplan.Map(current["metadata"])["uid"] = "original-owner"
			next := deploymentplan.Clone(current)
			template := deploymentplan.Map(deploymentplan.Map(next["spec"])["template"])
			meta := deploymentplan.Map(template["metadata"])
			if meta == nil {
				meta = deploymentplan.Object{}
				template["metadata"] = meta
			}
			annotations := deploymentplan.Map(meta["annotations"])
			if annotations == nil {
				annotations = deploymentplan.Object{}
				meta["annotations"] = annotations
			}
			annotations["rtk.realtek.com/pki-create-mqtt-bundle-sha256"] = deploymentplan.Digest("successor-bundle")
			frozen, err := deploymentplan.Compile(inputs, []deploymentplan.Definition{{Object: next, Phase: definition.Phase}}, []deploymentplan.Object{current})
			if err != nil {
				t.Fatal(err)
			}
			resource := frozen.Resources[0]
			if resource.Action != "update" || resource.UID != "original-owner" {
				t.Fatal("original successor update unavailable")
			}
			expected, observed := environmentPKIPod(resource.Baseline), environmentPKIPod(current)
			if deploymentplan.Digest(expected) == deploymentplan.Digest(observed) {
				t.Fatal("maintained omitted mount default regression no longer exercised")
			}
			originalExpected, originalObserved := deploymentplan.Digest(expected), deploymentplan.Digest(observed)
			if !isolatedNativePodSpecsEqual(expected, observed) {
				t.Fatal("official frozen baseline rejects its unchanged original native Pod")
			}
			if deploymentplan.Digest(expected) != originalExpected || deploymentplan.Digest(observed) != originalObserved {
				t.Fatal("comparison mutated original input")
			}
			for _, change := range []string{"image", "readonly", "mount-source", "env", "extra-container", "security-context"} {
				t.Run(change, func(t *testing.T) {
					changed := deploymentplan.Clone(observed)
					container := deploymentplan.Map(certIssuerObjectList(changed["containers"])[0])
					switch change {
					case "image":
						container["image"] = "foreign@sha256:other"
					case "readonly":
						mount := deploymentplan.Map(certIssuerObjectList(container["volumeMounts"])[0])
						mount["readOnly"] = mount["readOnly"] != true
					case "mount-source":
						deploymentplan.Map(certIssuerObjectList(container["volumeMounts"])[0])["name"] = "foreign-state"
					case "env":
						container["env"] = append(certIssuerObjectList(container["env"]), deploymentplan.Object{"name": "FOREIGN", "value": "injected"})
					case "extra-container":
						changed["containers"] = append(certIssuerObjectList(changed["containers"]), deploymentplan.Object{"name": "foreign", "image": "foreign"})
					case "security-context":
						changed["securityContext"] = deploymentplan.Object{"runAsUser": float64(0)}
					}
					if isolatedNativePodSpecsEqual(expected, changed) {
						t.Fatal("changed native Pod accepted")
					}
				})
			}
		})
	}
}
