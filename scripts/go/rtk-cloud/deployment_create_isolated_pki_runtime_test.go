package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const isolatedPKINativeImage = "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:df09bc193bdf3352b210e8209948451734d6a0a0170a6190807e0af328501426"
const isolatedPKINativeConfig = "sha256:43296314f8d8dfd1cf23fbbdd694c6febfbbbbfed218ae9aacc83cde9f9ee9e5"

// Initial PKI listeners run the exact rendered /app/pkicontroller process.
// The projected JWT comes from the selected synthetic Kubernetes API, tied to
// its original Namespace/ServiceAccount UIDs. Native SQL, OpenBao operations,
// TLS and ACK endpoints remain the actual application implementations.
// Only the Kubernetes Deployment/ReplicaSet/Pod observation is synthetic.
type isolatedPKIRuntime struct {
	*isolatedAccountRuntime // Shared private projection, proxy and cleanup only.
	name                    string
	port                    int
	kubeAPI                 *isolatedKubernetesAPI
}

func newIsolatedPKIRuntime(t *testing.T, docker, root, objects, network, owner, stack, name, image string, kubeAPI *isolatedKubernetesAPI) *isolatedPKIRuntime {
	t.Helper()
	if !filepath.IsAbs(docker) || !isolatedMigrationControllerRootValid(root) || !isolatedMigrationControllerRootValid(objects) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(network) || owner == "" || !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(stack) || (name != "pki-controller" && name != "certissuer") || image != isolatedPKINativeImage || kubeAPI == nil {
		t.Fatal("exact private isolated initial PKI runtime inputs required")
	}
	kubeAPI.mu.Lock()
	sameInventory := kubeAPI.objects == objects
	kubeAPI.mu.Unlock()
	if !sameInventory {
		t.Fatal("initial PKI runtime requires its original Kubernetes API inventory")
	}
	port := 18446
	if name == "certissuer" {
		port = 18445
	}
	base := &isolatedAccountRuntime{t: t, docker: docker, root: root, objects: objects, network: network, owner: owner, stack: stack, image: image}
	c := &isolatedPKIRuntime{isolatedAccountRuntime: base, name: name, port: port, kubeAPI: kubeAPI}
	t.Cleanup(base.close)
	return c
}

func (c *isolatedPKIRuntime) namespace() string { return c.stack + "-video-cloud" }

func (c *isolatedPKIRuntime) load() (deploymentplan.Object, map[string]deploymentplan.Object, string, error) {
	bad := errors.New("isolated initial PKI original configuration unavailable")
	if c.name != "pki-controller" && c.name != "certissuer" {
		return nil, nil, "", bad
	}
	ns := c.namespace()
	inventory := map[string]deploymentplan.Object{}
	load := func(kind, namespace, name string) (deploymentplan.Object, error) {
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`).MatchString(name) {
			return nil, bad
		}
		id := kind + "/" + namespace + "/" + name
		if inventory[id] != nil {
			return inventory[id], nil
		}
		var object deploymentplan.Object
		if readExecutionJSON(filepath.Join(c.objects, kind+"_"+namespace+"_"+name+".json"), &object) != nil || object["kind"] != kind {
			return nil, bad
		}
		meta := deploymentplan.Map(object["metadata"])
		if meta["name"] != name || deploymentplan.String(meta["namespace"]) != namespace || deploymentplan.String(meta["uid"]) == "" || meta["deletionTimestamp"] != nil {
			return nil, bad
		}
		inventory[id] = object
		return object, nil
	}
	deployment, err := load("Deployment", ns, c.name)
	if err != nil {
		return nil, nil, "", bad
	}
	meta := deploymentplan.Map(deployment["metadata"])
	if !regexp.MustCompile(`^[A-Za-z0-9.-]+$`).MatchString(deploymentplan.String(meta["uid"])) || deploymentplan.Map(deployment["spec"])["replicas"] != float64(1) {
		return nil, nil, "", bad
	}
	pod := environmentPKIPod(deployment)
	labels := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deployment["spec"])["template"])["metadata"])
	labels = deploymentplan.Map(labels["labels"])
	if labels["app.kubernetes.io/name"] != c.name || labels["rtk.realtek.com/stack"] != c.stack || pod["serviceAccountName"] != c.name || pod["automountServiceAccountToken"] != false {
		return nil, nil, "", bad
	}
	containers := certIssuerObjectList(pod["containers"])
	if len(containers) != 1 || deploymentplan.Map(containers[0])["image"] != c.image || deploymentplan.Map(containers[0])["name"] != c.name {
		return nil, nil, "", bad
	}
	container := deploymentplan.Map(containers[0])
	if deploymentplan.Digest(container["command"]) != deploymentplan.Digest([]string{"/app/pkicontroller"}) || len(certIssuerObjectList(container["args"])) != 0 {
		return nil, nil, "", bad
	}
	for _, raw := range certIssuerObjectList(container["envFrom"]) {
		ref := deploymentplan.Map(deploymentplan.Map(raw)["secretRef"])
		if _, err := load("Secret", ns, deploymentplan.String(ref["name"])); err != nil {
			return nil, nil, "", bad
		}
	}
	for _, raw := range certIssuerObjectList(container["env"]) {
		ref := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(raw)["valueFrom"])["secretKeyRef"])
		if len(ref) > 0 {
			if _, err := load("Secret", ns, deploymentplan.String(ref["name"])); err != nil {
				return nil, nil, "", bad
			}
		}
	}
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		volume := deploymentplan.Map(raw)
		if ref := deploymentplan.Map(volume["secret"]); len(ref) > 0 {
			if _, err := load("Secret", ns, deploymentplan.String(ref["secretName"])); err != nil {
				return nil, nil, "", bad
			}
		} else if ref := deploymentplan.Map(volume["configMap"]); len(ref) > 0 {
			if _, err := load("ConfigMap", ns, deploymentplan.String(ref["name"])); err != nil {
				return nil, nil, "", bad
			}
		} else if _, err := isolatedInitialPKITokenProjection(volume); err != nil {
			return nil, nil, "", bad
		}
	}
	if _, err := load("Namespace", "", ns); err != nil {
		return nil, nil, "", bad
	}
	if _, err := load("ServiceAccount", ns, c.name); err != nil {
		return nil, nil, "", bad
	}
	original := deploymentplan.Clone(deployment)
	delete(original, "status")
	// The Deployment is separately normalized because its status is our own
	// observation. Other object UID/content changes invalidate the runtime.
	delete(inventory, "Deployment/"+ns+"/"+c.name)
	digest := deploymentplan.Digest(deploymentplan.Object{"deployment": original, "inventory": inventory})
	return deployment, inventory, digest, nil
}

func isolatedInitialPKITokenProjection(volume deploymentplan.Object) (deploymentplan.Object, error) {
	bad := errors.New("isolated initial PKI projected token is outside its declared envelope")
	projected := deploymentplan.Map(volume["projected"])
	if len(volume) != 2 || volume["name"] != "openbao-auth" || len(projected) != 2 || projected["defaultMode"] != float64(0440) {
		return nil, bad
	}
	sources := certIssuerObjectList(projected["sources"])
	if len(sources) != 1 {
		return nil, bad
	}
	source := deploymentplan.Map(sources[0])
	token := deploymentplan.Map(source["serviceAccountToken"])
	ttl, ttlOK := token["expirationSeconds"].(float64)
	if len(source) != 1 || len(token) != 3 || token["audience"] != "openbao" || token["path"] != "token" || !ttlOK || ttl < 600 || ttl > 3600 || ttl != float64(int64(ttl)) {
		return nil, bad
	}
	return projected, nil
}

func (c *isolatedPKIRuntime) start(ctx context.Context, deployment deploymentplan.Object, inventory map[string]deploymentplan.Object, digest string) error {
	bad := func(stage string) error { return errors.New("isolated initial PKI runtime rejected: " + stage) }
	if !c.networkOwned(ctx) {
		return bad("network-owner")
	}
	raw, err := exec.CommandContext(ctx, c.docker, "image", "inspect", "--format", "{{.Id}}|{{.Os}}/{{.Architecture}}", c.image).Output()
	if err != nil || strings.TrimSpace(string(raw)) != isolatedPKINativeConfig+"|linux/amd64" {
		return bad("selected-image")
	}
	pod := environmentPKIPod(deployment)
	if err := validateIsolatedInitialRuntimePod(pod, c.name); err != nil {
		return err
	}
	containers := certIssuerObjectList(pod["containers"])
	if len(containers) != 1 {
		return bad("container-count")
	}
	container := deploymentplan.Map(containers[0])
	probe := deploymentplan.Map(container["readinessProbe"])
	socket := deploymentplan.Map(probe["tcpSocket"])
	if len(socket) != 1 || socket["port"] != "tls" {
		return bad("native-tcp-probe")
	}
	for key := range probe {
		if key != "tcpSocket" && key != "periodSeconds" {
			return bad("native-probe-envelope")
		}
	}
	ports := certIssuerObjectList(container["ports"])
	if len(ports) != 1 || deploymentplan.Map(ports[0])["name"] != "tls" || deploymentplan.Map(ports[0])["containerPort"] != float64(c.port) {
		return bad("native-port")
	}
	values, err := isolatedRenderedContainerEnvironment(container, c.namespace(), inventory)
	if err != nil {
		return err
	}
	for key, want := range map[string]string{"PKI_LISTEN_ADDR": ":" + strconv.Itoa(c.port), "PKI_SERVER_CERT": "/run/pki-create/tls.crt", "PKI_SERVER_KEY": "/run/pki-create/tls.key", "PKI_CLIENT_CA": "/run/pki-create/ca.crt", "PKI_ACCOUNT_MANAGER_PUBLIC_KEY": "/run/platform-key/public.pem", "OPENBAO_CACERT": "/run/openbao-ca/ca.crt", "OPENBAO_AUTH_METHOD": "kubernetes", "OPENBAO_ADDR": "https://openbao." + c.stack + "-secrets.svc:8200", "OPENBAO_SERVICE_ACCOUNT_TOKEN_FILE": "/run/openbao-auth/token"} {
		if values[key] != want {
			return bad("native-paths")
		}
	}
	security, fsGroup, err := isolatedRenderedSecurityAndResources(pod, container)
	if err != nil {
		return err
	}
	// Keep this runner restricted to the four actual initial listener mounts.
	declared := map[string]deploymentplan.Object{}
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		volume := deploymentplan.Map(raw)
		name := deploymentplan.String(volume["name"])
		if name == "" || declared[name] != nil {
			return bad("initial-volume-inventory")
		}
		declared[name] = volume
	}
	if len(declared) != 4 {
		return bad("initial-volume-count")
	}
	for name, expected := range map[string]deploymentplan.Object{
		"transport":    {"name": "transport", "secret": deploymentplan.Object{"secretName": "pki-create-" + c.name + "-transport", "defaultMode": float64(0440)}},
		"platform-key": {"name": "platform-key", "secret": deploymentplan.Object{"secretName": "pki-platform-key", "defaultMode": float64(0444)}},
		"openbao-ca":   {"name": "openbao-ca", "configMap": deploymentplan.Object{"name": "pki-openbao-transport-ca"}},
	} {
		if deploymentplan.Digest(declared[name]) != deploymentplan.Digest(expected) {
			return bad("initial-volume-source")
		}
	}
	if _, err := isolatedInitialPKITokenProjection(declared["openbao-auth"]); err != nil {
		return err
	}
	mounts := certIssuerObjectList(container["volumeMounts"])
	if len(mounts) != 4 {
		return bad("initial-mount-count")
	}
	expectedMounts := map[string]string{"transport": "/run/pki-create", "platform-key": "/run/platform-key", "openbao-ca": "/run/openbao-ca", "openbao-auth": "/run/openbao-auth"}
	for _, raw := range mounts {
		mount := deploymentplan.Map(raw)
		name := deploymentplan.String(mount["name"])
		expected := expectedMounts[name]
		if expected == "" || mount["mountPath"] != expected {
			return bad("initial-mount-path")
		}
		delete(expectedMounts, name)
	}
	if len(expectedMounts) != 0 {
		return bad("initial-mount-inventory")
	}

	if deploymentplan.Map(pod["securityContext"])["runAsUser"] != float64(10001) || deploymentplan.Map(pod["securityContext"])["runAsGroup"] != float64(10001) {
		return bad("native-user")
	}
	uid := deploymentplan.String(deploymentplan.Map(deployment["metadata"])["uid"])
	intent, err := os.OpenFile(filepath.Join(c.root, "pki-intent-"+c.name+"-"+uid), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return bad("original-intent")
	}
	if _, err := io.WriteString(intent, digest+"\n"); err != nil {
		_ = intent.Close()
		return bad("intent-write")
	}
	if intent.Close() != nil {
		return bad("intent-close")
	}
	c.original = digest
	c.captureNativeInputs(deployment, inventory)
	if c.kubeAPI == nil {
		return bad("kubernetes-token-source")
	}
	account := inventory["ServiceAccount/"+c.namespace()+"/"+c.name]
	accountUID := deploymentplan.String(deploymentplan.Map(account["metadata"])["uid"])
	// Pass the captured owner explicitly. Token issuance may not silently adopt
	// a replaced ServiceAccount between reading the template and projecting it.
	tokenSpec := deploymentplan.Map(deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(declared["openbao-auth"]["projected"])["sources"])[0])["serviceAccountToken"])
	ttl := time.Duration(int64(tokenSpec["expirationSeconds"].(float64))) * time.Second
	token, err := c.kubeAPI.serviceAccountToken(c.namespace(), c.name, accountUID, "openbao", ttl)
	if err != nil || token == "" {
		return bad("original-service-account-token")
	}
	projected := map[string]map[string]string{"openbao-auth": {"token": token}}
	if _, _, current, err := c.load(); err != nil || current != digest {
		return bad("projection-owner-changed")
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return bad("nonce")
	}
	name := "rtk-pki-" + c.name + "-" + hex.EncodeToString(nonce[:])
	c.pendingName, c.deploymentUID = name, uid
	args := []string{"run", "--detach", "--platform", "linux/amd64", "--pull=never", "--name", name, "--label", "rtk.test.owner=" + c.owner, "--label", "rtk.test.deployment=" + uid, "--network", c.network, "--network-alias", c.name + "." + c.namespace() + ".svc", "--network-alias", c.name + "." + c.namespace() + ".svc.cluster.local"}
	args = append(args, security...)
	env, err := os.CreateTemp(c.root, ".pki-"+c.name+"-env-")
	if err != nil {
		return bad("environment-file")
	}
	defer os.Remove(env.Name())
	if env.Chmod(0600) != nil {
		_ = env.Close()
		return bad("environment-mode")
	}
	for _, key := range sortedMapKeys(values) {
		if _, err := fmt.Fprintf(env, "%s=%s\n", key, values[key]); err != nil {
			_ = env.Close()
			return bad("environment-write")
		}
	}
	if env.Close() != nil {
		return bad("environment-close")
	}
	args = append(args, "--env-file", env.Name())
	volumes := map[string]deploymentplan.Object{}
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		volume := deploymentplan.Map(raw)
		name := deploymentplan.String(volume["name"])
		if name == "" || volumes[name] != nil {
			return bad("volume-name")
		}
		volumes[name] = volume
	}
	mounted := map[string]bool{}
	for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
		mount := deploymentplan.Map(raw)
		name := deploymentplan.String(mount["name"])
		target := deploymentplan.String(mount["mountPath"])
		if len(mount) != 3 || mount["readOnly"] != true || volumes[name] == nil || mounted[name] || !strings.HasPrefix(target, "/") || target != path.Clean(target) || strings.ContainsAny(target, ",\r\n\x00") {
			return bad("volume-mount")
		}
		mounted[name] = true
		volume, objects := volumes[name], inventory
		if volume["projected"] != nil {
			if _, err := isolatedInitialPKITokenProjection(volume); err != nil {
				return err
			}
			// This in-memory projection envelope is never written to Kubernetes;
			// the observed Pod retains its original projected-volume declaration.
			secretName := "isolated-projected-" + c.name
			objects = map[string]deploymentplan.Object{"Secret/" + c.namespace() + "/" + secretName: {"kind": "Secret", "stringData": deploymentplan.Object{"token": projected[name]["token"]}}}
			volume = deploymentplan.Object{"name": name, "secret": deploymentplan.Object{"secretName": secretName, "defaultMode": float64(0440)}}
		}
		actual, err := c.projectVolume(ctx, c.namespace(), volume, objects, fsGroup)
		if err != nil {
			return err
		}
		if files := projected[name]; files != nil {
			stop, err := c.kubeAPI.TrackProjectedTokenVolume(ctx, c.docker, c.image, actual, c.owner, c.namespace(), pod, name, files, fsGroup)
			if err != nil {
				return err
			}
			c.projectionStops = append(c.projectionStops, stop)
		}
		args = append(args, "--mount", "type=volume,src="+actual+",dst="+target+",readonly")
	}
	if len(mounted) != len(volumes) {
		return bad("unmounted-volume")
	}
	if _, _, current, err := c.load(); err != nil || current != digest {
		return bad("launch-owner-changed")
	}
	args = append(args, "--entrypoint", "/app/pkicontroller", c.image)
	raw, err = exec.CommandContext(ctx, c.docker, args...).Output()
	id := strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
		return bad("native-start")
	}
	c.container = id
	if err := c.inspect(ctx); err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return bad("proxy-listener")
	}
	c.listener, c.target = listener, listener.Addr().String()
	c.endpointURL = c.target
	transportCtx, cancel := context.WithCancel(context.Background())
	c.nativeCancel = cancel
	go func() { _ = serveIsolatedNativeTCP(transportCtx, listener, c.docker, c.owner, id, c.port, c.inspect) }()
	return nil
}

func (c *isolatedPKIRuntime) inspect(ctx context.Context) error {
	bad := errors.New("isolated initial PKI actual process unavailable")
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(c.container) || !c.networkOwned(ctx) {
		return bad
	}
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .State.StartedAt}},{{json (index .Config.Labels "rtk.test.owner")}},{{json .HostConfig.NetworkMode}},{{json .Config.User}},{{json (index .Config.Labels "rtk.test.deployment")}}]`
	raw, err := exec.CommandContext(ctx, c.docker, "inspect", "--format", format, c.container).Output()
	var actual []any
	if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 9 || actual[0] != c.container || actual[1] != isolatedPKINativeConfig || actual[2] != c.image || actual[3] != true || actual[5] != c.owner || actual[6] != c.network || actual[7] != "10001:10001" || actual[8] != c.deploymentUID {
		return bad
	}
	started := deploymentplan.String(actual[4])
	if _, err := time.Parse(time.RFC3339Nano, started); err != nil {
		return bad
	}
	if c.startedAt != "" && c.startedAt != started {
		return bad
	}
	if c.startedAt == "" {
		c.startedAt, c.imageID = started, deploymentplan.String(actual[1])
	}
	return nil
}

func (c *isolatedPKIRuntime) nativeReady(ctx context.Context, inventory map[string]deploymentplan.Object) error {
	bad := errors.New("isolated initial PKI native TLS readiness unavailable")
	if c.target == "" || c.inspect(ctx) != nil {
		return bad
	}
	transport := inventory["Secret/"+c.namespace()+"/pki-create-"+c.name+"-transport"]
	if transport == nil {
		return bad
	}
	values, err := isolatedRenderedObjectValues(transport)
	if err != nil {
		return bad
	}
	certificate, err := tls.X509KeyPair([]byte(values["tls.crt"]), []byte(values["tls.key"]))
	if err != nil || len(certificate.Certificate) == 0 {
		return bad
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(values["ca.crt"])) {
		return bad
	}
	dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: 2 * time.Second}, Config: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.name + "." + c.namespace() + ".svc", RootCAs: roots, Certificates: []tls.Certificate{certificate}}}
	conn, err := dialer.DialContext(ctx, "tcp4", c.target)
	if err != nil {
		return bad
	}
	defer conn.Close()
	actual, ok := conn.(*tls.Conn)
	if !ok {
		return bad
	}
	state := actual.ConnectionState()
	if len(state.PeerCertificates) == 0 || !bytes.Equal(state.PeerCertificates[0].Raw, certificate.Certificate[0]) {
		return bad
	}
	return c.inspect(ctx)
}

func (c *isolatedPKIRuntime) observe(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	deployment, inventory, digest, err := c.load()
	if err != nil {
		return err
	}
	if c.original != "" && c.original != digest {
		return errors.New("isolated initial PKI original owner or configuration changed")
	}
	if c.container == "" {
		if err := c.start(ctx, deployment, inventory, digest); err != nil {
			return err
		}
	}
	ready := false
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); {
		if c.nativeReady(ctx, inventory) == nil {
			ready = true
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	if !ready {
		c.retainPKILogs()
		return errors.New("isolated initial PKI native listener did not become ready")
	}
	return c.recordObservation(ctx, deployment, inventory)
}

// endpoint forwards raw TLS bytes; authentication remains with the actual
// native client. Asking for a tunnel never starts or restarts a process.
func (c *isolatedPKIRuntime) endpoint(ctx context.Context, namespace, resource string, remotePort int) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if namespace != c.namespace() || resource != "deployment/"+c.name || remotePort != c.port || c.listener == nil {
		return "", errors.New("isolated initial PKI tunnel scope rejected")
	}
	_, inventory, digest, err := c.load()
	if err != nil || digest != c.original {
		return "", errors.New("isolated initial PKI tunnel original owner changed")
	}
	if err := c.nativeReady(ctx, inventory); err != nil {
		return "", err
	}
	return c.endpointURL, nil
}

func (c *isolatedPKIRuntime) recordObservation(ctx context.Context, original deploymentplan.Object, inventory map[string]deploymentplan.Object) error {
	bad := errors.New("isolated initial PKI observation owner changed")
	if c.container == "" || c.imageID != isolatedPKINativeConfig || c.startedAt == "" || c.nativeReady(ctx, inventory) != nil {
		return bad
	}
	lock, err := os.OpenFile(filepath.Join(c.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		return bad
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	current, _, digest, err := c.load()
	if err != nil || digest != c.original || !deploymentplan.Matches(original, current) {
		return bad
	}
	rsName, podName := c.name+"-isolated", c.name+"-isolated-0"
	if c.replicaUID == "" {
		for _, name := range []string{"ReplicaSet_" + c.namespace() + "_" + rsName + ".json", "Pod_" + c.namespace() + "_" + podName + ".json"} {
			if _, err := os.Lstat(filepath.Join(c.objects, name)); !os.IsNotExist(err) {
				return bad
			}
		}
		c.replicaUID, err = isolatedOpenBaoMockUUID()
		if err != nil {
			return err
		}
		c.podUID, err = isolatedOpenBaoMockUUID()
		if err != nil {
			return err
		}
	} else {
		var rs, pod deploymentplan.Object
		if readExecutionJSON(filepath.Join(c.objects, "ReplicaSet_"+c.namespace()+"_"+rsName+".json"), &rs) != nil || readExecutionJSON(filepath.Join(c.objects, "Pod_"+c.namespace()+"_"+podName+".json"), &pod) != nil || deploymentplan.Map(rs["metadata"])["uid"] != c.replicaUID || deploymentplan.Map(pod["metadata"])["uid"] != c.podUID || !isolatedAccountControllerOwner(rs, "Deployment", c.name, c.deploymentUID) || !isolatedAccountControllerOwner(pod, "ReplicaSet", rsName, c.replicaUID) || deploymentplan.Digest(pod["spec"]) != deploymentplan.Digest(environmentPKIPod(current)) {
			return bad
		}
	}
	status, err := isolatedFoundationControllerStatus(current, c.deploymentUID, true)
	if err != nil {
		return err
	}
	labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(current["spec"])["template"])["metadata"])["labels"]))
	rs := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": rsName, "namespace": c.namespace(), "uid": c.replicaUID, "resourceVersion": "isolated-native-process", "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "name": c.name, "uid": c.deploymentUID, "controller": true}}}}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": podName, "namespace": c.namespace(), "uid": c.podUID, "resourceVersion": "isolated-native-process", "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": rsName, "uid": c.replicaUID, "controller": true}}}, "spec": deploymentplan.Clone(environmentPKIPod(current)), "status": deploymentplan.Object{"phase": "Running", "conditions": []any{deploymentplan.Object{"type": "Ready", "status": "True"}}, "containerStatuses": []any{deploymentplan.Object{"name": c.name, "image": c.image, "imageID": c.imageID, "containerID": "docker://" + c.container, "ready": true, "started": true, "state": deploymentplan.Object{"running": deploymentplan.Object{"startedAt": c.startedAt}}}}}}
	current["status"] = status
	for _, object := range []deploymentplan.Object{rs, pod, current} {
		meta := deploymentplan.Map(object["metadata"])
		if err := c.writeObject(filepath.Join(c.objects, deploymentplan.String(object["kind"])+"_"+c.namespace()+"_"+deploymentplan.String(meta["name"])+".json"), object); err != nil {
			return err
		}
	}
	return nil
}

func (c *isolatedPKIRuntime) retainPKILogs() {
	if c.container == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	file, err := os.OpenFile(filepath.Join(c.root, "pki-"+c.name+"-native.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	cmd := exec.CommandContext(ctx, c.docker, "logs", c.container)
	cmd.Stdout, cmd.Stderr = file, file
	_ = cmd.Run()
}

func TestIsolatedPKIRuntimeRejectsMissingProcessAndForeignProjection(t *testing.T) {
	c := &isolatedPKIRuntime{isolatedAccountRuntime: &isolatedAccountRuntime{stack: "video-cloud-dev"}, name: "pki-controller", port: 18446}
	if c.nativeReady(t.Context(), nil) == nil {
		t.Fatal("missing native listener accepted")
	}
	if c.recordObservation(t.Context(), nil, nil) == nil {
		t.Fatal("missing native process produced readiness")
	}
	c.container, c.imageID, c.startedAt = strings.Repeat("b", 64), isolatedPKINativeConfig, time.Now().UTC().Format(time.RFC3339Nano)
	if c.recordObservation(t.Context(), nil, nil) == nil {
		t.Fatal("stale native process evidence produced readiness")
	}
	valid := deploymentplan.Object{"name": "openbao-auth", "projected": deploymentplan.Object{"defaultMode": float64(0440), "sources": []any{deploymentplan.Object{"serviceAccountToken": deploymentplan.Object{"audience": "openbao", "expirationSeconds": float64(3600), "path": "token"}}}}}
	if _, err := isolatedInitialPKITokenProjection(valid); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"audience", "path", "expirationSeconds"} {
		foreign := deploymentplan.Clone(valid)
		token := deploymentplan.Map(deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(foreign["projected"])["sources"])[0])["serviceAccountToken"])
		token[change] = "foreign"
		if _, err := isolatedInitialPKITokenProjection(foreign); err == nil {
			t.Fatal("foreign projected token configuration accepted", change)
		}
	}
}

func TestIsolatedPKIRuntimeFencesOriginalNamespaceAndServiceAccount(t *testing.T) {
	for _, kind := range []string{"Namespace", "ServiceAccount", "Secret"} {
		t.Run(kind, func(t *testing.T) {
			root, objects := t.TempDir(), t.TempDir()
			for _, dir := range []string{root, objects} {
				if err := os.Chmod(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			base := &isolatedAccountRuntime{root: root, objects: objects, stack: "video-cloud-dev", image: isolatedPKINativeImage}
			c := &isolatedPKIRuntime{isolatedAccountRuntime: base, name: "pki-controller", port: 18446}
			ns := c.namespace()
			deployment := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": deploymentplan.Object{"name": c.name, "namespace": ns, "uid": "original-controller", "generation": float64(1)}, "spec": deploymentplan.Object{"replicas": float64(1), "template": deploymentplan.Object{"metadata": deploymentplan.Object{"labels": deploymentplan.Object{"app.kubernetes.io/name": c.name, "rtk.realtek.com/stack": c.stack}}, "spec": deploymentplan.Object{"automountServiceAccountToken": false, "serviceAccountName": c.name, "containers": []any{deploymentplan.Object{"name": c.name, "image": c.image, "command": []any{"/app/pkicontroller"}, "env": []any{deploymentplan.Object{"name": "PKI_DATABASE_URL", "valueFrom": deploymentplan.Object{"secretKeyRef": deploymentplan.Object{"name": "pki-controller-database", "key": "url"}}}}}}}}}}
			namespace := deploymentplan.Object{"kind": "Namespace", "metadata": deploymentplan.Object{"name": ns, "uid": "original-namespace"}}
			account := deploymentplan.Object{"kind": "ServiceAccount", "metadata": deploymentplan.Object{"name": c.name, "namespace": ns, "uid": "original-account"}}
			secret := deploymentplan.Object{"kind": "Secret", "metadata": deploymentplan.Object{"name": "pki-controller-database", "namespace": ns, "uid": "original-database"}, "stringData": deploymentplan.Object{"url": "synthetic"}}
			for _, object := range []deploymentplan.Object{deployment, namespace, account, secret} {
				meta := deploymentplan.Map(object["metadata"])
				if err := c.writeObject(filepath.Join(objects, deploymentplan.String(object["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"), object); err != nil {
					t.Fatal(err)
				}
			}
			_, _, digest, err := c.load()
			if err != nil {
				t.Fatal(err)
			}
			c.original = digest
			changed := map[string]deploymentplan.Object{"Namespace": namespace, "ServiceAccount": account, "Secret": secret}[kind]
			meta := deploymentplan.Map(changed["metadata"])
			meta["uid"] = "replacement-owner"
			if err := c.writeObject(filepath.Join(objects, kind+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"), changed); err != nil {
				t.Fatal(err)
			}
			if err := c.observe(t.Context()); err == nil || !strings.Contains(err.Error(), "original owner or configuration changed") {
				t.Fatal("replacement native owner reached execution", err)
			}
			if c.container != "" || len(c.volumes) != 0 {
				t.Fatal("replaced owner launched native resources")
			}
			if _, err := os.Lstat(filepath.Join(objects, "Pod_"+ns+"_"+c.name+"-isolated-0.json")); !os.IsNotExist(err) {
				t.Fatal("replaced owner produced readiness")
			}
		})
	}
}
