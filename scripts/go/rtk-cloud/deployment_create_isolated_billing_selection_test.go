package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedNativeBillingReleaseSelection(t *testing.T) {
	image, err := isolatedNativeBillingRelease("rtk_billing", "ff166d4effd30e6903c333e83e3d3a1333156c6b")
	if err != nil || image != "ghcr.io/hkt999rtk/rtk_billing/billing-twd@sha256:6e6f6ab2aacf2d2480a83051e764cc59aa95fb925e4727b6f37e01818b37f405" {
		t.Fatalf("native Billing fixture not selected: %q %v", image, err)
	}
	if _, err := isolatedNativeBillingRelease("rtk_billing", "0000000000000000000000000000000000000000"); err == nil {
		t.Fatal("accepted Billing image with a different source revision")
	}
	if image, err := isolatedNativeBillingRelease("unrelated", ""); err != nil || image != "" {
		t.Fatal("unrelated source was assigned the Billing fixture")
	}
}

func TestIsolatedNativeBillingFixtureOCI(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_BILLING") != "1" {
		t.Skip("explicit native Billing migration fixture required")
	}
	metadata := map[string][]byte{}
	if err := isolatedReadPublicOCIMetadata(os.Getenv("RTK_TEST_FOUNDATION_OCI_INPUT_DIR"), isolatedBillingNativeImage, metadata); err != nil {
		t.Fatal("Billing OCI fixture cannot be read", err)
	}
	repository, digest, _ := strings.Cut(isolatedBillingNativeImage, "@")
	publication := isolatedPublicationInput{Images: map[string]string{repository: digest}}
	if err := validateIsolatedRuntimeOCIInputs([]isolatedPublicationInput{publication}, nil, metadata); err != nil {
		t.Fatal("complete native Billing OCI fixture required", err)
	}
}

// TestIsolatedNativeBillingMigration runs the exact rendered Billing owner Job
// against a disposable real PostgreSQL instance, before the long shell flow.
func TestIsolatedNativeBillingMigration(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_BILLING") != "1" {
		t.Skip("explicit native Billing migration fixture required")
	}
	root, err := workspaceRoot()
	if err != nil {
		t.Fatal(err)
	}
	revision, err := exec.Command("git", "-C", filepath.Join(root, "repos/rtk_billing"), "rev-parse", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(revision)) != isolatedBillingNativeRevision {
		t.Fatal("Billing source revision does not match native fixture")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	actual, err := (&isolatedDeploymentRuntime{docker: docker}).imageConfig(t.Context(), isolatedBillingNativeImage)
	if err != nil || actual == "" {
		t.Fatal("native Billing image is unavailable", err)
	}
	postgresImage := os.Getenv("RTK_TEST_POSTGRES_IMAGE")
	if !immutableEnvironmentImage.MatchString(postgresImage) {
		t.Fatal("immutable PostgreSQL fixture required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	tmp := t.TempDir()
	if err := os.Chmod(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-billing-fixture-" + hex.EncodeToString(nonce[:])
	networkRaw, err := exec.CommandContext(ctx, docker, "network", "create", "--label", "rtk.test.owner="+owner, owner).Output()
	if err != nil {
		t.Fatal("isolated network creation failed", err)
	}
	network := strings.TrimSpace(string(networkRaw))
	t.Cleanup(func() { _ = exec.Command(docker, "network", "rm", network).Run() })
	password := hex.EncodeToString(nonce[:])
	envFile := filepath.Join(tmp, "postgres.env")
	if err := os.WriteFile(envFile, []byte("POSTGRES_USER=postgres\nPOSTGRES_DB=rtk_billing\nPOSTGRES_PASSWORD="+password+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := "postgresql.video-cloud-dev-platform.svc"
	id, err := exec.CommandContext(ctx, docker, "run", "--detach", "--rm", "--pull=never", "--name", owner, "--label", "rtk.test.owner="+owner, "--network", network, "--network-alias", alias, "--tmpfs", "/var/lib/postgresql/data:rw,size=256m", "--env-file", envFile, postgresImage).Output()
	_ = os.Remove(envFile)
	if err != nil {
		t.Fatal("isolated PostgreSQL startup failed", err)
	}
	postgres := strings.TrimSpace(string(id))
	t.Cleanup(func() { _ = exec.Command(docker, "rm", "--force", "--volumes", postgres).Run() })
	ready := false
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if exec.CommandContext(ctx, docker, "exec", postgres, "pg_isready", "-U", "postgres", "-d", "rtk_billing").Run() == nil {
			ready = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ready {
		t.Fatal("isolated PostgreSQL not ready")
	}
	image := environmentReleaseImage{Reference: isolatedBillingNativeImage, SourceRevision: isolatedBillingNativeRevision}
	job := environmentBillingSchemaJob("dev", "video-cloud-dev", image).Object
	pod := environmentPKIPod(job)
	container := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
	manager := &isolatedDeploymentRuntime{docker: docker, c: &isolatedOpenBaoFirstController{foundationOwner: owner}}
	resolvedPod, resolvedContainer, err := manager.resolvedSecurity(ctx, pod, container)
	if err != nil {
		t.Fatal("complete lifecycle native Job cannot resolve the Billing image user", err)
	}
	security, _, err := isolatedNativeJobSecurity(resolvedPod, resolvedContainer)
	if err != nil || len(security) < 2 || security[0] != "--user" || security[1] != "65532:65532" {
		t.Fatal("complete lifecycle native Job changed the Billing image user", security, err)
	}
	secrets := map[string]map[string]string{"billing-runtime": {"DATABASE_URL": "postgres://postgres:" + password + "@" + alias + ":5432/rtk_billing?sslmode=disable"}}
	code, err := runIsolatedMigrationJob(ctx, docker, tmp, network, owner, job, map[string]bool{isolatedBillingNativeImage: true}, secrets, filepath.Join(tmp, "billing-migration.log"))
	if err != nil || code != 0 {
		data, _ := os.ReadFile(filepath.Join(tmp, "billing-migration.log"))
		t.Fatalf("native Billing migration failed: exit=%d error=%v; output=%s", code, err, data)
	}
	out, err := exec.CommandContext(ctx, docker, "exec", postgres, "psql", "-X", "-A", "-t", "-U", "postgres", "-d", "rtk_billing", "-c", "SELECT version FROM public.schema_migrations ORDER BY version").Output()
	if err != nil {
		t.Fatal("native Billing migration did not record PostgreSQL schema versions", err)
	}
	versions, err := environmentReleaseSchemaVersions(ctx, deploymentConfig{Workspace: root}, lkeServiceImageSource{Key: "billing", RepoPath: "repos/rtk_billing"}, image)
	if err != nil || len(versions) == 0 || strings.Join(versions, "\n") != strings.TrimSpace(string(out)) {
		t.Fatal("native Billing migration versions differ from the selected source", err)
	}
}
