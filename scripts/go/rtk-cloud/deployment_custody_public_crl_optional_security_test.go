package main

import (
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestCustodyPublicCRLJobUsesOptionalPodSecurityContext(t *testing.T) {
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "identities", "PKI_STATE_LEASE_DURATION": "30s", "DEPLOYMENT_ROLLOUT_TIMEOUT_SECONDS": "30", "DEPLOYMENT_UPGRADE_WINDOW_SECONDS": "300"}}
	binding := &environmentCustodyBinding{Generation: strings.Repeat("a", 64), OpenBaoRootSHA256: strings.Repeat("b", 64), Owners: []environmentCustodyOwnerBinding{{ID: "video-cloud-logingester", Namespace: "video-cloud-dev-video-cloud", ServiceAccount: "video-cloud-logingester", StorageAliases: []string{"logingester-state"}}}}
	item, _, _ := maintenanceFixture(t, "dev", time.Now().UTC().Truncate(time.Second).Add(72*time.Hour))
	pin := deploymentplan.String(item.Issuer.Document["certificate_fingerprint_sha256"])
	ref, err := newEnvironmentCustodyPublicCRLReference(cfg, binding, binding.Owners[0].Namespace, "logingester-state", "/identity/crl/root.json", item.Issuer.Domain, item.Issuer.ID, pin)
	if err != nil {
		t.Fatal(err)
	}
	security := deploymentplan.Object{"runAsNonRoot": true, "runAsUser": float64(10001)}
	source := deploymentplan.Object{"containers": []any{deploymentplan.Object{"securityContext": security}}}
	job, err := environmentCustodyPublicCRLJob(cfg, binding, ref, source, "ghcr.io/fixture/native@sha256:"+strings.Repeat("d", 64), "", false)
	if err != nil {
		t.Fatalf("valid workload without pod-level security context was rejected: %v", err)
	}
	pod := environmentPKIPod(job)
	if _, ok := pod["securityContext"]; ok {
		t.Fatal("helper invented a pod-level security context")
	}
	containers := certIssuerObjectList(pod["containers"])
	if len(containers) != 1 || deploymentplan.Digest(deploymentplan.Map(containers[0])["securityContext"]) != deploymentplan.Digest(security) {
		t.Fatal("helper did not preserve the container security context")
	}
}
