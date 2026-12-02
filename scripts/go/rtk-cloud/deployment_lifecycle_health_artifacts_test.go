package main

import "testing"

func TestIsolatedProviderHasExistingPrivateArtifactsForReadOnlyHealth(t *testing.T) {
	cfg, operator := createProviderTestFixture(t, "dev")
	cfg.Storage.ReleaseArtifacts = deploymentStorageTarget{Purpose: "release-artifacts", Bucket: "isolated-existing-artifacts", Region: cfg.Storage.RuntimeMedia.Region, Prefix: "releases"}
	operator["LINODE_TOKEN"] = "isolated-provider-token"
	operator["LINODE_ARTIFACT_OBJ_ACCESS_KEY_ID"] = "isolated-artifact-key"
	operator["LINODE_ARTIFACT_OBJ_SECRET_ACCESS_KEY"] = "isolated-artifact-secret"
	backend := newIsolatedFreshProvider(t, cfg, operator, []byte("isolated-kubeconfig"))
	checker := defaultDeploymentCredentialChecker().withCheckContext(t.Context())
	checker.linodeAPIRoot = backend.server.URL
	checker.client = backend.s3Server.Client()
	checker.readOnly = true
	if got := checker.checkResolvedArtifactStorage(cfg, operator); !got.Passed {
		t.Fatalf("existing private artifacts read failed: %s", got.Detail)
	}
	operator["LINODE_ARTIFACT_OBJ_SECRET_ACCESS_KEY"] = "foreign-secret"
	if got := checker.checkResolvedArtifactStorage(cfg, operator); got.Passed {
		t.Fatal("artifacts read accepted a foreign secret")
	}
}
