package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// This is a native-client compatibility check only. Its explicitly selected
// OpenBao dev server owns no deployment generation, identity, receipt or policy.
// The only network is a uniquely labelled Docker internal network.
func TestIsolatedNativeOpenBaoKubernetesAuth(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_OPENBAO_AUTH") != "1" {
		t.Skip("explicit isolated native OpenBao Kubernetes auth check required")
	}
	const image = "quay.io/openbao/openbao:2.5.4@sha256:436eaf9778cad75507ff70ea26ace30dcbe15606e619ac3823495663d7f7c115"
	const imageConfig = "sha256:5cdbfe3c85e965315cd3220d2836b8d54b55f95715c551a46e233e0e6e6c9b03"
	const reviewerNS, workloadNS = "native-auth-secrets", "native-auth-video-cloud"
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("native auth Docker unavailable")
	}
	root, err := os.MkdirTemp("", "rtk-native-openbao-auth-")
	if err != nil || os.Chmod(root, 0700) != nil {
		t.Fatal("private native auth fixture root unavailable")
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log("private native auth diagnostics retained at", root)
		} else {
			_ = os.RemoveAll(root)
		}
	})
	objects, projection := filepath.Join(root, "objects"), filepath.Join(root, "projection")
	for _, dir := range []string{objects, projection} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string, value []byte) {
		t.Helper()
		if err := os.WriteFile(path, value, 0600); err != nil {
			t.Fatal("private native auth fixture write failed")
		}
	}
	object := func(kind, namespace, name, uid string, fields map[string]any) {
		t.Helper()
		if fields == nil {
			fields = make(map[string]any)
		}
		fields["kind"] = kind
		fields["metadata"] = map[string]any{"name": name, "namespace": namespace, "uid": uid}
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(objects, kind+"_"+namespace+"_"+name+".json"), raw)
	}
	for _, namespace := range []string{reviewerNS, workloadNS} {
		object("Namespace", "", namespace, "namespace-"+namespace, nil)
	}
	object("ServiceAccount", reviewerNS, "openbao", "native-reviewer-owner", nil)
	for _, account := range []string{"certissuer", "pki-controller"} {
		object("ServiceAccount", workloadNS, account, "native-"+account+"-owner", nil)
	}
	object("ClusterRoleBinding", "", "native-reviewer", "native-reviewer-binding", map[string]any{"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "system:auth-delegator"}, "subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "openbao", "namespace": reviewerNS}}})
	api := newIsolatedKubernetesAPI(t, objects)
	if err := api.PrepareDockerBinary(t.Context()); err != nil {
		t.Fatal("native auth API fixture preparation failed", err)
	}
	reviewer, err := api.ServiceAccountToken(reviewerNS, "openbao", "native-reviewer-owner", isolatedKubernetesAPIAudience)
	if err != nil {
		t.Fatal("native reviewer token mint failed")
	}
	write(filepath.Join(projection, "token"), []byte(reviewer))
	write(filepath.Join(projection, "ca.crt"), api.CAPEM)
	write(filepath.Join(projection, "namespace"), []byte(reviewerNS))
	for _, account := range []string{"certissuer", "pki-controller"} {
		token, err := api.ServiceAccountToken(workloadNS, account, "native-"+account+"-owner", "openbao")
		if err != nil {
			t.Fatal("native workload token mint failed")
		}
		write(filepath.Join(root, account+".jwt"), []byte(token))
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-native-auth-" + hex.EncodeToString(nonce[:])
	write(filepath.Join(root, "root-token"), []byte(hex.EncodeToString(nonce[:])))
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, docker, "image", "inspect", "--format", "{{.Id}}|{{.Os}}/{{.Architecture}}", image).Output()
	if err != nil || strings.TrimSpace(string(raw)) != imageConfig+"|linux/amd64" {
		t.Fatal("exact cached OpenBao 2.5.4 image unavailable")
	}
	raw, err = exec.CommandContext(ctx, docker, "network", "create", "--internal", "--label", "rtk.test.owner="+owner, owner).Output()
	network := strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(network) {
		t.Fatal("owned native auth internal network unavailable")
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		if raw, err := exec.CommandContext(cleanCtx, docker, "network", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}|{{.Internal}}`, network).Output(); err == nil && strings.TrimSpace(string(raw)) == owner+"|true" {
			_ = exec.CommandContext(cleanCtx, docker, "network", "rm", network).Run()
		}
	})
	apiCID, err := api.StartDocker(ctx, docker, network, owner, isolatedPKINativeImage)
	if err != nil {
		t.Fatal("native auth Kubernetes API startup failed", err)
	}
	server := `export BAO_DEV_ROOT_TOKEN_ID="$(cat /fixture/root-token)"; exec bao server -dev -dev-listen-address=127.0.0.1:8200 -log-level=debug`
	args := []string{"run", "--detach", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", network, "--read-only", "--user", "0:0", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--tmpfs", "/tmp:rw,size=16m", "--tmpfs", "/root:rw,size=1m,mode=0700", "--mount", "type=bind,src=" + root + ",dst=/fixture,readonly", "--mount", "type=bind,src=" + projection + ",dst=/var/run/secrets/kubernetes.io/serviceaccount,readonly", "--entrypoint", "/bin/sh", image, "-ec", server}
	raw, err = exec.CommandContext(ctx, docker, args...).Output()
	baoCID := strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(baoCID) {
		t.Fatal("native OpenBao auth server startup failed")
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		if raw, err := exec.CommandContext(cleanCtx, docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, baoCID).Output(); err == nil && strings.TrimSpace(string(raw)) == owner+"|"+network {
			_ = exec.CommandContext(cleanCtx, docker, "rm", "--force", baoCID).Run()
		}
	})
	defer func() {
		if !t.Failed() {
			return
		}
		logCtx, logCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer logCancel()
		for name, id := range map[string]string{"openbao": baoCID, "kubernetes": apiCID} {
			logs, _ := exec.CommandContext(logCtx, docker, "logs", id).CombinedOutput()
			_ = os.WriteFile(filepath.Join(root, name+".private.log"), logs, 0600)
		}
	}()
	invoke := func(stage, command string, input []byte) ([]byte, error) {
		check, err := exec.CommandContext(ctx, docker, "inspect", "--format", `{{.Id}}|{{.Image}}|{{.State.Running}}|{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, baoCID).Output()
		if err != nil || strings.TrimSpace(string(check)) != baoCID+"|"+imageConfig+"|true|"+owner+"|"+network {
			return nil, errors.New("original native OpenBao owner unavailable")
		}
		cmd := exec.CommandContext(ctx, docker, "exec", "-i", baoCID, "/bin/sh", "-ec", `export BAO_ADDR=http://127.0.0.1:8200; export BAO_TOKEN="$(cat /fixture/root-token)"; `+command)
		cmd.Stdin = bytes.NewReader(input)
		output, err := cmd.CombinedOutput()
		write(filepath.Join(root, stage+".private.log"), output)
		return output, err
	}
	ready := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		if _, err := invoke("status", "bao status -format=json", nil); err == nil {
			ready = true
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("native OpenBao auth startup interrupted")
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !ready {
		t.Fatal("native OpenBao dev fixture did not become available")
	}
	for _, setup := range []struct{ stage, command, input string }{
		{"auth-enable", "bao auth enable kubernetes", ""},
		{"auth-config", "bao write auth/kubernetes/config kubernetes_host=https://kubernetes.default.svc:443 kubernetes_ca_cert=@/var/run/secrets/kubernetes.io/serviceaccount/ca.crt disable_local_ca_jwt=false", ""},
		{"deny-policy", "bao policy write native-auth-deny -", "path \"*\" { capabilities = [\"deny\"] }\n"},
		{"controller-role", "bao write auth/kubernetes/role/pki-controller-dev bound_service_account_names=certissuer,pki-controller bound_service_account_namespaces=" + workloadNS + " audience=openbao token_policies=native-auth-deny token_no_default_policy=true ttl=5m", ""},
	} {
		if out, err := invoke(setup.stage, setup.command, []byte(setup.input)); err != nil {
			t.Fatalf("native OpenBao %s failed: %s", setup.stage, isolatedNativeOpenBaoAuthFailure(out, err))
		}
	}
	for _, account := range []string{"certissuer", "pki-controller"} {
		out, err := invoke(account+"-login", "bao write -format=json auth/kubernetes/login role=pki-controller-dev jwt=@/fixture/"+account+".jwt", nil)
		if err != nil {
			t.Fatalf("native OpenBao %s Kubernetes login failed: %s", account, isolatedNativeOpenBaoAuthFailure(out, err))
		}
		var response struct {
			Auth struct {
				ClientToken string            `json:"client_token"`
				Policies    []string          `json:"policies"`
				Metadata    map[string]string `json:"metadata"`
			}
		}
		if json.Unmarshal(out, &response) != nil || response.Auth.ClientToken == "" || !slices.Equal(response.Auth.Policies, []string{"native-auth-deny"}) || response.Auth.Metadata["service_account_name"] != account || response.Auth.Metadata["service_account_namespace"] != workloadNS || response.Auth.Metadata["service_account_uid"] != "native-"+account+"-owner" {
			t.Fatal("native OpenBao login did not return its exact original workload identity and deny-only token")
		}
	}
}

// Print only stage-independent numeric diagnostics. CLI responses and server
// logs may contain JWTs or issued tokens and remain in private fixture files.
func isolatedNativeOpenBaoAuthFailure(output []byte, err error) string {
	exit := -1
	var process *exec.ExitError
	if errors.As(err, &process) {
		exit = process.ExitCode()
	}
	status := "unavailable"
	if match := regexp.MustCompile(`Code: ([0-9]{3})`).FindSubmatch(output); len(match) == 2 {
		status = string(match[1])
	}
	return fmt.Sprintf("exit=%d HTTP-status=%s", exit, status)
}
