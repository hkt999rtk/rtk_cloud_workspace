package main

import (
	"context"
	"path/filepath"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestManagedMQTTResourcesFollowEnvironmentForCreateAndUpgrade(t *testing.T) {
	for _, tc := range []struct{ name, cpu, memory, limit string }{
		{"explicit", "250m", "768Mi", "2Gi"},
		{"no-limit", "100m", "128Mi", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, p, release, runtime, service, roots, intermediates, _ := createApplicationFinalizeFixture(t, "dev")
			cfg.Values["MQTT_REQUEST_CPU"], cfg.Values["MQTT_REQUEST_MEMORY"], cfg.Values["MQTT_LIMIT_MEMORY"] = tc.cpu, tc.memory, tc.limit
			defs, err := renderEnvironmentCreateTransportDefinitions(context.Background(), cfg, p, runtime, service, roots, intermediates, release)
			if err != nil {
				t.Fatal(err)
			}
			created := createRecipeObject(t, defs, "Deployment/"+p.Stack+"-video-cloud/mqtt-pki")
			env := environmentCreateProviderValues(cfg)
			upgraded, err := renderManagedEnvironmentComponent(env, environmentPodBindings{Kind: "Deployment", NamespaceSuffix: "video-cloud", Name: "mqtt-pki", Component: "managed-mqtt", Containers: []environmentContainerBindings{{Name: "mqtt"}, {Name: "pkibroker"}}})
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range []deploymentplan.Object{created, upgraded} {
				c := managedNamedField(environmentPKIPod(o)["containers"], "mqtt")
				r := deploymentplan.Map(c["resources"])
				req := deploymentplan.Map(r["requests"])
				limit := deploymentplan.Map(r["limits"])
				if req["cpu"] != tc.cpu || req["memory"] != tc.memory {
					t.Fatalf("MQTT requests differ from environment: %#v", req)
				}
				if tc.limit == "" && limit["memory"] != nil || tc.limit != "" && limit["memory"] != tc.limit {
					t.Fatalf("MQTT limit differs from environment: %#v", limit)
				}
			}
		})
	}
	if !architectureKeySet()["MQTT_LIMIT_MEMORY"] {
		t.Fatal("environment cannot configure MQTT memory limit")
	}
}

func TestManagedMQTTMemoryLimitIsConfigurableByEnvironment(t *testing.T) {
	root, err := workspaceRoot()
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := readStrictEnv(filepath.Join(root, "cloud_deploy", "architectures", "kubernetes", "workloads.env"))
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := defaults["MQTT_LIMIT_MEMORY"]; !ok || value != "" {
		t.Fatal("managed MQTT needs an optional empty default so environment overrides can select a limit")
	}
	workspace := writeDeploymentFixture(t, "staging", "lke")
	appendFile(t, filepath.Join(workspace, "cloud_deploy", "architectures", "kubernetes", "workloads.env"), "MQTT_LIMIT_MEMORY=\n")
	writeTestFile(t, filepath.Join(workspace, "cloud_env", "staging", "overrides", "architecture.env"), "MQTT_LIMIT_MEMORY=1536Mi\n")
	cfg, err := resolveDeploymentConfig(workspace, "staging", "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Values["MQTT_LIMIT_MEMORY"] != "1536Mi" {
		t.Fatalf("selected limit = %q", cfg.Values["MQTT_LIMIT_MEMORY"])
	}
}
