package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedCustodyScopeComparesOwnerContent(t *testing.T) {
	scope := deploymentplan.Object{
		"schema":       "rtk.custody.bootstrap/v1",
		"environment":  "dev",
		"generation":   "generation",
		"mount":        "pki-state",
		"cas_required": true,
		"owners":       []environmentCustodyOwnerBinding{{ID: "account-manager", Namespace: "video-cloud-dev-account-manager", ServiceAccount: "account-manager", StorageAliases: []string{"original"}, Clients: []environmentCustodyClientBinding{{Subject: "service:account-manager", StatePath: "/state/client.json"}}, Servers: []environmentCustodyServerBinding{{Domain: "service", Name: "account-manager", StatePath: "/state/server.json", DNSNames: "account-manager"}}}},
	}
	raw, err := json.Marshal(scope)
	if err != nil {
		t.Fatal(err)
	}
	if !isolatedCustodyScopeMatches(raw, scope) {
		t.Fatal("identical owner content rejected after JSON round trip")
	}
	scope["mount"] = "different"
	if isolatedCustodyScopeMatches(raw, scope) {
		t.Fatal("changed owner scope was accepted")
	}
}

func TestIsolatedCustodyJobUsesMaintainedSidecarSecurity(t *testing.T) {
	ns := "video-cloud-dev-video-cloud"
	owner := environmentCustodyOwnerBinding{ID: "factoryenroll", Namespace: ns, ServiceAccount: "factoryenroll", StorageAliases: []string{"factory-state"}, Clients: []environmentCustodyClientBinding{{Subject: "service:factoryenroll", StatePath: "/state/client.json"}}}
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "identities", "PKI_STATE_LEASE_DURATION": "30s", "DEPLOYMENT_ROLLOUT_TIMEOUT_SECONDS": "120", "DEPLOYMENT_UPGRADE_WINDOW_SECONDS": "300"}}
	binding := &environmentCustodyBinding{Generation: strings.Repeat("a", 64), OpenBaoRootSHA256: strings.Repeat("b", 64), ServiceRootSHA256: strings.Repeat("c", 64), Owners: []environmentCustodyOwnerBinding{owner}}
	prefix := "dev/" + binding.Generation + "/" + owner.ID
	pod := deploymentplan.Object{"serviceAccountName": owner.ServiceAccount, "containers": []any{
		deploymentplan.Object{"name": "app"},
		deploymentplan.Object{"name": "pkimanagement", "securityContext": environmentCreateServiceContainerSecurity(), "env": environmentCreateEnv(map[string]string{"PKI_STATE_BACKEND": "openbao", "PKI_STATE_RECORD_PREFIX": prefix, "PKI_STATE_KV_MOUNT": "identities", "PKI_STATE_OPENBAO_ROLE": environmentCustodyRoleName(prefix), "PKI_ENVIRONMENT": "dev"})},
	}}
	workload := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": owner.ID, "namespace": ns}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": pod}}}
	_, sources, err := environmentCustodyAdmissionWorkloads(cfg, []deploymentplan.Object{workload})
	if err != nil {
		t.Fatal(err)
	}
	records, err := environmentCustodyAdmissionRecords(binding, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	image := "ghcr.io/fixture/native@sha256:" + strings.Repeat("d", 64)
	job, err := environmentCustodyAdmissionJob(cfg, binding, owner, sources[ns+"/"+owner.ID], image, "", environmentCustodyAdmissionBatch{ValidUntil: time.Now().UTC().Add(time.Minute), Records: records})
	if err != nil {
		t.Fatal(err)
	}
	if !isolatedCustodyWorkloadRecipeMatches(cfg, binding, job, workload, image, "") {
		t.Fatal("original sidecar-derived health job rejected")
	}
	changed := deploymentplan.Clone(job)
	deploymentplan.Map(changed["metadata"])["namespace"] = "video-cloud-dev-other"
	if isolatedCustodyWorkloadRecipeMatches(cfg, binding, changed, workload, image, "") {
		t.Fatal("foreign owner namespace accepted")
	}
}
