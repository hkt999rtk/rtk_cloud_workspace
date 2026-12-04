package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// isolatedOpenBaoStageMaterial reads only the still-running synthetic parent and
// its actual native child plan/journal. The caller must separately obtain the
// objects from its simulated Kubernetes API; this function does not create Pod
// owners, resources, readiness, ACKs or journal entries.
func isolatedOpenBaoStageMaterial(cfg deploymentConfig, store secretStore, statefulset, secret, config deploymentplan.Object) (environmentCreateTransport, string, string, error) {
	var empty environmentCreateTransport
	bad := func(stage string) (environmentCreateTransport, string, string, error) {
		return empty, "", "", errors.New(stage)
	}
	if cfg.Environment != "dev" || store.Environment != cfg.Environment || !isolatedScriptTempPath(store.Root) {
		return bad("stage-environment")
	}
	checkpoint, err := inspectCreateRecoveryCheckpoint(cfg, store)
	if err != nil {
		return bad("stage-checkpoint")
	}
	original, configSHA, err := loadEnvironmentCreateAdmittedGeneration(store, checkpoint.Journal.PlanSHA256, checkpoint.Journal.ArtifactSHA256)
	if err != nil || !original.OpenBaoFirst || configSHA != deploymentplan.Digest(cfg) || original.Stack != cfg.Values["CLOUD_STACK_NAME"] {
		return bad("stage-admitted-plan")
	}
	var found *environmentCreateJournalEntry
	for i := range checkpoint.Journal.Entries {
		e := &checkpoint.Journal.Entries[i]
		if e.Key == "kubernetes/foundation" {
			if found != nil || (e.State != "pending" && e.State != "allocated" && e.State != "completed") {
				return bad("stage-foundation-entry")
			}
			found = e
		}
	}
	if found == nil {
		return bad("stage-foundation-absent")
	}
	parent := &environmentCreateExecution{Store: store, owner: checkpoint.Owner, Journal: checkpoint.Journal}
	child, journal, err := originalCreateChildAtIntent(store, parent, *found)
	if err != nil || child.Environment != cfg.Environment || child.Stack != original.Stack || child.ConfigurationSHA256 != original.ConfigurationSHA256 || child.ReleaseSHA256 != deploymentplan.Digest(original.Release) || journal.PlanSHA256 != child.SHA256() || journal.InFlight != "" || journal.Failed != "" {
		return bad("stage-child-journal")
	}
	ns := original.Stack + "-secrets"
	setID, secretID := "StatefulSet/"+ns+"/openbao", "Secret/"+ns+"/openbao-transport-tls"
	configID := "ConfigMap/" + ns + "/openbao-file"
	wanted := map[string]deploymentplan.Object{setID: statefulset, secretID: secret, configID: config}
	for _, id := range []string{setID, secretID, configID} {
		uid := deploymentplan.String(deploymentplan.Map(wanted[id]["metadata"])["uid"])
		if uid == "" || uid != journal.Owners[id] {
			return bad("stage-resource-owner")
		}
		matched := false
		for _, resource := range child.Resources {
			if resource.ID == id && resource.Action == "create" && deploymentplan.Matches(resource.Desired, wanted[id]) {
				matched = true
				break
			}
		}
		if !matched {
			return bad("stage-resource-desired")
		}
	}
	var material environmentCreateTransport
	path := filepath.Join(store.Root, "deployment/create/material", checkpoint.Journal.PlanSHA256, "openbao-transport/identities.json")
	if readEnvironmentPreflightJSON(path, &material) != nil || len(material.Identities) != 1 {
		return bad("stage-material-read")
	}
	identity, ok := material.Identities["openbao"]
	if !ok {
		return bad("stage-material-identity")
	}
	values := map[string]string{"tls.crt": identity.Certificate, "tls.key": identity.Key, "ca.crt": material.CACert}
	stringData, data := deploymentplan.Map(secret["stringData"]), deploymentplan.Map(secret["data"])
	for key, value := range values {
		if value == "" {
			return bad("stage-material-empty")
		}
		if stringData != nil {
			if deploymentplan.String(stringData[key]) != value {
				return bad("stage-material-secret-string")
			}
		} else {
			decoded, err := base64.StdEncoding.DecodeString(deploymentplan.String(data[key]))
			if err != nil || string(decoded) != value {
				return bad("stage-material-secret-data")
			}
		}
	}
	pod := environmentPKIPod(statefulset)
	containers := certIssuerObjectList(pod["containers"])
	if len(containers) != 1 || deploymentplan.String(deploymentplan.Map(containers[0])["image"]) != original.Release.Images["LKE_OPENBAO_IMAGE"].Reference || deploymentplan.String(deploymentplan.Map(containers[0])["name"]) != "openbao" {
		return bad("stage-container-recipe")
	}
	hcl := deploymentplan.String(deploymentplan.Map(config["data"])["file.hcl"])
	if hcl == "" {
		return bad("stage-config-hcl")
	}
	return material, journal.Owners[setID], hcl, nil
}

// launchIsolatedOpenBaoFromOriginalStage starts only the exact selected image
// with the transport and config already written by the original child stage.
// Kubernetes ownership remains a synthetic API observation; no Ready/ACK or
// journal result is fabricated by this test helper.
func launchIsolatedOpenBaoFromOriginalStage(ctx context.Context, cfg deploymentConfig, store secretStore, volumeParent string, statefulset, secret, config deploymentplan.Object, bridges ...*isolatedOpenBaoFirstController) (string, string, string, func(), error) {
	fail := func(stage string) (string, string, string, func(), error) {
		return "", "", "", nil, errors.New(stage)
	}
	material, _, hcl, err := isolatedOpenBaoStageMaterial(cfg, store, statefulset, secret, config)
	if err != nil {
		return "", "", "", nil, err
	}
	identity := material.Identities["openbao"]
	pair, err := tls.X509KeyPair([]byte(identity.Certificate), []byte(identity.Key))
	if err != nil || len(pair.Certificate) != 1 {
		return fail("stage-tls-keypair")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return fail("stage-tls-cert")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(material.CACert)) {
		return fail("stage-tls-ca")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "openbao." + cfg.Values["CLOUD_STACK_NAME"] + "-secrets.svc", KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		return fail("stage-tls-chain")
	}
	containers := certIssuerObjectList(environmentPKIPod(statefulset)["containers"])
	image := deploymentplan.String(deploymentplan.Map(containers[0])["image"])
	if !immutableEnvironmentImage.MatchString(image) {
		return fail("stage-image-reference")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return fail("stage-docker-path")
	}
	if !validIsolatedOpenBaoVolumeParent(volumeParent) {
		return fail("stage-volume-parent")
	}
	root, err := os.MkdirTemp(volumeParent, "rtk-original-stage-openbao-")
	if err != nil {
		return fail("stage-private-temp")
	}
	for _, name := range []string{"data", "audit"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			_ = os.RemoveAll(root)
			return fail("stage-private-volume")
		}
	}
	container := ""
	var projections []string
	var projectionStops []func()
	owner := ""
	cleanup := func() {
		for _, stopProjection := range projectionStops {
			stopProjection()
		}
		stop, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		if container != "" {
			_ = exec.CommandContext(stop, docker, "rm", "--force", container).Run()
		}
		for _, volume := range projections {
			raw, err := exec.CommandContext(stop, docker, "volume", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, volume).Output()
			if err == nil && strings.TrimSpace(string(raw)) == owner {
				_ = exec.CommandContext(stop, docker, "volume", "rm", volume).Run()
			}
		}
		removeIsolatedOpenBaoNativeStorage(stop, docker, image, owner, root)
		_ = os.RemoveAll(root)
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		cleanup()
		return fail("stage-nonce")
	}
	owner = "rtk-original-bao-" + hex.EncodeToString(nonce[:])
	pod := deploymentplan.Clone(environmentPKIPod(statefulset))
	main := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
	if deploymentplan.Map(pod["securityContext"])["seccompProfile"] == nil {
		deploymentplan.Map(pod["securityContext"])["seccompProfile"] = deploymentplan.Object{"type": "RuntimeDefault"}
	}
	security, fsGroup, err := isolatedNativeJobSecurity(pod, main)
	user, declaredUser := deploymentplan.Map(pod["securityContext"])["runAsUser"].(float64)
	if err != nil || !declaredUser || user <= 0 || user != float64(int64(user)) {
		cleanup()
		return fail("stage-rendered-security")
	}
	start, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	network := "none"
	var bridge *isolatedOpenBaoFirstController
	reviewer := map[string]string{"ca.crt": material.CACert}
	if len(bridges) == 1 && bridges[0].kubeAPI != nil {
		bridge = bridges[0]
		network, _, err = bridge.ensureIsolatedFoundationNetwork(start)
		if err != nil {
			cleanup()
			return fail("stage-native-network")
		}
		projected, err := bridge.kubeAPI.ProjectedTokenVolumes(cfg.Values["CLOUD_STACK_NAME"]+"-secrets", map[string]any(pod))
		if err != nil || len(projected["openbao-kubernetes-reviewer"]) != 2 {
			cleanup()
			return fail("stage-kubernetes-projection")
		}
		reviewer = projected["openbao-kubernetes-reviewer"]
	}
	// Only these freshly allocated, still-empty storage roots receive kubelet's
	// initial group handoff. Existing native provider data is never traversed.
	if err := prepareIsolatedOpenBaoEmptyStorage(start, docker, image, owner, root, int64(user), fsGroup); err != nil {
		cleanup()
		return fail("stage-empty-storage-permissions")
	}
	volumes := map[string]isolatedNativeMountedVolume{
		"data":  {source: filepath.Join(root, "data"), kind: "bind"},
		"audit": {source: filepath.Join(root, "audit"), kind: "bind"},
	}
	for _, projection := range []struct {
		name string
		data map[string]string
		mode int64
	}{
		{"file-config", map[string]string{"file.hcl": hcl}, 0644},
		{"transport-tls", map[string]string{"ca.crt": material.CACert, "tls.crt": identity.Certificate, "tls.key": identity.Key}, 0440},
		{"openbao-kubernetes-reviewer", reviewer, 0440},
	} {
		volume, err := prepareIsolatedOpenBaoStageProjection(start, docker, image, owner, root, fsGroup, projection.data, projection.mode)
		if err != nil {
			cleanup()
			return fail("stage-private-projection")
		}
		projections = append(projections, volume)
		if bridge != nil && projection.name == "openbao-kubernetes-reviewer" {
			stopProjection, err := bridge.kubeAPI.TrackProjectedTokenVolume(start, docker, bridge.kubeAPI.tokenProjectionImage(), volume, owner, cfg.Values["CLOUD_STACK_NAME"]+"-secrets", pod, projection.name, projection.data, fsGroup)
			if err != nil {
				cleanup()
				return fail("stage-reviewer-rotation")
			}
			projectionStops = append(projectionStops, stopProjection)
			bridge.initialTokenStop = func() {
				for _, stop := range projectionStops {
					stop()
				}
			}
		}
		volumes[projection.name] = isolatedNativeMountedVolume{source: volume, kind: "volume"}
	}
	mounts, err := isolatedNativeContainerMountArgs(main, volumes)
	if err != nil {
		cleanup()
		return fail("stage-rendered-mounts")
	}
	values, err := isolatedRenderedContainerEnvironment(main, cfg.Values["CLOUD_STACK_NAME"]+"-secrets", nil)
	if err != nil {
		cleanup()
		return fail("stage-rendered-environment")
	}
	var program []string
	for _, raw := range append(certIssuerObjectList(main["command"]), certIssuerObjectList(main["args"])...) {
		arg, ok := raw.(string)
		if !ok || strings.ContainsRune(arg, '\x00') {
			cleanup()
			return fail("stage-rendered-program")
		}
		program = append(program, arg)
	}
	if len(program) != 3 || program[0] != "bao" || program[1] != "server" || program[2] != "-config=/openbao/config/file.hcl" {
		cleanup()
		return fail("stage-rendered-program")
	}
	args := []string{"run", "--detach", "--rm", "--pull=never", "--name", owner, "--label", "rtk.test.owner=" + owner, "--network", network}
	args = append(args, security...)
	args = append(args, mounts...)
	for _, key := range sortedMapKeys(values) {
		args = append(args, "--env", key+"="+values[key])
	}
	if bridge != nil {
		args = append(args, "--network-alias", "openbao."+cfg.Values["CLOUD_STACK_NAME"]+"-secrets.svc", "--network-alias", "openbao."+cfg.Values["CLOUD_STACK_NAME"]+"-secrets.svc.cluster.local")
	}
	args = append(args, "--entrypoint", program[0], image)
	args = append(args, program[1:]...)
	out, err := exec.CommandContext(start, docker, args...).Output()
	candidate := strings.TrimSpace(string(out))
	if err != nil || len(candidate) != 64 || strings.Trim(candidate, "0123456789abcdef") != "" {
		cleanup()
		return fail("stage-docker-start")
	}
	container = candidate
	return container, owner, root, cleanup, nil
}

// Fresh test CSI roots may receive their declared group before the first
// provider process starts. No existing identity/backend file can be changed.
func prepareIsolatedOpenBaoEmptyStorage(ctx context.Context, docker, image, owner, root string, user, fsGroup int64) error {
	if !validIsolatedOpenBaoVolumeParent(root) || owner == "" || user <= 0 || fsGroup <= 0 {
		return errors.New("initial provider storage scope unavailable")
	}
	for _, name := range []string{"data", "audit"} {
		entries, err := os.ReadDir(filepath.Join(root, name))
		if err != nil || len(entries) != 0 {
			return errors.New("initial provider storage must be new and empty")
		}
	}
	script := `set -eu
[ -z "$(ls -A /data)" ] && [ -z "$(ls -A /audit)" ]
chown "$1:$2" /data /audit
chmod 2700 /data /audit
`
	return exec.CommandContext(ctx, docker, "run", "--rm", "--pull=never", "--label", "rtk.test.owner="+owner, "--network", "none", "--user", "0:0", "--read-only", "--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--mount", "type=bind,src="+filepath.Join(root, "data")+",dst=/data", "--mount", "type=bind,src="+filepath.Join(root, "audit")+",dst=/audit", "--entrypoint", "/bin/sh", image, "-ec", script, "fixture-initial-volume", strconv.FormatInt(user, 10), strconv.FormatInt(fsGroup, 10)).Run()
}

// Populate only new owner-labelled projection volumes from existing private
// bytes. The real application sees their declared readonly paths as its UID.
func prepareIsolatedOpenBaoStageProjection(ctx context.Context, docker, image, owner, root string, fsGroup int64, files map[string]string, mode int64) (string, error) {
	bad := errors.New("initial provider projection unavailable")
	if !validIsolatedOpenBaoVolumeParent(root) || owner == "" || fsGroup <= 0 || len(files) == 0 || mode < 0 || mode > 0777 || mode&0040 == 0 {
		return "", bad
	}
	source, err := os.MkdirTemp(root, "projection-")
	if err != nil {
		return "", bad
	}
	defer os.RemoveAll(source)
	for name, data := range files {
		if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, "\\,\r\n\x00") || os.WriteFile(filepath.Join(source, name), []byte(data), 0600) != nil {
			return "", bad
		}
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", bad
	}
	volume := "rtk-original-bao-projection-" + hex.EncodeToString(nonce[:])
	if exec.CommandContext(ctx, docker, "volume", "create", "--label", "rtk.test.owner="+owner, volume).Run() != nil {
		return "", bad
	}
	completed := false
	defer func() {
		if !completed {
			cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = exec.CommandContext(cleanup, docker, "volume", "rm", volume).Run()
		}
	}()
	script := `set -eu
mode=$1; group=$2; shift 2
for name do
 [ -f "/source/$name" ] && [ ! -L "/source/$name" ]
 cp "/source/$name" "/volume/$name"
 chown "0:$group" "/volume/$name"
 chmod "$mode" "/volume/$name"
done
chown "0:$group" /volume
chmod 0750 /volume
`
	args := []string{"run", "--rm", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", "none", "--user", "0:0", "--read-only", "--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--mount", "type=bind,src=" + source + ",dst=/source,readonly", "--mount", "type=volume,src=" + volume + ",dst=/volume", "--entrypoint", "/bin/sh", image, "-ec", script, "fixture-initial-projection", fmt.Sprintf("%04o", mode), strconv.FormatInt(fsGroup, 10)}
	args = append(args, sortedMapKeys(files)...)
	if exec.CommandContext(ctx, docker, args...).Run() != nil {
		return "", bad
	}
	completed = true
	return volume, nil
}

// Private native files use the configured process UID, so the host test user
// may not traverse them. Cleanup is limited to these two original test roots,
// after their retained container has stopped, and never follows symlinks out.
func removeIsolatedOpenBaoNativeStorage(ctx context.Context, docker, image, owner, root string) {
	if owner == "" || !validIsolatedOpenBaoVolumeParent(root) {
		return
	}
	for _, name := range []string{"data", "audit"} {
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return
		}
	}
	script := `rm -rf /data/* /data/.[!.]* /data/..?* /audit/* /audit/.[!.]* /audit/..?*`
	_ = exec.CommandContext(ctx, docker, "run", "--rm", "--pull=never", "--label", "rtk.test.owner="+owner, "--network", "none", "--user", "0:0", "--read-only", "--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--mount", "type=bind,src="+filepath.Join(root, "data")+",dst=/data", "--mount", "type=bind,src="+filepath.Join(root, "audit")+",dst=/audit", "--entrypoint", "/bin/sh", image, "-ec", script).Run()
}

func validIsolatedOpenBaoVolumeParent(path string) bool {
	if !isolatedScriptTempPath(path) {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode().Perm() == 0700
}

func TestIsolatedOpenBaoVolumeParentRejectsWrongDirectory(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if !validIsolatedOpenBaoVolumeParent(parent) {
		t.Fatal("test-owned private parent rejected")
	}
	if validIsolatedOpenBaoVolumeParent(os.TempDir()) {
		t.Fatal("shared temp root accepted")
	}
	file := filepath.Join(parent, "file")
	if err := os.WriteFile(file, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if validIsolatedOpenBaoVolumeParent(file) {
		t.Fatal("non-directory accepted")
	}
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if validIsolatedOpenBaoVolumeParent(parent) {
		t.Fatal("public parent accepted")
	}
}

func TestIsolatedOpenBaoStageSourceRejectsMissingOriginalStage(t *testing.T) {
	cfg, store, _ := openBaoFirstTransportFixture(t)
	if _, _, _, err := isolatedOpenBaoStageMaterial(cfg, store, nil, nil, nil); err == nil {
		t.Fatal("absent original foundation stage accepted")
	}
}

func TestIsolatedOpenBaoInitialStorageAndProjectionPermissions(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_OPENBAO_PERMISSIONS") != "1" {
		t.Skip("explicit isolated provider permissions integration required")
	}
	image := os.Getenv("RTK_TEST_OPENBAO_IMAGE")
	docker, err := exec.LookPath("docker")
	if err != nil || !immutableEnvironmentImage.MatchString(image) {
		t.Fatal("selected local immutable provider image required")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"data", "audit"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	uid, err := isolatedOpenBaoMockUUID()
	if err != nil {
		t.Fatal(err)
	}
	owner := "rtk-bao-permissions-" + uid
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var volume, container string
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 15*time.Second)
		defer done()
		if container != "" {
			_ = exec.CommandContext(cleanup, docker, "rm", "--force", container).Run()
		}
		if volume != "" {
			_ = exec.CommandContext(cleanup, docker, "volume", "rm", volume).Run()
		}
		removeIsolatedOpenBaoNativeStorage(cleanup, docker, image, owner, root)
	})
	if err := prepareIsolatedOpenBaoEmptyStorage(ctx, docker, image, owner, root, 100, 1000); err != nil {
		t.Fatal(err)
	}
	// No initialization or identity generation: this only reaches the sealed
	// native server and verifies its actual configured UID and mounted bytes.
	hcl := `disable_mlock = true
listener "tcp" {
  address = "127.0.0.1:8200"
  tls_disable = true
}
storage "file" { path = "/openbao/data" }
`
	volume, err = prepareIsolatedOpenBaoStageProjection(ctx, docker, image, owner, root, 1000, map[string]string{"file.hcl": hcl}, 0440)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := exec.CommandContext(ctx, docker, "run", "--detach", "--rm", "--pull=never", "--label", "rtk.test.owner="+owner, "--network", "none", "--user", "100:1000", "--group-add", "1000", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--mount", "type=bind,src="+filepath.Join(root, "data")+",dst=/openbao/data", "--mount", "type=bind,src="+filepath.Join(root, "audit")+",dst=/openbao/audit", "--mount", "type=volume,src="+volume+",dst=/openbao/config,readonly", "--entrypoint", "bao", image, "server", "-config=/openbao/config/file.hcl").Output()
	container = strings.TrimSpace(string(raw))
	if err != nil || len(container) != 64 {
		t.Fatal("native provider process did not start")
	}
	passed := false
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		probe := `set -eu
[ "$(id -u):$(id -g)" = 100:1000 ]
[ "$(stat -c '%a:%u:%g' /openbao/config/file.hcl)" = 440:0:1000 ]
set +e
bao status -address=http://127.0.0.1:8200 -format=json >/dev/null
code=$?
set -e
[ "$code" = 2 ]
umask 077
printf private-probe > /openbao/data/native-fixture-permission-probe
[ "$(stat -c '%a:%u:%g' /openbao/data/native-fixture-permission-probe)" = 600:100:1000 ]
`
		if exec.CommandContext(ctx, docker, "exec", container, "/bin/sh", "-ec", probe).Run() == nil {
			passed = true
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !passed {
		t.Fatal("actual provider UID, projected mode or native sealed API unavailable")
	}
	if prepareIsolatedOpenBaoEmptyStorage(ctx, docker, image, owner, root, 100, 1000) == nil {
		t.Fatal("existing native file accepted for initial volume permission changes")
	}
	raw, err = exec.CommandContext(ctx, docker, "exec", container, "cat", "/openbao/data/native-fixture-permission-probe").Output()
	if err != nil || string(raw) != "private-probe" {
		t.Fatal("refused storage reinitialization changed original private file")
	}
}
