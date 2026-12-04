package main

import (
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Preserve the inputs of discovery, not private runtime configuration. Without
// these paths, a failure after fixture teardown cannot distinguish a changed
// Pod from a mismatch with the original enrollment purpose.
func isolatedCustodyDiscoveryObject(object deploymentplan.Object) deploymentplan.Object {
	kind := deploymentplan.String(object["kind"])
	if kind != "Pod" && kind != "Deployment" && kind != "ReplicaSet" {
		return nil
	}
	metadata := deploymentplan.Map(object["metadata"])
	publicMetadata := deploymentplan.Object{}
	for _, key := range []string{"name", "namespace", "uid", "ownerReferences", "deletionTimestamp"} {
		if value, ok := metadata[key]; ok {
			publicMetadata[key] = value
		}
	}
	pod := environmentPKIPod(object)
	if kind == "Pod" {
		pod = deploymentplan.Map(object["spec"])
	}
	view := deploymentplan.Object{"serviceAccountName": pod["serviceAccountName"], "volumes": pod["volumes"]}
	var containers []any
	for _, raw := range certIssuerObjectList(pod["containers"]) {
		c := deploymentplan.Map(raw)
		if mqttFoundationEnv(c, "PKI_STATE_BACKEND") != "openbao" {
			continue
		}
		var env []any
		for _, rawEnv := range certIssuerObjectList(c["env"]) {
			e := deploymentplan.Map(rawEnv)
			name, value := deploymentplan.String(e["name"]), deploymentplan.String(e["value"])
			scope := name == "PKI_STATE_BACKEND" || name == "PKI_STATE_RECORD_PREFIX" || name == "PKI_STATE_KV_MOUNT" || name == "PKI_STATE_OPENBAO_ROLE" || name == "PKI_ENVIRONMENT"
			identityPath := strings.HasSuffix(name, "_IDENTITY_STATE") && filepath.IsAbs(value) && filepath.Clean(value) == value && !strings.ContainsAny(value, "\x00\r\n\\")
			if scope || identityPath {
				env = append(env, deploymentplan.Clone(e))
			}
		}
		containers = append(containers, deploymentplan.Object{"name": c["name"], "env": env, "volumeMounts": c["volumeMounts"], "source_sha256": deploymentplan.Digest(c)})
	}
	view["containers"] = containers
	return deploymentplan.Object{"kind": kind, "metadata": publicMetadata, "pod": view}
}

func TestIsolatedCustodyDiscoveryEvidenceOmitsPrivateInputs(t *testing.T) {
	object := deploymentplan.Object{"kind": "Pod", "metadata": deploymentplan.Object{"name": "original", "uid": "original", "annotations": deploymentplan.Object{"private": "PRIVATE_SENTINEL"}}, "spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "pkimanagement", "env": environmentCreateEnv(map[string]string{"PKI_STATE_BACKEND": "openbao", "PKI_MANAGEMENT_IDENTITY_STATE": "/identity/private/client.json", "SECRET_TOKEN": "PRIVATE_SENTINEL"}), "args": []any{"PRIVATE_SENTINEL"}}}}}
	view := isolatedCustodyDiscoveryObject(object)
	body := string(mustProviderRecoveryJSON(view))
	if strings.Contains(body, "PRIVATE_SENTINEL") || !strings.Contains(body, "/identity/private/client.json") || !strings.Contains(body, "source_sha256") {
		t.Fatal("discovery snapshot lost its paths or retained private process inputs")
	}
	if isolatedCustodyDiscoveryObject(deploymentplan.Object{"kind": "Secret", "data": deploymentplan.Object{"key": "PRIVATE_SENTINEL"}}) != nil {
		t.Fatal("Secret entered discovery diagnostics")
	}
}
