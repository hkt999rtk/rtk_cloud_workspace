package main

import (
	"encoding/base64"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestCoreAPIEnvironmentCatalog(t *testing.T) {
	for _, environment := range []string{"staging", "dev"} {
		t.Run(environment, func(t *testing.T) {
			env, bindings, release := completeEnvironmentRenderFixture(environment)
			bindings.IngressAdmission = &environmentAdmissionBinding{SecretName: "ingress-nginx-admission", CABundle: base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))}
			defer installAllCredentialEnvironment(env)()
			other := map[string]string{"dev": "staging", "staging": "dev"}[environment]
			t.Setenv("VIDEO_CLOUD_ENV", other)
			defs, err := renderEnvironmentResources(env, bindings, release)
			if err != nil {
				t.Fatal(err)
			}
			original := mqttFoundationTarget(defs, "Deployment", "video-cloud-api")
			if got := mqttFoundationEnv(managedNamedField(environmentPKIPod(original)["containers"], "app"), "VIDEO_CLOUD_ENV"); got != environment {
				t.Fatal("wrong selected environment", got)
			}
			for _, mode := range []string{"missing", "foreign", "duplicate", "from", "namespace", "pki", "missing-app"} {
				t.Run(mode, func(t *testing.T) {
					obj := deploymentplan.Clone(original)
					app := managedNamedField(environmentPKIPod(obj)["containers"], "app")
					v := managedNamedField(app["env"], "VIDEO_CLOUD_ENV")
					switch mode {
					case "missing":
						v["name"] = "MISSING"
					case "foreign":
						v["value"] = other
					case "duplicate":
						app["env"] = append(certIssuerObjectList(app["env"]), v)
					case "from":
						v["valueFrom"] = deploymentplan.Object{"fieldRef": deploymentplan.Object{"fieldPath": "metadata.namespace"}}
					case "namespace":
						deploymentplan.Map(obj["metadata"])["namespace"] = "video-cloud-" + other + "-video-cloud"
					case "pki":
						app["env"] = mergeEnvironmentNamedFields(app["env"], environmentCreateEnv(map[string]string{"PKI_ENVIRONMENT": other}))
					case "missing-app":
						app["name"] = "another"
					}
					if validateCoreAPIEnvironment(environment, []deploymentplan.Definition{{Object: obj}}) == nil {
						t.Fatal("accepted", mode)
					}
				})
			}
		})
	}
}
