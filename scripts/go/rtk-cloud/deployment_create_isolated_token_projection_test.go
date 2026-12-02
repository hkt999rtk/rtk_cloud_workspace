package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This models only kubelet's refresh of an already declared projected token.
// The original external Kubernetes signer and resource UIDs remain unchanged.
// Native clients must reload the actual file and perform their own auth/ACKs.
type isolatedTokenProjection struct {
	api                                                                        *isolatedKubernetesAPI
	docker, image, volume, owner, namespace, namespaceUID, account, accountUID string
	mode, group                                                                int64
	files                                                                      map[string]string // hashes only; JWT bytes are never retained here
	tokens                                                                     map[string]*isolatedProjectedToken
	next                                                                       time.Time
	generation                                                                 string
	mu                                                                         sync.Mutex
	ctx                                                                        context.Context
	cancel                                                                     context.CancelFunc
	done                                                                       chan struct{}
	stopOnce                                                                   sync.Once
	helper                                                                     string
}

type isolatedProjectedToken struct {
	audience string
	ttl      time.Duration
	next     time.Time
}

func isolatedProjectedTokenPath(name string) bool {
	if name == "" {
		return false
	}
	valid := regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	for _, component := range strings.Split(name, "/") {
		if !valid.MatchString(component) || strings.HasPrefix(component, ".") {
			return false
		}
	}
	return true
}

type isolatedProjectedClaims struct {
	NamespaceUID    string   `json:"rtk.test/namespace-uid"`
	Issuer          string   `json:"iss"`
	Subject         string   `json:"sub"`
	Audience        []string `json:"aud"`
	Issued, Expires int64
	Kubernetes      struct {
		Namespace      string                     `json:"namespace"`
		ServiceAccount struct{ Name, UID string } `json:"serviceaccount"`
	} `json:"kubernetes.io"`
}

func (f *isolatedKubernetesAPI) ownProjectedClaims(token string) (isolatedProjectedClaims, error) {
	var claims isolatedProjectedClaims
	bad := errors.New("projected token does not belong to the original fixture signer")
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(token) > 32<<10 {
		return claims, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var wire struct {
		isolatedProjectedClaims
		Issued  int64 `json:"iat"`
		Expires int64 `json:"exp"`
	}
	if err != nil || json.Unmarshal(raw, &wire) != nil {
		return claims, bad
	}
	claims = wire.isolatedProjectedClaims
	claims.Issued, claims.Expires = wire.Issued, wire.Expires
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil || f.key == nil || rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, sum[:], signature) != nil || claims.Issuer != isolatedKubernetesAPIAudience || claims.NamespaceUID == "" || claims.Issued <= 0 || claims.Expires <= time.Now().Unix() {
		return claims, bad
	}
	return claims, nil
}

// The caller passes the exact declared Pod and bytes just projected into this
// actual owned volume. Every token retains its own declared audience/lifetime;
// all due tokens are validated and minted before one atomic volume publication.
func (f *isolatedKubernetesAPI) TrackProjectedTokenVolume(ctx context.Context, docker, image, volume, owner, namespace string, pod deploymentplan.Object, volumeName string, files map[string]string, group int64) (func(), error) {
	bad := errors.New("owned declared projected token rotation unavailable")
	valid := regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	if f == nil || !validIsolatedKubernetesDirectory(f.Root) || !filepath.IsAbs(docker) || !immutableEnvironmentImage.MatchString(image) || !valid.MatchString(volume) || !valid.MatchString(owner) || group < 0 {
		return nil, bad
	}
	var projected deploymentplan.Object
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		v := deploymentplan.Map(raw)
		if v["name"] == volumeName {
			if projected != nil {
				return nil, bad
			}
			projected = deploymentplan.Map(v["projected"])
		}
	}
	if projected == nil {
		return nil, bad
	}
	mode := int64(0644)
	if n, ok := projected["defaultMode"].(float64); ok && n >= 0 && n <= 0777 && n == float64(int64(n)) {
		mode = int64(n)
	} else if projected["defaultMode"] != nil {
		return nil, bad
	}
	mode |= 0040
	account := deploymentplan.String(pod["serviceAccountName"])
	if account == "" {
		account = "default"
	}
	p := &isolatedTokenProjection{api: f, docker: docker, image: image, volume: volume, owner: owner, namespace: namespace, account: account, mode: mode, group: group, files: map[string]string{}, tokens: map[string]*isolatedProjectedToken{}, done: make(chan struct{})}
	for _, raw := range certIssuerObjectList(projected["sources"]) {
		token := deploymentplan.Map(deploymentplan.Map(raw)["serviceAccountToken"])
		if len(token) == 0 {
			continue
		}
		path := deploymentplan.String(token["path"])
		if !isolatedProjectedTokenPath(path) || p.tokens[path] != nil {
			return nil, bad
		}
		ttl := time.Hour
		if n, ok := token["expirationSeconds"].(float64); ok && n >= 600 && n <= float64(int64((1<<63-1)/time.Second)) && n == float64(int64(n)) {
			ttl = time.Duration(int64(n)) * time.Second
		} else if token["expirationSeconds"] != nil {
			return nil, bad
		}
		audience := deploymentplan.String(token["audience"])
		if audience == "" {
			audience = isolatedKubernetesAPIAudience
		}
		claims, err := f.ownProjectedClaims(files[path])
		if err != nil || claims.Kubernetes.Namespace != namespace || claims.Kubernetes.ServiceAccount.Name != account || claims.Kubernetes.ServiceAccount.UID == "" || claims.Subject != "system:serviceaccount:"+namespace+":"+account || len(claims.Audience) != 1 || claims.Audience[0] != audience || claims.Expires-claims.Issued != int64(ttl/time.Second) {
			return nil, bad
		}
		if len(p.tokens) > 0 && (p.namespaceUID != claims.NamespaceUID || p.accountUID != claims.Kubernetes.ServiceAccount.UID) {
			return nil, bad
		}
		p.namespaceUID, p.accountUID = claims.NamespaceUID, claims.Kubernetes.ServiceAccount.UID
		p.tokens[path] = &isolatedProjectedToken{audience: audience, ttl: ttl, next: time.Unix(claims.Issued, 0).Add(ttl * 4 / 5)}
	}
	if len(p.tokens) == 0 {
		return nil, bad
	}
	for name, value := range files {
		if !isolatedProjectedTokenPath(name) {
			return nil, bad
		}
		for other := range files {
			if other != name && strings.HasPrefix(other, name+"/") {
				return nil, bad
			}
		}
		p.files[name] = environmentPreflightBytesSHA256([]byte(value))
	}
	p.schedule()
	background, cancel := context.WithCancel(f.t.Context())
	p.ctx, p.cancel = background, cancel
	if err := p.publish(ctx, "check", nil); err != nil {
		cancel()
		return nil, err
	}
	f.projectionMu.Lock()
	if f.projections == nil {
		f.projections = map[string]*isolatedTokenProjection{}
	}
	if f.projections[volume] != nil {
		f.projectionMu.Unlock()
		cancel()
		return nil, bad
	}
	f.projections[volume] = p
	f.projectionMu.Unlock()
	go p.loop()
	stop := func() {
		p.stopOnce.Do(func() {
			p.cancel()
			<-p.done
			p.mu.Lock()
			p.cleanupHelper()
			p.mu.Unlock()
			f.projectionMu.Lock()
			delete(f.projections, volume)
			f.projectionMu.Unlock()
		})
	}
	f.t.Cleanup(stop)
	return stop, nil
}

func (p *isolatedTokenProjection) schedule() {
	p.next = time.Time{}
	for _, token := range p.tokens {
		if p.next.IsZero() || token.next.Before(p.next) {
			p.next = token.next
		}
	}
}

func (p *isolatedTokenProjection) loop() {
	defer close(p.done)
	for {
		p.mu.Lock()
		due := p.next
		p.mu.Unlock()
		timer := time.NewTimer(time.Until(due))
		select {
		case <-p.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if err := p.refresh(p.ctx, time.Now()); err != nil {
			if p.ctx.Err() != nil {
				return
			}
			p.api.projectionMu.Lock()
			p.api.projectionErr = errors.New("native projected token rotation failed")
			if p.api.projectionErrors == nil {
				p.api.projectionErrors = map[string]error{}
			}
			p.api.projectionErrors[p.volume] = p.api.projectionErr
			p.api.projectionMu.Unlock()
			reason := isolatedProjectionFailureReason(err)
			file, e := os.OpenFile(filepath.Join(p.api.Root, "projected-token-errors.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if e == nil {
				_, _ = fmt.Fprintf(file, "projected token refresh failed namespace=%s serviceaccount=%s volume=%s reason=%s\n", p.namespace, p.account, p.volume, reason)
				_ = file.Close()
			}
			p.api.t.Errorf("isolated projected token refresh failed: %s; private diagnostic retained", reason)
			return
		}
	}
}

// Never copy unknown error text into logs: errors can contain credentials.
func isolatedProjectionFailureReason(err error) string {
	if err == nil {
		return "unclassified"
	}
	switch err.Error() {
	case "original projected token owner unavailable", "refreshed token verification failed", "projection volume inspection unavailable", "projection volume ownership mismatch", "projection writer timed out", "projection writer rejected filesystem", "projection writer or docker failed", "original owned projected token filesystem unavailable":
		return err.Error()
	default:
		return "unclassified"
	}
}

// Inject only the scheduler time for focused tests. Minting retains the normal
// current issue time and the Pod's exact declared token lifetime.
func (p *isolatedTokenProjection) refresh(ctx context.Context, at time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if at.Before(p.next) {
		return nil
	}
	replacements := map[string]string{}
	next := map[string]time.Time{}
	for _, path := range sortedMapKeys(p.files) {
		declared := p.tokens[path]
		if declared == nil {
			continue
		}
		if at.Before(declared.next) {
			continue
		}
		token, err := p.api.serviceAccountToken(p.namespace, p.account, p.accountUID, declared.audience, declared.ttl, p.namespaceUID)
		if err != nil {
			return errors.New("original projected token owner unavailable")
		}
		claims, err := p.api.ownProjectedClaims(token)
		if err != nil {
			return errors.New("refreshed token verification failed")
		}
		replacements[path] = token
		next[path] = time.Unix(claims.Issued, 0).Add(declared.ttl * 4 / 5)
	}
	if err := p.publish(ctx, "refresh", replacements); err != nil {
		return err
	}
	for path, token := range replacements {
		p.files[path] = environmentPreflightBytesSHA256([]byte(token))
		p.tokens[path].next = next[path]
	}
	p.schedule()
	return nil
}

// A generation contains all declared files. The only publication during a
// refresh is the kubelet-style ..data symlink replacement; reader mounts stay
// readonly and unchanged CA files retain their exact bytes, ownership and mode.
const isolatedProjectedTokenAtomicWriter = `set -eu
phase=$1; previous=$2; next=$3; mode=$4; group=$5; shift 5
link_target() {
 name=$1; target=..data/$name; parent=$name
 while [ "${parent#*/}" != "$parent" ]; do target=../$target; parent=${parent%/*}; done
}
verify_files() {
 stage=$1; shift
 while [ "$#" -gt 0 ]; do
  name=$1; old_hash=$2; new_hash=$3; shift 3
  parent=${name%/*}
  if [ "$parent" != "$name" ]; then
   while :; do [ -d "/projection/$parent" ] && [ ! -L "/projection/$parent" ]; [ "${parent#*/}" != "$parent" ] || break; parent=${parent%/*}; done
  fi
  [ -f "/projection/$name" ]
  if [ "$phase" = check ] && [ "$stage" = before ]; then [ ! -L "/projection/$name" ]
  else link_target "$name"; [ -L "/projection/$name" ] && [ "$(readlink "/projection/$name")" = "$target" ]; fi
  [ "$(stat -Lc '%u:%g:%a' "/projection/$name")" = "0:$group:$mode" ]
  hash=$old_hash; [ "$stage" != after ] || hash=$new_hash
  actual=$(sha256sum "/projection/$name"); [ "${actual%% *}" = "$hash" ]
 done
}
if [ "$phase" = check ]; then [ ! -e /projection/..data ] && [ ! -L /projection/..data ]
else [ -L /projection/..data ] && [ "$(readlink /projection/..data)" = "$previous" ] && [ -d "/projection/$previous" ] && [ ! -L "/projection/$previous" ]; fi
verify_files before "$@"
next_dir=/projection/$next
[ ! -e "$next_dir" ] && [ ! -L "$next_dir" ]
[ ! -e /projection/..data-next ] && [ ! -L /projection/..data-next ]
umask 077
mkdir -m 0755 "$next_dir"; chown "0:$group" "$next_dir"
committed=no
trap '[ "$committed" = yes ] || rm -rf "$next_dir"; rm -f /projection/..data-next' EXIT
copy_files() {
 while [ "$#" -gt 0 ]; do
  name=$1; shift 3
  parent=${name%/*}
  if [ "$parent" != "$name" ]; then mkdir -p "$next_dir/$parent"; chmod 0755 "$next_dir/$parent"; fi
  cp "/projection/$name" "$next_dir/$name"; chown "0:$group" "$next_dir/$name"; chmod "$mode" "$next_dir/$name"
 done
}
copy_files "$@"
tar --extract --file - --directory "$next_dir" --same-owner --same-permissions
check_next() {
 while [ "$#" -gt 0 ]; do
  name=$1; hash=$3; shift 3
  [ -f "$next_dir/$name" ] && [ ! -L "$next_dir/$name" ]
  [ "$(stat -Lc '%u:%g:%a' "$next_dir/$name")" = "0:$group:$mode" ]
  actual=$(sha256sum "$next_dir/$name"); [ "${actual%% *}" = "$hash" ]
 done
}
check_next "$@"
ln -s "$next" /projection/..data-next
mv -Tf /projection/..data-next /projection/..data
committed=yes
create_links() {
 while [ "$#" -gt 0 ]; do
  name=$1; shift 3
  link_target "$name"; rm "/projection/$name"; ln -s "$target" "/projection/$name"
 done
}
if [ "$phase" = check ]; then create_links "$@"; fi
verify_files after "$@"
`

func (p *isolatedTokenProjection) publish(ctx context.Context, phase string, replacements map[string]string) error {
	bad := errors.New("original owned projected token filesystem unavailable")
	owner, err := exec.CommandContext(ctx, p.docker, "volume", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, p.volume).Output()
	if err != nil {
		return errors.New("projection volume inspection unavailable")
	}
	if strings.TrimSpace(string(owner)) != p.owner {
		return errors.New("projection volume ownership mismatch")
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return bad
	}
	suffix := hex.EncodeToString(nonce[:])
	p.helper = "rtk-token-rotation-" + suffix
	generation := "..rtk-tokens-" + suffix
	var payload bytes.Buffer
	tw := tar.NewWriter(&payload)
	for _, name := range sortedMapKeys(replacements) {
		value := replacements[name]
		if p.tokens[name] == nil || !isolatedProjectedTokenPath(name) {
			return bad
		}
		if tw.WriteHeader(&tar.Header{Name: name, Mode: p.mode, Uid: 0, Gid: int(p.group), Size: int64(len(value)), Typeflag: tar.TypeReg}) != nil {
			return bad
		}
		if _, err := io.WriteString(tw, value); err != nil {
			return bad
		}
	}
	if tw.Close() != nil {
		return bad
	}
	args := []string{"run", "--rm", "--interactive", "--platform", "linux/amd64", "--pull=never", "--name", p.helper, "--label", "rtk.test.owner=" + p.owner, "--label", "rtk.test.projection-volume=" + p.volume, "--network", "none", "--user", "0:0", "--read-only", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--security-opt", "no-new-privileges", "--mount", "type=volume,src=" + p.volume + ",dst=/projection", "--entrypoint", "/bin/sh", p.image, "-ec", isolatedProjectedTokenAtomicWriter, "projected-token", phase, p.generation, generation, strconv.FormatInt(p.mode, 8), strconv.FormatInt(p.group, 10)}
	for _, name := range sortedMapKeys(p.files) {
		hash := p.files[name]
		if value, ok := replacements[name]; ok {
			hash = environmentPreflightBytesSHA256([]byte(value))
		}
		args = append(args, name, p.files[name], hash)
	}
	// A helper can take longer on a busy Docker VM. Keep the caller's deadline,
	// but do not mistake a slow atomic publication for a failed identity.
	bounded, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	command := exec.CommandContext(bounded, p.docker, args...)
	command.Stdin = bytes.NewReader(payload.Bytes())
	started := time.Now()
	err = command.Run()
	if elapsed := time.Since(started); elapsed >= 5*time.Second && p.api != nil && p.api.t != nil {
		p.api.t.Logf("isolated token projection helper phase=%s elapsed=%s", phase, elapsed.Round(time.Millisecond))
	}
	if err != nil {
		timedOut := errors.Is(bounded.Err(), context.DeadlineExceeded)
		p.cleanupHelper()
		if timedOut {
			return errors.New("projection writer timed out")
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return errors.New("projection writer rejected filesystem")
		}
		return errors.New("projection writer or docker failed")
	}
	p.helper = ""
	p.generation = generation
	return nil
}

func (p *isolatedTokenProjection) cleanupHelper() {
	if p.helper == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, p.docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.projection-volume"}}|{{.HostConfig.NetworkMode}}`, p.helper).Output()
	if err == nil && strings.TrimSpace(string(raw)) == p.owner+"|"+p.volume+"|none" {
		_ = exec.CommandContext(ctx, p.docker, "rm", "--force", p.helper).Run()
	}
	p.helper = ""
}

func (f *isolatedKubernetesAPI) ProjectedTokenError() error {
	f.projectionMu.Lock()
	defer f.projectionMu.Unlock()
	return f.projectionErr
}

// An unrelated Pod must not inherit another Pod's failed token volume. The
// full test still records the original error via ProjectedTokenError and t.Error.
func (f *isolatedKubernetesAPI) ProjectedTokenErrorForVolumes(volumes []string) error {
	f.projectionMu.Lock()
	defer f.projectionMu.Unlock()
	for _, volume := range volumes {
		if err := f.projectionErrors[volume]; err != nil {
			return err
		}
	}
	return nil
}

func (f *isolatedKubernetesAPI) tokenProjectionImage() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.projectionImage
}

func TestIsolatedProjectedTokenRotationNativeVolumeAndOriginalNamespace(t *testing.T) {
	exerciseIsolatedProjectedTokenRotation(t, 900)
}

func TestIsolatedProjectedTokenRotationNativeAdmissionLifetime(t *testing.T) {
	exerciseIsolatedProjectedTokenRotation(t, 3607)
}

func exerciseIsolatedProjectedTokenRotation(t *testing.T, lifetime int64) {
	t.Helper()
	if os.Getenv("RTK_TEST_REAL_TOKEN_PROJECTION") != "1" {
		t.Skip("explicit owned native projection test required")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	f, objects, invoke := isolatedNamespaceCAFixture(t)
	namespace, account, uid := "token-rotation-secrets", "openbao", ""
	if lifetime == 3607 {
		account = "default"
	}
	originalNS := deploymentplan.Object{"apiVersion": "v1", "kind": "Namespace", "metadata": deploymentplan.Object{"name": namespace}}
	sa := deploymentplan.Object{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": deploymentplan.Object{"name": account, "namespace": namespace}}
	writer := &isolatedAccountRuntime{objects: objects}
	for _, object := range []deploymentplan.Object{originalNS, sa} {
		raw, err := invoke(mustProviderRecoveryJSON(object), "create", "-f", "-", "-o", "json")
		if err != nil || json.Unmarshal(raw, &object) != nil {
			t.Fatal("original namespace projection fixture unavailable", err)
		}
		if object["kind"] == "Namespace" {
			originalNS = object
		} else {
			uid = deploymentplan.String(deploymentplan.Map(object["metadata"])["uid"])
		}
	}
	pod := deploymentplan.Object{"serviceAccountName": account, "volumes": []any{deploymentplan.Object{"name": "reviewer", "projected": deploymentplan.Object{"defaultMode": float64(0440), "sources": []any{deploymentplan.Object{"serviceAccountToken": deploymentplan.Object{"path": "token", "expirationSeconds": float64(lifetime)}}, deploymentplan.Object{"configMap": deploymentplan.Object{"name": "kube-root-ca.crt", "items": []any{deploymentplan.Object{"key": "ca.crt", "path": "ca.crt"}}}}}}}}}
	if lifetime == 3607 {
		delete(pod, "serviceAccountName")
	}
	projected, err := f.ProjectedTokenVolumes(namespace, map[string]any(pod))
	if err != nil {
		t.Fatal(err)
	}
	files := projected["reviewer"]
	material := deploymentplan.Object{"kind": "ConfigMap", "data": deploymentplan.Object{"token": files["token"], "ca.crt": files["ca.crt"]}}
	projector := &isolatedAccountRuntime{docker: docker, root: f.Root, objects: objects, owner: "rtk-token-rotation-fixture", image: isolatedPKINativeImage}
	defer projector.close()
	volume, err := projector.projectVolume(ctx, namespace, deploymentplan.Object{"name": "reviewer", "configMap": deploymentplan.Object{"name": "native-projection-reviewer", "defaultMode": float64(0440)}}, map[string]deploymentplan.Object{"ConfigMap/" + namespace + "/native-projection-reviewer": material}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := f.TrackProjectedTokenVolume(ctx, docker, isolatedPKINativeImage, volume, projector.owner, namespace, pod, "reviewer", files, 1000)
	if err != nil {
		t.Fatal(err)
	}
	projector.projectionStops = append(projector.projectionStops, stop)
	out, err := exec.CommandContext(ctx, docker, "run", "--detach", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+projector.owner, "--network", "none", "--user", "10001:1000", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--mount", "type=volume,src="+volume+",dst=/projection,readonly", "--entrypoint", "/bin/sleep", isolatedPKINativeImage, "infinity").Output()
	reader := strings.TrimSpace(string(out))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(reader) {
		t.Fatal("owned read-only projection reader unavailable")
	}
	defer func() {
		raw, err := exec.Command(docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, reader).Output()
		if err == nil && strings.TrimSpace(string(raw)) == projector.owner+"|none" {
			_ = exec.Command(docker, "rm", "--force", reader).Run()
		}
	}()
	read := func(path string) string {
		t.Helper()
		raw, err := exec.CommandContext(ctx, docker, "exec", reader, "cat", "/projection/"+path).Output()
		if err != nil {
			t.Fatal("actual read-only projection file unavailable")
		}
		return string(raw)
	}
	before, ca := read("token"), read("ca.crt")
	oldClaims, err := f.ownProjectedClaims(before)
	if err != nil {
		t.Fatal(err)
	}
	for time.Now().Unix() <= oldClaims.Issued {
		time.Sleep(20 * time.Millisecond)
	}
	f.projectionMu.Lock()
	tracked := f.projections[volume]
	f.projectionMu.Unlock()
	tracked.mu.Lock()
	due := tracked.next
	tracked.mu.Unlock()
	if err := tracked.refresh(ctx, due); err != nil {
		t.Fatal(err)
	}
	after := read("token")
	claims, err := f.ownProjectedClaims(after)
	if err != nil || before == after || claims.NamespaceUID != oldClaims.NamespaceUID || claims.Kubernetes.ServiceAccount.UID != uid || claims.Expires-claims.Issued != lifetime || len(claims.Audience) != 1 || claims.Audience[0] != isolatedKubernetesAPIAudience || read("ca.crt") != ca {
		t.Fatal("native refresh changed original owner, declared lifetime, audience or CA", err)
	}
	mode, err := exec.CommandContext(ctx, docker, "exec", reader, "stat", "-Lc", "%u:%g:%a", "/projection/token").Output()
	if err != nil || strings.TrimSpace(string(mode)) != "0:1000:440" {
		t.Fatal("native token refresh changed file ownership or mode")
	}
	if exec.CommandContext(ctx, docker, "exec", reader, "/bin/sh", "-ec", "printf rejected > /projection/token").Run() == nil || read("token") != after {
		t.Fatal("application could write its projected token")
	}
	foreign := deploymentplan.Clone(originalNS)
	deploymentplan.Map(foreign["metadata"])["uid"] = "replacement-namespace"
	if err := writer.writeObject(filepath.Join(objects, "Namespace__"+namespace+".json"), foreign); err != nil {
		t.Fatal(err)
	}
	tracked.mu.Lock()
	due = tracked.next
	tracked.mu.Unlock()
	if err := tracked.refresh(ctx, due); err == nil || read("token") != after || read("ca.crt") != ca {
		t.Fatal("replaced Namespace obtained a new token or changed original projection bytes")
	}
	stop()
	if f.ProjectedTokenError() != nil {
		t.Fatal("expected synchronous owner refusal became an asynchronous failure")
	}
}

func (c *isolatedAccountRuntime) stopTokenProjections() {
	for _, stop := range c.projectionStops {
		stop()
	}
	c.projectionStops = nil
}

func TestIsolatedProjectedTokenRotationMaintainedAccountCustodyVolume(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_TOKEN_PROJECTION") != "1" {
		t.Skip("explicit owned native projection test required")
	}
	cfg, plan, runtime, service := createServiceRecipeFixture(t, "dev")
	cfg.Values["PKI_STATE_BACKEND"], cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "identities", "30s"
	definitions, err := renderEnvironmentCreateManagedServiceDefinitions(t.Context(), cfg, plan, runtime, service)
	if err != nil {
		t.Fatal(err)
	}
	namespace := plan.Stack + "-account-manager"
	var selected []deploymentplan.Definition
	for _, definition := range definitions {
		if deploymentplan.ID(definition.Object) == "Deployment/"+namespace+"/account-manager" || deploymentplan.ID(definition.Object) == "ServiceAccount/"+namespace+"/account-manager" {
			selected = append(selected, definition)
		}
	}
	binding := &environmentCustodyBinding{Generation: strings.Repeat("a", 64), OpenBaoRootSHA256: strings.Repeat("b", 64), Owners: []environmentCustodyOwnerBinding{{ID: "account-manager", Namespace: namespace, ServiceAccount: "account-manager", StorageAliases: []string{environmentCreateServiceOwnerClaim("account-manager")}}}}
	projected, err := projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, runtime.TransportRootSHA256, selected)
	if err != nil {
		t.Fatal(err)
	}
	account := createRecipeObject(t, projected, "Deployment/"+namespace+"/account-manager")
	pod := environmentPKIPod(account)
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	f, objects, invoke := isolatedNamespaceCAFixture(t)
	writer := &isolatedAccountRuntime{objects: objects}
	var namespaceUID, accountUID string
	for _, object := range []deploymentplan.Object{
		{"apiVersion": "v1", "kind": "Namespace", "metadata": deploymentplan.Object{"name": namespace}},
		{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": deploymentplan.Object{"name": deploymentplan.String(pod["serviceAccountName"]), "namespace": namespace}},
	} {
		raw, err := invoke(mustProviderRecoveryJSON(object), "create", "-f", "-", "-o", "json")
		if err != nil || json.Unmarshal(raw, &object) != nil {
			t.Fatal("original namespace projection fixture unavailable", err)
		}
		if object["kind"] == "Namespace" {
			namespaceUID = deploymentplan.String(deploymentplan.Map(object["metadata"])["uid"])
		} else {
			accountUID = deploymentplan.String(deploymentplan.Map(object["metadata"])["uid"])
		}
	}
	filesByVolume, err := f.ProjectedTokenVolumes(namespace, map[string]any(pod))
	if err != nil {
		t.Fatal(err)
	}
	files := filesByVolume["pki-custody-auth"]
	if len(files) != 3 || files["openbao.jwt"] == "" || files["kube.jwt"] == "" || files["ca.crt"] == "" {
		t.Fatal("maintained Account custody projection changed")
	}
	data := deploymentplan.Object{}
	for name, value := range files {
		data[name] = value
	}
	var declared deploymentplan.Object
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		v := deploymentplan.Map(raw)
		if v["name"] == "pki-custody-auth" {
			declared = deploymentplan.Map(v["projected"])
		}
	}
	group := int64(0)
	if raw := deploymentplan.Map(pod["securityContext"])["fsGroup"]; raw != nil {
		n, ok := raw.(float64)
		if !ok || n < 0 || n != float64(int64(n)) {
			t.Fatal("maintained Account fsGroup invalid")
		}
		group = int64(n)
	}
	projector := &isolatedAccountRuntime{docker: docker, root: f.Root, objects: objects, owner: "rtk-account-custody-tokens", image: isolatedPKINativeImage}
	defer projector.close()
	ref := deploymentplan.Object{"name": "native-projection-pki-custody-auth"}
	if declared["defaultMode"] != nil {
		ref["defaultMode"] = declared["defaultMode"]
	}
	volume, err := projector.projectVolume(ctx, namespace, deploymentplan.Object{"name": "pki-custody-auth", "configMap": ref}, map[string]deploymentplan.Object{"ConfigMap/" + namespace + "/native-projection-pki-custody-auth": {"kind": "ConfigMap", "data": data}}, group)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := f.TrackProjectedTokenVolume(ctx, docker, isolatedPKINativeImage, volume, projector.owner, namespace, pod, "pki-custody-auth", files, group)
	if err != nil {
		t.Fatal("maintained Account custody projection rejected", err)
	}
	projector.projectionStops = append(projector.projectionStops, stop)
	out, err := exec.CommandContext(ctx, docker, "run", "--detach", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+projector.owner, "--network", "none", "--user", "10001:"+strconv.FormatInt(group, 10), "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--mount", "type=volume,src="+volume+",dst=/projection,readonly", "--entrypoint", "/bin/sleep", isolatedPKINativeImage, "infinity").Output()
	reader := strings.TrimSpace(string(out))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(reader) {
		t.Fatal("owned read-only custody projection reader unavailable")
	}
	defer func() {
		raw, err := exec.Command(docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, reader).Output()
		if err == nil && strings.TrimSpace(string(raw)) == projector.owner+"|none" {
			_ = exec.Command(docker, "rm", "--force", reader).Run()
		}
	}()
	read := func(name string) string {
		t.Helper()
		raw, err := exec.CommandContext(ctx, docker, "exec", reader, "cat", "/projection/"+name).Output()
		if err != nil {
			t.Fatal("native custody projection read unavailable")
		}
		return string(raw)
	}
	generation := func() string {
		t.Helper()
		raw, err := exec.CommandContext(ctx, docker, "exec", reader, "readlink", "/projection/..data").Output()
		if err != nil {
			t.Fatal("native atomic projection generation unavailable")
		}
		return strings.TrimSpace(string(raw))
	}
	before := map[string]string{"openbao.jwt": read("openbao.jwt"), "kube.jwt": read("kube.jwt")}
	ca, previousGeneration := read("ca.crt"), generation()
	var issued int64
	for name, value := range before {
		claims, err := f.ownProjectedClaims(value)
		if err != nil {
			t.Fatal(err)
		}
		if claims.Expires-claims.Issued != 900 {
			t.Fatal("maintained token lifetime changed", name)
		}
		if claims.Issued > issued {
			issued = claims.Issued
		}
	}
	for time.Now().Unix() <= issued {
		time.Sleep(20 * time.Millisecond)
	}
	f.projectionMu.Lock()
	tracked := f.projections[volume]
	f.projectionMu.Unlock()
	tracked.mu.Lock()
	due := tracked.next
	tracked.mu.Unlock()
	if err := tracked.refresh(ctx, due); err != nil {
		t.Fatal(err)
	}
	for name, audience := range map[string]string{"openbao.jwt": "openbao", "kube.jwt": isolatedKubernetesAPIAudience} {
		after := read(name)
		claims, err := f.ownProjectedClaims(after)
		if err != nil || after == before[name] || claims.NamespaceUID != namespaceUID || claims.Kubernetes.ServiceAccount.UID != accountUID || claims.Expires-claims.Issued != 900 || len(claims.Audience) != 1 || claims.Audience[0] != audience {
			t.Fatal("native custody rotation changed original identity, audience or TTL", name, err)
		}
		before[name] = after
	}
	if generation() == previousGeneration || read("ca.crt") != ca {
		t.Fatal("coherent token generation did not change or CA changed")
	}
	if exec.CommandContext(ctx, docker, "exec", reader, "/bin/sh", "-ec", "printf rejected > /projection/openbao.jwt").Run() == nil {
		t.Fatal("native consumer could write its declared readonly projected token")
	}
	currentGeneration := generation()
	saPath := filepath.Join(objects, "ServiceAccount_"+namespace+"_"+deploymentplan.String(pod["serviceAccountName"])+".json")
	var foreign deploymentplan.Object
	if readExecutionJSON(saPath, &foreign) != nil {
		t.Fatal("original account owner unavailable")
	}
	deploymentplan.Map(foreign["metadata"])["uid"] = "replacement-account-serviceaccount"
	if err := writer.writeObject(saPath, foreign); err != nil {
		t.Fatal(err)
	}
	tracked.mu.Lock()
	due = tracked.next
	tracked.mu.Unlock()
	if err := tracked.refresh(ctx, due); err == nil {
		t.Fatal("replacement ServiceAccount obtained tokens")
	}
	if read("openbao.jwt") != before["openbao.jwt"] || read("kube.jwt") != before["kube.jwt"] || read("ca.crt") != ca || generation() != currentGeneration {
		t.Fatal("owner rejection partially changed a projected generation")
	}
	stop()
}
