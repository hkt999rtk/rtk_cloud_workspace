package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Use the maintained exporter recipe and actual native launcher. The declared
// sleep holder performs no enrollment, export, registry update or ACK.
func isolatedNativeHostnameReaderFixture(t *testing.T, owner environmentCreateApplicationOwner, rejectInfra bool) (*isolatedDeploymentRuntime, *isolatedDeploymentGeneration, isolatedDeploymentAdmission) {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 12)
	if _, err = rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	label := "rtk-hostname-" + hex.EncodeToString(nonce)
	networkRaw, err := exec.Command(docker, "network", "create", "--internal", "--label", "rtk.test.owner="+label, label).Output()
	network := strings.TrimSpace(string(networkRaw))
	if err != nil || len(network) != 64 {
		t.Fatal("owned hostname network unavailable", err)
	}
	t.Cleanup(func() {
		raw, err := exec.Command(docker, "network", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, network).Output()
		if err == nil && strings.TrimSpace(string(raw)) == label {
			_ = exec.Command(docker, "network", "rm", network).Run()
		}
	})
	root, objects := t.TempDir(), t.TempDir()
	if os.Chmod(root, 0700) != nil || os.Chmod(objects, 0700) != nil {
		t.Fatal("private hostname roots unavailable")
	}
	namespace := "video-cloud-dev-video-cloud"
	if owner.Name == "account-manager" {
		namespace = "video-cloud-dev-account-manager"
	}
	p := environmentCreateBootstrapPlan{Environment: "dev", Stack: "video-cloud-dev", Image: isolatedPKINativeImage}
	service := environmentCreateServiceCeremony{Root: environmentCreateRegisteredIssuer{RootFingerprint: strings.Repeat("a", 64)}}
	name := "pki-export-" + owner.Name + "-180daa010847"
	serverState := filepath.Join(filepath.Dir(owner.ClientState), "server.json")
	definition := environmentCreateOwnedServerReader(p, service, namespace, name, owner.Role, owner.Claim, owner.StateRoot, owner.ClientState, serverState, owner.Name+"."+namespace+".svc", true)
	uid, err := isolatedOpenBaoMockUUID()
	if err != nil {
		t.Fatal(err)
	}
	deploymentplan.Map(definition.Object["metadata"])["uid"] = uid
	volume := filepath.Join(root, "claim-root")
	if os.Mkdir(volume, 0700) != nil {
		t.Fatal("owned synthetic claim unavailable")
	}
	claim := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"name": owner.Claim, "namespace": namespace, "uid": "original-synthetic-claim"}, "spec": deploymentplan.Object{"volumeName": "original-synthetic-volume"}, "status": deploymentplan.Object{"phase": "Bound"}}
	pv := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolume", "metadata": deploymentplan.Object{"name": "original-synthetic-volume", "uid": "original-synthetic-volume-uid"}, "spec": deploymentplan.Object{"claimRef": deploymentplan.Object{"name": owner.Claim, "namespace": namespace, "uid": "original-synthetic-claim"}}}
	ns := deploymentplan.Object{"apiVersion": "v1", "kind": "Namespace", "metadata": deploymentplan.Object{"name": namespace, "uid": "original-synthetic-namespace"}}
	secret := environmentCreateSecret(namespace, "pki-verifier-database", map[string]string{"url": "postgres://unused-synthetic-reader"}).Object
	deploymentplan.Map(secret["metadata"])["uid"] = "original-synthetic-database-secret"
	writer := &isolatedAccountRuntime{objects: objects}
	for _, object := range []deploymentplan.Object{definition.Object, claim, pv, ns, secret} {
		meta := deploymentplan.Map(object["metadata"])
		if err := writer.writeObject(filepath.Join(objects, deploymentplan.String(object["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"), object); err != nil {
			t.Fatal(err)
		}
	}
	c := &isolatedOpenBaoFirstController{objects: objects, foundationNetwork: network, foundationOwner: label, volumeParent: root, cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": p.Stack}}}
	m := &isolatedDeploymentRuntime{docker: docker, root: root, c: c, pvcRoots: map[string]string{namespace + "/" + owner.Claim: volume}}
	if rejectInfra {
		real, _ := json.Marshal(docker)
		script := "#!/usr/bin/env python3\nimport os,sys\na=sys.argv[1:]\nif a and a[0]=='run' and 'rtk.test.infrastructure=true' in a:\n sys.stderr.write('owned-infrastructure-stderr-probe\\n');sys.exit(37)\nos.execv(" + string(real) + ",[" + string(real) + "]+a)\n"
		m.docker = filepath.Join(root, "docker")
		if os.WriteFile(m.docker, []byte(script), 0700) != nil {
			t.Fatal("owned infrastructure diagnostic adapter unavailable")
		}
	}
	object, inputs, snapshot, err := m.load("Deployment", namespace, name)
	if err != nil {
		t.Fatal("maintained reader inventory unavailable", err)
	}
	template := deploymentplan.Digest(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"]))
	g := &isolatedDeploymentGeneration{ID: deploymentplan.ID(object), UID: uid, Object: object, Inputs: inputs, Snapshot: snapshot, Template: template, Child: strings.Repeat("b", 64), ReplicaName: name + "-native-" + template[:12], Containers: map[string]isolatedDeploymentContainer{}, Initializers: map[string]isolatedDeploymentContainer{}, Targets: map[int]string{}}
	g.PodName = g.ReplicaName + "-0"
	g.PodUID, err = isolatedOpenBaoMockUUID()
	if err != nil {
		t.Fatal(err)
	}
	g.ReplicaUID, err = isolatedOpenBaoMockUUID()
	if err != nil {
		t.Fatal(err)
	}
	m.history = []*isolatedDeploymentGeneration{g}
	m.active = map[string]*isolatedDeploymentGeneration{g.ID: g}
	t.Cleanup(m.close)
	admission := isolatedDeploymentAdmission{Release: environmentRelease{Images: map[string]environmentReleaseImage{"LKE_VIDEO_CLOUD_IMAGE": {Reference: isolatedPKINativeImage}}}}
	return m, g, admission
}

func TestIsolatedNativeHostnameMaintainedExportReaders(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_HOSTNAME") != "1" {
		t.Skip("explicit owned native hostname check required")
	}
	var owners []environmentCreateApplicationOwner
	for _, owner := range environmentCreateApplicationOwners() {
		if owner.Name == "video-cloud-api-pki" || owner.Name == "video-cloud-api-app-pki" {
			owners = append(owners, owner)
		}
	}
	owners = append(owners, environmentCreateApplicationOwner{Name: "account-manager", Role: "account-manager", Claim: environmentCreateServiceOwnerClaim("account-manager"), StateRoot: environmentCreateServiceState, ClientState: environmentCreateServiceOwnerIdentityPath("account-manager", "client.json")})
	if len(owners) != 3 {
		t.Fatal("maintained API/App/Account exporter owners missing")
	}
	for _, owner := range owners {
		t.Run(owner.Name, func(t *testing.T) {
			m, g, admission := isolatedNativeHostnameReaderFixture(t, owner, false)
			originalName, originalReplica, originalUID, originalPodUID := g.PodName, g.ReplicaName, g.UID, g.PodUID
			originalBody := deploymentplan.Digest(g.Object)
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			if err := m.launch(ctx, g, admission); err != nil {
				t.Fatal("maintained native exporter launcher rejected its valid Kubernetes name", len(g.PodName), err)
			}
			raw, code, err := m.execute(ctx, strings.Split(g.ID, "/")[1], "pod/"+g.PodName, "custody", []string{"/bin/hostname"}, nil)
			want := originalName
			if len(want) > 63 {
				want = strings.TrimRight(want[:63], "-.")
			}
			if err != nil || code != 0 || strings.TrimSpace(string(raw)) != want {
				t.Fatal("native exporter kernel hostname differs", string(raw), code, err)
			}
			if g.PodName != originalName || g.ReplicaName != originalReplica || g.UID != originalUID || g.PodUID != originalPodUID || deploymentplan.Digest(g.Object) != originalBody {
				t.Fatal("kernel hostname mapping changed original Kubernetes identity/body")
			}
			downward := deploymentplan.Object{"env": []any{deploymentplan.Object{"name": "ORIGINAL_NAME", "valueFrom": deploymentplan.Object{"fieldRef": deploymentplan.Object{"fieldPath": "metadata.name"}}}, deploymentplan.Object{"name": "ORIGINAL_UID", "valueFrom": deploymentplan.Object{"fieldRef": deploymentplan.Object{"fieldPath": "metadata.uid"}}}}}
			values, err := isolatedDeploymentEnvironment(downward, strings.Split(g.ID, "/")[1], g.PodName, g.PodIP, g.Inputs, g.PodUID)
			if err != nil || values["ORIGINAL_NAME"] != originalName || values["ORIGINAL_UID"] != originalPodUID {
				t.Fatal("hostname truncation changed downward API identity", err)
			}
		})
	}
}

func TestIsolatedNativeHostnameInfrastructureStderrRetained(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_HOSTNAME") != "1" {
		t.Skip("explicit owned native hostname check required")
	}
	owner := environmentCreateApplicationOwner{Name: "account-manager", Role: "account-manager", Claim: environmentCreateServiceOwnerClaim("account-manager"), StateRoot: environmentCreateServiceState, ClientState: environmentCreateServiceOwnerIdentityPath("account-manager", "client.json")}
	m, g, admission := isolatedNativeHostnameReaderFixture(t, owner, true)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	if m.launch(ctx, g, admission) == nil || len(g.Containers) != 0 {
		t.Fatal("uncertain native infrastructure launch became successful")
	}
	if g.Log == nil {
		t.Fatal("private native generation log missing")
	}
	raw, err := os.ReadFile(g.Log.Name())
	info, statErr := os.Stat(g.Log.Name())
	if err != nil || statErr != nil || info.Mode().Perm() != 0600 || !strings.Contains(string(raw), "owned-infrastructure-stderr-probe") {
		t.Fatal("actual infrastructure stderr was discarded", err, statErr)
	}
}

// Match kubelet GeneratePodHostNameAndDomain/truncatePodHostnameIfNeeded:
// https://github.com/kubernetes/kubernetes/blob/v1.33.0/pkg/kubelet/kubelet_pods.go
// Only the kernel hostname is shortened; Pod/Replica identities remain original.
func isolatedNativePodHostname(podName string, pod deploymentplan.Object) (string, error) {
	hostname := podName
	if value := pod["hostname"]; value != nil {
		explicit, ok := value.(string)
		if !ok {
			return "", errors.New("isolated native Pod hostname must be a DNS label")
		}
		if explicit != "" {
			if len(explicit) > 63 || !regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`).MatchString(explicit) {
				return "", errors.New("isolated native Pod hostname must be a DNS label")
			}
			hostname = explicit
		}
	}
	if len(hostname) > 63 {
		hostname = strings.TrimRight(hostname[:63], "-.")
	}
	if hostname == "" {
		return "", errors.New("isolated native Pod hostname is empty after truncation")
	}
	return hostname, nil
}

func TestIsolatedNativeHostnameKubeletRules(t *testing.T) {
	for _, tc := range []struct {
		name, podName string
		explicit      any
		want          string
		reject        bool
	}{
		{name: "short-default", podName: "owned-pod", want: "owned-pod"},
		{name: "long-default", podName: strings.Repeat("a", 65), want: strings.Repeat("a", 63)},
		{name: "truncated-dash", podName: strings.Repeat("a", 62) + "-suffix", want: strings.Repeat("a", 62)},
		{name: "truncated-dot", podName: strings.Repeat("a", 62) + ".suffix", want: strings.Repeat("a", 62)},
		{name: "explicit", podName: strings.Repeat("a", 65), explicit: "declared-host", want: "declared-host"},
		{name: "explicit-limit", podName: "owned-pod", explicit: strings.Repeat("a", 63), want: strings.Repeat("a", 63)},
		{name: "explicit-empty-default", podName: "owned-pod", explicit: "", want: "owned-pod"},
		{name: "explicit-too-long", podName: "owned-pod", explicit: strings.Repeat("a", 64), reject: true},
		{name: "explicit-invalid-label", podName: "owned-pod", explicit: "foreign.host", reject: true},
		{name: "explicit-invalid-type", podName: "owned-pod", explicit: true, reject: true},
		{name: "empty-default", reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := deploymentplan.Object{}
			if tc.explicit != nil {
				pod["hostname"] = tc.explicit
			}
			before := deploymentplan.Digest(pod)
			actual, err := isolatedNativePodHostname(tc.podName, pod)
			if (err != nil) != tc.reject || !tc.reject && actual != tc.want {
				t.Fatalf("hostname=%q want=%q reject=%t err=%v", actual, tc.want, tc.reject, err)
			}
			if deploymentplan.Digest(pod) != before {
				t.Fatal("hostname calculation mutated declared Pod fields")
			}
		})
	}
}
