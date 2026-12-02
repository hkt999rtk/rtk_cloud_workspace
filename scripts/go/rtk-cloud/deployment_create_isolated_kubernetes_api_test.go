package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const isolatedKubernetesAPIAudience = "https://kubernetes.default.svc.cluster.local"
const isolatedNamespaceCAInventoryFile = ".namespace-ca.json"
const isolatedNamespaceCASchema = "rtk.test.namespace-ca/v1"

type isolatedNamespaceCAOwner struct {
	NamespaceUID     string `json:"namespace_uid"`
	ConfigMapUID     string `json:"configmap_uid"`
	ConfigMapVersion string `json:"configmap_version"`
}

type isolatedNamespaceCAInventory struct {
	Schema     string                              `json:"schema"`
	CAPEM      string                              `json:"ca_pem"`
	Namespaces map[string]isolatedNamespaceCAOwner `json:"namespaces"`
}

// The CA and JWT signer belong solely to the explicit external Kubernetes
// transport fixture. They are unrelated to managed PKI and never write a
// deployment receipt, registry acknowledgment, or environment identity.
// Create this before freezing the fake provider kubeconfig; bind its original
// empty-start inventory once after GO, before starting the native API sidecar.
type isolatedKubernetesAPI struct {
	Root, CAFile, ServerCertFile, ServerKeyFile, VerifyKeyFile, AdminTokenFile string
	CAPEM                                                                      []byte
	mu                                                                         sync.Mutex
	objects                                                                    string
	started                                                                    bool
	containerID                                                                string
	projectionImage                                                            string
	binarySHA256                                                               [32]byte
	projectionMu                                                               sync.Mutex
	projections                                                                map[string]*isolatedTokenProjection
	projectionErr                                                              error
	projectionErrors                                                           map[string]error
	key                                                                        *rsa.PrivateKey
	admin                                                                      string
	t                                                                          *testing.T
}

func validIsolatedKubernetesDirectory(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(temp, resolved)
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
}

func newIsolatedKubernetesAPI(t *testing.T, objects string) *isolatedKubernetesAPI {
	t.Helper()
	root := t.TempDir()
	if os.Chmod(root, 0700) != nil || !validIsolatedKubernetesDirectory(root) {
		t.Fatal("isolated Kubernetes material root unavailable")
	}
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ca := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "isolated-kubernetes-fixture-ca"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(12 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	parsedCA, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	tlsKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	serial, err = rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "kubernetes.default.svc"}, DNSNames: []string{"kubernetes.default.svc", "kubernetes.default.svc.cluster.local"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(12 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	certificate, err := x509.CreateCertificate(rand.Reader, leaf, parsedCA, &tlsKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&signer.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 32)
	if _, err = rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	f := &isolatedKubernetesAPI{Root: root, key: signer, admin: hex.EncodeToString(nonce), t: t, CAPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
	material := map[string][]byte{"ca.crt": f.CAPEM, "server.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}), "server.key": pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(tlsKey)}), "jwt-public.pem": pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), "admin-token": []byte(f.admin + "\n")}
	for name, raw := range material {
		if err = os.WriteFile(filepath.Join(root, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.CAFile, f.ServerCertFile, f.ServerKeyFile, f.VerifyKeyFile, f.AdminTokenFile = filepath.Join(root, "ca.crt"), filepath.Join(root, "server.crt"), filepath.Join(root, "server.key"), filepath.Join(root, "jwt-public.pem"), filepath.Join(root, "admin-token")
	if objects != "" {
		if err = f.BindObjects(objects); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// BindObjects accepts only the same private file-backed inventory. Rebinding
// could adopt a different namespace or Secret after CA/identity admission.
func (f *isolatedKubernetesAPI) BindObjects(objects string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.started || f.objects != "" || !validIsolatedKubernetesDirectory(objects) {
		return errors.New("isolated Kubernetes inventory must bind once before serving")
	}
	// Configure the same file-backed API's Namespace-create controller once.
	// Binding publishes no Namespace or ConfigMap and cannot repair missing state.
	fd, err := syscall.Open(filepath.Join(objects, ".lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errors.New("isolated Kubernetes inventory lock unavailable")
	}
	lock := os.NewFile(uintptr(fd), "inventory lock")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_EX) != nil {
		return errors.New("isolated Kubernetes inventory lock unavailable")
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	configuration := isolatedNamespaceCAInventory{Schema: isolatedNamespaceCASchema, CAPEM: string(f.CAPEM), Namespaces: map[string]isolatedNamespaceCAOwner{}}
	raw, err := json.Marshal(configuration)
	if err != nil || writeExclusivePrivateDeploymentJSON(filepath.Join(objects, isolatedNamespaceCAInventoryFile), raw) != nil {
		return errors.New("isolated Kubernetes original namespace CA configuration unavailable")
	}
	f.objects = objects
	return nil
}

// namespaceCA reads only the original Namespace-create controller output. The
// private binding retains both UIDs; changing or losing an input never creates it.
func (f *isolatedKubernetesAPI) namespaceCA(namespace string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bad := errors.New("isolated Kubernetes original namespace CA inventory unavailable")
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,252}$`).MatchString(namespace) || !validIsolatedKubernetesDirectory(f.objects) {
		return "", bad
	}
	fd, err := syscall.Open(filepath.Join(f.objects, ".lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return "", bad
	}
	lock := os.NewFile(uintptr(fd), "inventory lock")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_EX) != nil {
		return "", bad
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	read := func(name string, target any) error {
		raw, err := readBoundedEnvironmentInputLimit(filepath.Join(f.objects, name), true, false, 4<<20)
		if err != nil {
			return bad
		}
		return decodeEnvironmentJSON(raw, target)
	}
	var binding isolatedNamespaceCAInventory
	if read(isolatedNamespaceCAInventoryFile, &binding) != nil || binding.Schema != isolatedNamespaceCASchema || binding.CAPEM != string(f.CAPEM) {
		return "", bad
	}
	original, found := binding.Namespaces[namespace]
	if !found || original.NamespaceUID == "" || original.ConfigMapUID == "" || original.ConfigMapVersion == "" {
		return "", bad
	}
	var currentNamespace, config deploymentplan.Object
	if read("Namespace__"+namespace+".json", &currentNamespace) != nil || read("ConfigMap_"+namespace+"_kube-root-ca.crt.json", &config) != nil {
		return "", bad
	}
	ns, cm := deploymentplan.Map(currentNamespace["metadata"]), deploymentplan.Map(config["metadata"])
	if currentNamespace["apiVersion"] != "v1" || currentNamespace["kind"] != "Namespace" || ns["name"] != namespace || deploymentplan.String(ns["namespace"]) != "" || ns["uid"] != original.NamespaceUID || ns["deletionTimestamp"] != nil ||
		config["apiVersion"] != "v1" || config["kind"] != "ConfigMap" || cm["name"] != "kube-root-ca.crt" || cm["namespace"] != namespace || cm["uid"] != original.ConfigMapUID || cm["resourceVersion"] != original.ConfigMapVersion || cm["deletionTimestamp"] != nil || deploymentplan.Map(config["data"])["ca.crt"] != binding.CAPEM {
		return "", bad
	}
	return deploymentplan.String(deploymentplan.Map(config["data"])["ca.crt"]), nil
}

// Both projected OpenBao workload tokens (audience openbao) and Kubernetes API
// reviewer/cleanup tokens (isolatedKubernetesAPIAudience) use the original
// Namespace and ServiceAccount UID present in the selected inventory.
func (f *isolatedKubernetesAPI) ServiceAccountToken(namespace, account, uid, audience string) (string, error) {
	return f.serviceAccountToken(namespace, account, uid, audience, time.Hour)
}

func (f *isolatedKubernetesAPI) serviceAccountToken(namespace, account, uid, audience string, ttl time.Duration, expectedNamespaceUID ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bad := errors.New("isolated Kubernetes token requires its current exact ServiceAccount owner")
	name := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,252}$`)
	if len(expectedNamespaceUID) > 1 || ttl < 10*time.Minute || ttl%time.Second != 0 || !validIsolatedKubernetesDirectory(f.objects) || !name.MatchString(namespace) || !name.MatchString(account) || uid == "" || (audience != "openbao" && audience != isolatedKubernetesAPIAudience) {
		return "", bad
	}
	fd, err := syscall.Open(filepath.Join(f.objects, ".lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return "", bad
	}
	lock := os.NewFile(uintptr(fd), "inventory lock")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_EX) != nil {
		return "", bad
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	namespaceUID := ""
	for _, reference := range []struct{ kind, ns, name, uid string }{{"Namespace", "", namespace, ""}, {"ServiceAccount", namespace, account, uid}} {
		path := filepath.Join(f.objects, reference.kind+"_"+reference.ns+"_"+reference.name+".json")
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return "", bad
		}
		file := os.NewFile(uintptr(fd), "fixture resource")
		info, statErr := file.Stat()
		var object struct {
			Kind     string
			Metadata struct{ Name, Namespace, UID string }
		}
		decodeErr := json.NewDecoder(file).Decode(&object)
		_ = file.Close()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 || decodeErr != nil || object.Kind != reference.kind || object.Metadata.Name != reference.name || object.Metadata.Namespace != reference.ns || object.Metadata.UID == "" || reference.uid != "" && object.Metadata.UID != reference.uid {
			return "", bad
		}
		if reference.kind == "Namespace" {
			namespaceUID = object.Metadata.UID
			if len(expectedNamespaceUID) == 1 && (expectedNamespaceUID[0] == "" || expectedNamespaceUID[0] != namespaceUID) {
				return "", bad
			}
		}
	}
	now := time.Now().Unix()
	claims := map[string]any{"rtk.test/namespace-uid": namespaceUID, "iss": isolatedKubernetesAPIAudience, "sub": "system:serviceaccount:" + namespace + ":" + account, "aud": []string{audience}, "iat": now, "nbf": now - 1, "exp": now + int64(ttl/time.Second), "kubernetes.io": map[string]any{"namespace": namespace, "serviceaccount": map[string]string{"name": account, "uid": uid}}, "kubernetes.io/serviceaccount/namespace": namespace, "kubernetes.io/serviceaccount/service-account.name": account, "kubernetes.io/serviceaccount/service-account.uid": uid}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", bad
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	data := header + "." + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(data))
	signature, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", bad
	}
	return data + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// ProjectedTokenVolumes derives the externally supplied portions of projected
// Pod volumes. It reads the original ServiceAccount owner and supports the
// Kubernetes token and namespace root-CA sources used by maintained recipes.
// Callers retain responsibility for the Pod's declared mode/UID/fsGroup when
// materializing these UTF-8 files. Other volume types are not handled here.
func (f *isolatedKubernetesAPI) ProjectedTokenVolumes(namespace string, pod map[string]any) (map[string]map[string]string, error) {
	bad := errors.New("isolated Kubernetes projected token recipe is unsupported")
	raw, err := json.Marshal(pod)
	if err != nil {
		return nil, bad
	}
	var selected struct {
		ServiceAccountName string `json:"serviceAccountName"`
		Volumes            []struct {
			Name      string `json:"name"`
			Projected *struct {
				Sources []struct {
					ServiceAccountToken *struct {
						Audience          string `json:"audience"`
						Path              string `json:"path"`
						ExpirationSeconds int    `json:"expirationSeconds"`
					} `json:"serviceAccountToken"`
					ConfigMap *struct {
						Name  string `json:"name"`
						Items []struct {
							Key  string `json:"key"`
							Path string `json:"path"`
						} `json:"items"`
					} `json:"configMap"`
				} `json:"sources"`
			} `json:"projected"`
		} `json:"volumes"`
	}
	if json.Unmarshal(raw, &selected) != nil {
		return nil, bad
	}
	if selected.ServiceAccountName == "" {
		selected.ServiceAccountName = "default"
	}
	result := map[string]map[string]string{}
	for _, volume := range selected.Volumes {
		if volume.Projected == nil {
			continue
		}
		hasToken := false
		for _, source := range volume.Projected.Sources {
			hasToken = hasToken || source.ServiceAccountToken != nil
		}
		if !hasToken {
			continue
		}
		validName := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,252}$`)
		if !validName.MatchString(namespace) || !validName.MatchString(selected.ServiceAccountName) || !validName.MatchString(volume.Name) || result[volume.Name] != nil {
			return nil, bad
		}
		f.mu.Lock()
		objects := f.objects
		f.mu.Unlock()
		if !validIsolatedKubernetesDirectory(objects) {
			return nil, bad
		}
		ownerPath := filepath.Join(objects, "ServiceAccount_"+namespace+"_"+selected.ServiceAccountName+".json")
		info, err := os.Lstat(ownerPath)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
			return nil, bad
		}
		owner, err := os.ReadFile(ownerPath)
		var account struct {
			Kind     string
			Metadata struct{ Name, Namespace, UID string }
		}
		if err != nil || json.Unmarshal(owner, &account) != nil || account.Kind != "ServiceAccount" || account.Metadata.Name != selected.ServiceAccountName || account.Metadata.Namespace != namespace || account.Metadata.UID == "" {
			return nil, bad
		}
		files := map[string]string{}
		put := func(path, value string) bool {
			if path == "" || path == "." || filepath.IsAbs(path) || strings.Contains(path, "\\") || filepath.Clean(path) != path || path == ".." || strings.HasPrefix(path, "../") || strings.ContainsAny(path, "\r\n\x00") || files[path] != "" {
				return false
			}
			files[path] = value
			return true
		}
		for _, source := range volume.Projected.Sources {
			if source.ServiceAccountToken != nil {
				projection := source.ServiceAccountToken
				if source.ConfigMap != nil || projection.ExpirationSeconds != 0 && (projection.ExpirationSeconds < 600 || int64(projection.ExpirationSeconds) > int64((1<<63-1)/time.Second)) {
					return nil, bad
				}
				audience := projection.Audience
				if audience == "" {
					audience = isolatedKubernetesAPIAudience
				}
				ttl := time.Hour
				if projection.ExpirationSeconds != 0 {
					ttl = time.Duration(projection.ExpirationSeconds) * time.Second
				}
				token, err := f.serviceAccountToken(namespace, selected.ServiceAccountName, account.Metadata.UID, audience, ttl)
				if err != nil || !put(projection.Path, token) {
					return nil, bad
				}
			} else if source.ConfigMap != nil {
				config := source.ConfigMap
				if config.Name != "kube-root-ca.crt" || len(config.Items) != 1 || config.Items[0].Key != "ca.crt" {
					return nil, bad
				}
				ca, err := f.namespaceCA(namespace)
				if err != nil || !put(config.Items[0].Path, ca) {
					return nil, bad
				}
			} else {
				return nil, bad
			}
		}
		result[volume.Name] = files
	}
	return result, nil
}

// Compile fixture infrastructure before starting an operation's own deadline.
// StartDocker also supports callers with a test-wide context and verifies that
// the privately prepared executable has not changed before using it.
func (f *isolatedKubernetesAPI) PrepareDockerBinary(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := f.prepareDockerBinaryLocked(ctx)
	return err
}

func (f *isolatedKubernetesAPI) prepareDockerBinaryLocked(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !validIsolatedKubernetesDirectory(f.Root) {
		return "", errors.New("isolated Kubernetes API binary root unavailable")
	}
	binary := filepath.Join(f.Root, "kubernetes-api-linux")
	if f.binarySHA256 != ([32]byte{}) {
		info, err := os.Lstat(binary)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0700 {
			return "", errors.New("original isolated Kubernetes API binary changed")
		}
		raw, err := os.ReadFile(binary)
		if err != nil || sha256.Sum256(raw) != f.binarySHA256 {
			return "", errors.New("original isolated Kubernetes API binary changed")
		}
		return binary, nil
	}
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("isolated Kubernetes API source unavailable")
	}
	build := exec.CommandContext(ctx, filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", binary, filepath.Join(filepath.Dir(source), "testdata", "isolated_kubernetes_api.go"))
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOWORK=off", "GOTOOLCHAIN=local", "GOENV=off", "GOPROXY=off", "GOSUMDB=off")
	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("isolated Kubernetes API standard-library build failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	raw, err := os.ReadFile(binary)
	if err != nil || os.Chmod(binary, 0700) != nil {
		return "", errors.New("isolated Kubernetes API binary unavailable")
	}
	f.binarySHA256 = sha256.Sum256(raw)
	return binary, nil
}

// StartDocker serves exactly the synthetic API on the existing test-owned
// internal network. It leaves all Kubernetes orchestration with the unchanged
// command adapter and exposes no Docker socket to a sandboxed script.
func (f *isolatedKubernetesAPI) StartDocker(ctx context.Context, docker, network, owner, image string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bad := func(stage string) (string, error) {
		return "", fmt.Errorf("isolated Kubernetes API %s unavailable", stage)
	}
	if f.started || !validIsolatedKubernetesDirectory(f.Root) || !validIsolatedKubernetesDirectory(f.objects) || !filepath.IsAbs(docker) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(network) || !regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`).MatchString(owner) || !regexp.MustCompile(`^.+@sha256:[a-f0-9]{64}$`).MatchString(image) {
		return bad("inputs")
	}
	raw, err := exec.CommandContext(ctx, docker, "network", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}|{{.Internal}}`, network).Output()
	if err != nil || strings.TrimSpace(string(raw)) != owner+"|true" {
		return bad("network")
	}
	if _, err := f.prepareDockerBinaryLocked(ctx); err != nil {
		return "", err
	}
	args := []string{"run", "--detach", "--rm", "--pull=never", "--platform", "linux/amd64", "--label", "rtk.test.owner=" + owner, "--network", network, "--network-alias", "kubernetes.default.svc", "--network-alias", "kubernetes.default.svc.cluster.local", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--sysctl", "net.ipv4.ip_unprivileged_port_start=0", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only", "--mount", "type=bind,src=" + f.Root + ",dst=/fixture,readonly", "--mount", "type=bind,src=" + f.objects + ",dst=/inventory", "--entrypoint", "/fixture/kubernetes-api-linux", image, "--listen", ":443", "--objects", "/inventory", "--tls-cert", "/fixture/server.crt", "--tls-key", "/fixture/server.key", "--public-key", "/fixture/jwt-public.pem", "--admin-token", "/fixture/admin-token"}
	raw, err = exec.CommandContext(ctx, docker, args...).Output()
	id := strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
		return bad("container")
	}
	cleanup := func() {
		check, err := exec.Command(docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, id).Output()
		if err == nil && strings.TrimSpace(string(check)) == owner+"|"+network {
			_ = exec.Command(docker, "rm", "--force", "--volumes", id).Run()
		}
	}
	f.t.Cleanup(cleanup)
	request := []byte("GET /healthz HTTP/1.1\r\nHost: kubernetes.default.svc\r\nAuthorization: Bearer " + f.admin + "\r\nConnection: close\r\n\r\n")
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		probe := exec.CommandContext(ctx, docker, "exec", "-i", id, "openssl", "s_client", "-quiet", "-verify_return_error", "-connect", "127.0.0.1:443", "-servername", "kubernetes.default.svc", "-CAfile", "/fixture/ca.crt")
		probe.Stdin = bytes.NewReader(request)
		response, err := probe.Output()
		if err == nil && bytes.HasPrefix(response, []byte("HTTP/1.1 200 ")) && bytes.Contains(response, []byte(`{"ok":true}`)) {
			f.started = true
			f.containerID = id
			f.projectionImage = image
			return id, nil
		}
		select {
		case <-ctx.Done():
			cleanup()
			return bad("interrupted")
		case <-time.After(100 * time.Millisecond):
		}
	}
	cleanup()
	return bad("readiness")
}

func TestIsolatedKubernetesMaterialMintsOnlyCurrentInventoryOwners(t *testing.T) {
	objects := t.TempDir()
	if err := os.Chmod(objects, 0700); err != nil {
		t.Fatal(err)
	}
	f := newIsolatedKubernetesAPI(t, "")
	if err := f.BindObjects(objects); err != nil {
		t.Fatal(err)
	}
	if err := f.BindObjects(objects); err == nil {
		t.Fatal("inventory was rebound")
	}
	if _, err := f.ServiceAccountToken("test-video-cloud", "pki-controller", "owner-uid", "openbao"); err == nil {
		t.Fatal("absent owner received a projected token")
	}
	for name, body := range map[string]string{"Namespace__test-video-cloud.json": `{"kind":"Namespace","metadata":{"name":"test-video-cloud","uid":"namespace-uid"}}`, "ServiceAccount_test-video-cloud_pki-controller.json": `{"kind":"ServiceAccount","metadata":{"name":"pki-controller","namespace":"test-video-cloud","uid":"owner-uid"}}`} {
		if err := os.WriteFile(filepath.Join(objects, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	token, err := f.ServiceAccountToken("test-video-cloud", "pki-controller", "owner-uid", "openbao")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, sum[:], signature) != nil {
		t.Fatal("projected token signature differs from fixture authority")
	}
	for _, input := range []struct{ uid, aud string }{{"replacement", "openbao"}, {"owner-uid", "unrelated"}} {
		if _, err := f.ServiceAccountToken("test-video-cloud", "pki-controller", input.uid, input.aud); err == nil {
			t.Fatal("foreign owner or audience received a token")
		}
	}
	ca, _ := pem.Decode(f.CAPEM)
	parsed, err := x509.ParseCertificate(ca.Bytes)
	if err != nil || !parsed.IsCA {
		t.Fatal("fixture CA invalid")
	}
	raw, err := os.ReadFile(f.ServerCertFile)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil || leaf.VerifyHostname("kubernetes.default.svc") != nil || leaf.CheckSignatureFrom(parsed) != nil {
		t.Fatal("native API certificate is not bound to selected fixture CA and endpoint")
	}
}

func TestIsolatedKubernetesAPINativeTLSBoundary(t *testing.T) {
	image := os.Getenv("RTK_TEST_KUBERNETES_API_IMAGE")
	if image == "" {
		t.Skip("explicit cached immutable native image required")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	objects := t.TempDir()
	if err = os.Chmod(objects, 0700); err != nil {
		t.Fatal(err)
	}
	f := newIsolatedKubernetesAPI(t, objects)
	if err := f.PrepareDockerBinary(t.Context()); err != nil {
		t.Fatal("native API fixture preparation failed", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	nonce := make([]byte, 12)
	if _, err = rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-kubernetes-api-test-" + hex.EncodeToString(nonce)
	raw, err := exec.CommandContext(ctx, docker, "network", "create", "--internal", "--label", "rtk.test.owner="+owner, owner).Output()
	network := strings.TrimSpace(string(raw))
	if err != nil {
		t.Fatal("isolated network unavailable")
	}
	t.Cleanup(func() { _ = exec.Command(docker, "network", "rm", network).Run() })
	if _, err = f.StartDocker(ctx, docker, network, owner, image); err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedKubernetesPodProjectionUsesOriginalAccountAndSelectedAudience(t *testing.T) {
	f, _, invoke := isolatedNamespaceCAFixture(t)
	for _, body := range []string{`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"test-secrets"}}`, `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"openbao","namespace":"test-secrets"}}`} {
		if raw, err := invoke([]byte(body), "create", "-f", "-", "-o", "json"); err != nil {
			t.Fatal("original namespace projection fixture unavailable", string(raw), err)
		}
	}
	pod := map[string]any{"serviceAccountName": "openbao", "volumes": []any{map[string]any{"name": "reviewer", "projected": map[string]any{"sources": []any{map[string]any{"serviceAccountToken": map[string]any{"path": "token", "expirationSeconds": 900}}, map[string]any{"configMap": map[string]any{"name": "kube-root-ca.crt", "items": []any{map[string]any{"key": "ca.crt", "path": "ca.crt"}}}}}}}}}
	volumes, err := f.ProjectedTokenVolumes("test-secrets", pod)
	if err != nil {
		t.Fatal(err)
	}
	if volumes["reviewer"]["ca.crt"] != string(f.CAPEM) {
		t.Fatal("projected API root differs from original provider CA")
	}
	token := strings.Split(volumes["reviewer"]["token"], ".")
	raw, _ := base64.RawURLEncoding.DecodeString(token[1])
	var claims struct {
		Audience []string `json:"aud"`
		Subject  string   `json:"sub"`
		IssuedAt int64    `json:"iat"`
		Expires  int64    `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Subject != "system:serviceaccount:test-secrets:openbao" || len(claims.Audience) != 1 || claims.Audience[0] != isolatedKubernetesAPIAudience || claims.Expires-claims.IssuedAt != 900 {
		t.Fatal("projected reviewer token binding differs")
	}
	pod["serviceAccountName"] = "absent"
	if _, err = f.ProjectedTokenVolumes("test-secrets", pod); err == nil {
		t.Fatal("missing Pod ServiceAccount adopted")
	}
}
