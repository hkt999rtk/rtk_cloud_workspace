package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Only this original public, generation-bound ConfigMap is a live projection.
// Its producer may add the admitted managed Root, then withdraw bootstrap trust.
func isolatedCustodyTransportDelta(cfg deploymentConfig, before, after deploymentplan.Object) (map[string]string, map[string]string, error) {
	bad := errors.New("custody ConfigMap projection differs from its original public transport")
	meta := deploymentplan.Map(before["metadata"])
	if before["kind"] != "ConfigMap" || after["kind"] != "ConfigMap" || meta["name"] != environmentCustodyTrustName || deploymentplan.ID(before) != deploymentplan.ID(after) || deploymentplan.String(meta["uid"]) == "" || meta["uid"] != deploymentplan.Map(after["metadata"])["uid"] {
		return nil, nil, bad
	}
	old, next := deploymentplan.Projection(before), deploymentplan.Projection(after)
	delete(old, "data")
	delete(next, "data")
	if deploymentplan.Digest(old) != deploymentplan.Digest(next) {
		return nil, nil, bad
	}
	a, err := isolatedRenderedObjectValues(before)
	if err != nil {
		return nil, nil, bad
	}
	b, err := isolatedRenderedObjectValues(after)
	if err != nil {
		return nil, nil, bad
	}
	var prior, current environmentCustodyTransportTrust
	if decodeEnvironmentJSON([]byte(a["transport.json"]), &prior) != nil || decodeEnvironmentJSON([]byte(b["transport.json"]), &current) != nil || prior.Schema != "rtk.custody.transport/v1" || prior.Environment != cfg.Environment || current.Schema != prior.Schema || current.Environment != prior.Environment || current.Generation != prior.Generation || current.ServerName != prior.ServerName || prior.ServerName != "openbao."+cfg.Values["CLOUD_STACK_NAME"]+"-secrets.svc" || !environmentPreflightDigest.MatchString(prior.Generation) || deploymentplan.Map(meta["annotations"])["rtk.realtek.com/create-generation"] != prior.Generation {
		return nil, nil, bad
	}
	if prior.ManagedOnly || prior.BootstrapPEM == "" || (!current.ManagedOnly && current.BootstrapPEM != prior.BootstrapPEM) || prior.ManagedPEM != "" && (current.ManagedPEM != prior.ManagedPEM || current.ManagedRootID != prior.ManagedRootID || current.ManagedRootSHA256 != prior.ManagedRootSHA256) {
		return nil, nil, bad
	}
	canonical := func(value environmentCustodyTransportTrust, data map[string]string) bool {
		var managed *environmentCreateRegisteredIssuer
		if value.ManagedPEM != "" {
			status := "ready"
			if value.ManagedOnly {
				status = "active"
			}
			managed = &environmentCreateRegisteredIssuer{ID: value.ManagedRootID, Environment: cfg.Environment, Domain: "openbao_tls", Kind: "root", Status: status, Certificate: value.ManagedPEM, ChainPEM: value.ManagedPEM, RootFingerprint: value.ManagedRootSHA256, BundleVersion: environmentPreflightBytesSHA256([]byte(value.ManagedPEM))}
		}
		defs, err := renderEnvironmentCustodyTrust(cfg, value.Generation, prior.BootstrapPEM, managed, value.ManagedOnly)
		if err != nil || len(defs) == 0 {
			return false
		}
		want, err := isolatedRenderedObjectValues(defs[0].Object)
		return err == nil && deploymentplan.Digest(want) == deploymentplan.Digest(data)
	}
	if !canonical(prior, a) || !canonical(current, b) {
		return nil, nil, bad
	}
	return a, b, nil
}

func isolatedCustodyWrittenConfigMap(plan *deploymentplan.Plan, j deploymentplan.Journal, before, current deploymentplan.Object) error {
	bad := errors.New("custody projection lacks an exact written original child")
	if plan == nil || j.PlanSHA256 != plan.SHA256() || j.InFlight != "" || j.Failed != "" {
		return bad
	}
	id, uid := deploymentplan.ID(before), deploymentplan.String(deploymentplan.Map(before["metadata"])["uid"])
	if uid == "" || j.Owners[id] != uid || !slices.Contains(j.Completed, id) {
		return bad
	}
	for _, r := range plan.Resources {
		if r.ID != id {
			continue
		}
		if r.Action != "update" || r.UID != uid || r.Baseline == nil {
			return bad
		}
		body, err := r.Body(before)
		if err != nil || deploymentplan.Digest(deploymentplan.Projection(body)) != deploymentplan.Digest(deploymentplan.Projection(current)) {
			return bad
		}
		return nil
	}
	return bad
}

func (m *isolatedDeploymentRuntime) admittedCustodyProjection(g *isolatedDeploymentGeneration, before, current deploymentplan.Object) error {
	bad := errors.New("custody projection has no original admitted written transport child")
	checkpoint, err := inspectCreateRecoveryCheckpoint(m.c.cfg, m.c.store)
	if err != nil {
		return bad
	}
	original, config, err := loadEnvironmentCreateAdmittedGeneration(m.c.store, checkpoint.Journal.PlanSHA256, checkpoint.Journal.ArtifactSHA256)
	if err != nil || config != deploymentplan.Digest(m.c.cfg) || original.ConfigurationSHA256 != config || original.Stack != m.c.cfg.Values["CLOUD_STACK_NAME"] {
		return bad
	}
	value := deploymentplan.String(deploymentplan.Map(current["data"])["transport.json"])
	key := "kubernetes/custody-transport-trust-" + environmentPreflightBytesSHA256([]byte(value))[:12]
	e := &environmentCreateExecution{Store: m.c.store, owner: checkpoint.Owner, Journal: checkpoint.Journal}
	for _, entry := range checkpoint.Journal.Entries {
		if entry.Key != key {
			continue
		}
		var p *deploymentplan.Plan
		var j deploymentplan.Journal
		if entry.State == "completed" {
			p, j, err = acceptedCreateStage(m.c.store, e, key)
		} else if (entry.State == "pending" || entry.State == "allocated") && len(entry.Receipt) == 0 {
			p, j, err = originalCreateChildAtIntent(m.c.store, e, entry)
		} else {
			return bad
		}
		if err != nil || p == nil || p.Environment != original.Environment || p.Stack != original.Stack || p.ConfigurationSHA256 != config || p.ReleaseSHA256 != deploymentplan.Digest(original.Release) || p.CreateParentSHA256 != "" && p.CreateParentSHA256 != checkpoint.Journal.PlanSHA256 || isolatedCustodyWrittenConfigMap(p, j, before, current) != nil {
			return bad
		}
		var host deploymentplan.Plan
		var hj deploymentplan.Journal
		if readExecutionJSON(filepath.Join(m.c.store.Root, "deployment/rollback", g.Child, "plan.json"), &host) != nil || host.SHA256() != g.Child || readExecutionJSON(filepath.Join(m.c.store.Root, "deployment/rollback", g.Child, "journal.json"), &hj) != nil || hj.PlanSHA256 != g.Child || hj.Owners[g.ID] != g.UID {
			return bad
		}
		for _, r := range host.Resources {
			if r.ID == g.ID && deploymentplan.Matches(r.Desired, g.Object) {
				return nil
			}
		}
		return bad
	}
	return bad
}

// Archive payloads contain public ConfigMap values only. Existing flat files
// first acquire an old ..data generation; the one live switch publishes all
// new keys together. Repeat after an uncertain response verifies the new bytes.
const isolatedCustodyConfigMapAtomicWriter = `set -eu
old=$1; next=$2; mode=$3; group=$4; shift 4
verify() {
 stage=$1; root=$2; shift 2
 while [ "$#" -gt 0 ]; do
  key=$1; prior=$2; future=$3; shift 3
  hash=$prior; [ "$stage" != new ] || hash=$future
  [ "$hash" != - ] || continue
  [ -f "$root/$key" ]
  if [ "$root" != /volume ]; then [ ! -L "$root/$key" ]; fi
  [ "$(stat -Lc '%u:%g:%a' "$root/$key")" = "0:$group:$mode" ]
  actual=$(sha256sum "$root/$key"); [ "${actual%% *}" = "$hash" ]
 done
}
check_links() {
 while [ "$#" -gt 0 ]; do key=$1; prior=$2; shift 3
  if [ -L "/volume/$key" ]; then [ "$(readlink "/volume/$key")" = "..data/$key" ]
  elif [ "$prior" = - ]; then [ ! -e "/volume/$key" ]; fi
 done
}
check_links "$@"
if [ -L /volume/..data ] && [ "$(readlink /volume/..data)" = "$next" ]; then
 [ -d "/volume/$next" ] && [ ! -L "/volume/$next" ]
 verify new "/volume/$next" "$@"; verify new /volume "$@"; printf 'ok\n'; exit 0
fi
if [ -e /volume/..data ] || [ -L /volume/..data ]; then [ -L /volume/..data ] && [ "$(readlink /volume/..data)" = "$old" ]; fi
verify old /volume "$@"
for version in "$old" "$next"; do
 if [ -e "/volume/$version" ] || [ -L "/volume/$version" ]; then
  [ -d "/volume/$version" ] && [ ! -L "/volume/$version" ]
  stage=old; [ "$version" != "$next" ] || stage=new
  verify "$stage" "/volume/$version" "$@"
 fi
done
tar --extract --file - --directory /volume --same-owner --same-permissions
verify old "/volume/$old" "$@"; verify new "/volume/$next" "$@"
if [ ! -L /volume/..data ]; then ln -s "$old" /volume/..data; fi
links() {
 while [ "$#" -gt 0 ]; do
  key=$1; shift 3
  if [ -L "/volume/$key" ]; then [ "$(readlink "/volume/$key")" = "..data/$key" ]; continue; fi
  [ ! -e "/volume/.rtk-link-$key" ] && [ ! -L "/volume/.rtk-link-$key" ]
  ln -s "..data/$key" "/volume/.rtk-link-$key"
  mv -Tf "/volume/.rtk-link-$key" "/volume/$key"
 done
}
links "$@"
[ ! -e /volume/..data_next ] && [ ! -L /volume/..data_next ]
ln -s "$next" /volume/..data_next
mv -Tf /volume/..data_next /volume/..data
verify new /volume "$@"
printf 'ok\n'
`

func writeIsolatedCustodyProjection(ctx context.Context, docker, volume, owner string, old, next map[string]string, mode, group int64, log io.Writer) error {
	bad := errors.New("original owned custody ConfigMap native publication unavailable")
	if !filepath.IsAbs(docker) || !regexp.MustCompile(`^[A-Za-z0-9_.-]+$`).MatchString(volume) || mode < 0 || mode > 0777 || mode&0022 != 0 || group < 0 || len(old) == 0 || len(next) == 0 {
		return bad
	}
	raw, err := exec.CommandContext(ctx, docker, "volume", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, volume).Output()
	if err != nil || strings.TrimSpace(string(raw)) != owner {
		return bad
	}
	keys := map[string]bool{}
	for _, data := range []map[string]string{old, next} {
		for key := range data {
			if key != "transport.json" && key != "managed-root.pem" {
				return bad
			}
			keys[key] = true
		}
	}
	for key := range old {
		if _, ok := next[key]; !ok {
			return bad
		}
	}
	priorVersion := "..rtk_cm_" + deploymentplan.Digest(old)[:24]
	nextVersion := "..rtk_cm_" + deploymentplan.Digest(next)[:24]
	if priorVersion == nextVersion {
		return nil
	}
	var payload bytes.Buffer
	tw := tar.NewWriter(&payload)
	for _, part := range []struct {
		version string
		data    map[string]string
	}{{priorVersion, old}, {nextVersion, next}} {
		if tw.WriteHeader(&tar.Header{Name: part.version + "/", Mode: 0755, Uid: 0, Gid: int(group), Typeflag: tar.TypeDir}) != nil {
			return bad
		}
		for _, key := range sortedMapKeys(part.data) {
			value := part.data[key]
			if tw.WriteHeader(&tar.Header{Name: part.version + "/" + key, Mode: mode, Uid: 0, Gid: int(group), Size: int64(len(value)), Typeflag: tar.TypeReg}) != nil {
				return bad
			}
			if _, err := io.WriteString(tw, value); err != nil {
				return bad
			}
		}
	}
	if tw.Close() != nil {
		return bad
	}
	args := []string{"run", "--rm", "--interactive", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", "none", "--user", "0:0", "--read-only", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--security-opt", "no-new-privileges", "--mount", "type=volume,src=" + volume + ",dst=/volume", "--entrypoint", "/bin/sh", isolatedPKINativeImage, "-ec", isolatedCustodyConfigMapAtomicWriter, "custody-configmap", priorVersion, nextVersion, strconv.FormatInt(mode, 8), strconv.FormatInt(group, 10)}
	var ordered []string
	for key := range keys {
		ordered = append(ordered, key)
	}
	slices.Sort(ordered)
	for _, key := range ordered {
		prior := "-"
		if value, ok := old[key]; ok {
			prior = environmentPreflightBytesSHA256([]byte(value))
		}
		args = append(args, key, prior, environmentPreflightBytesSHA256([]byte(next[key])))
	}
	command := exec.CommandContext(ctx, docker, args...)
	command.Stdin = bytes.NewReader(payload.Bytes())
	command.Stderr = log
	result, err := command.Output()
	if err != nil || strings.TrimSpace(string(result)) != "ok" {
		return fmt.Errorf("%w: native command %v, fixed-protocol output %q", bad, err, result)
	}
	return nil
}

// Caller holds m.mu. A changed desired controller is handled by normal rollout,
// while this operation refreshes only an unchanged, already running generation.
func (m *isolatedDeploymentRuntime) refreshCustodyTransportProjection(ctx context.Context, g *isolatedDeploymentGeneration) (bool, error) {
	bad := func(stage string) error {
		return fmt.Errorf("original custody transport ConfigMap refresh rejected: %s", stage)
	}
	if m == nil || m.c == nil || g == nil || g.Projector == nil || m.active[g.ID] != g {
		return false, nil
	}
	parts := strings.Split(g.ID, "/")
	if len(parts) != 3 {
		return false, bad("invalid-owner")
	}
	id := "ConfigMap/" + parts[1] + "/" + environmentCustodyTrustName
	before := g.Inputs[id]
	if before == nil {
		return false, nil
	}
	object, inputs, snapshot, err := m.load(parts[0], parts[1], parts[2])
	if err != nil {
		return false, err
	}
	if deploymentplan.Map(object["metadata"])["uid"] != g.UID || deploymentplan.Digest(isolatedNativeRuntimeObject(object)) != deploymentplan.Digest(isolatedNativeRuntimeObject(g.Object)) {
		return false, nil
	}
	current := inputs[id]
	if current == nil {
		return false, bad("missing-selected-configmap")
	}
	if deploymentplan.Digest(isolatedNativeRuntimeObject(before)) == deploymentplan.Digest(isolatedNativeRuntimeObject(current)) {
		return false, nil
	}
	old, next, err := isolatedCustodyTransportDelta(m.c.cfg, before, current)
	if err != nil {
		return false, err
	}
	count := 0
	for key, prior := range g.Inputs {
		if deploymentplan.String(deploymentplan.Map(prior["metadata"])["uid"]) == "" {
			continue
		}
		count++
		if inputs[key] == nil || key != id && deploymentplan.Digest(isolatedNativeRuntimeObject(prior)) != deploymentplan.Digest(isolatedNativeRuntimeObject(inputs[key])) {
			return false, bad("other-original-input-changed")
		}
	}
	if count != len(inputs) {
		return false, bad("original-input-count-changed")
	}
	if m.admittedCustodyProjection(g, before, current) != nil {
		return false, bad("written-original-child-unverified")
	}
	pod := environmentPKIPod(g.Object)
	volume := managedNamedField(pod["volumes"], "pki-custody-trust")
	ref := deploymentplan.Map(volume["configMap"])
	if ref["name"] != environmentCustodyTrustName || len(certIssuerObjectList(ref["items"])) != 0 {
		return false, bad("volume-source-changed")
	}
	mode := int64(0644)
	if raw := ref["defaultMode"]; raw != nil {
		n, ok := raw.(float64)
		if !ok || n < 0 || n > 0777 || n != float64(int64(n)) {
			return false, bad("volume-mode-invalid")
		}
		mode = int64(n)
	}
	mode |= 0040
	first := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
	resolved, primary, err := m.resolvedSecurity(ctx, pod, first)
	if err != nil {
		return false, err
	}
	_, group, err := isolatedNativeJobSecurity(resolved, primary)
	if err != nil {
		return false, err
	}
	targets := map[string]bool{}
	for _, raw := range certIssuerObjectList(pod["containers"]) {
		container := deploymentplan.Map(raw)
		mount := managedNamedField(container["volumeMounts"], "pki-custody-trust")
		if mount == nil {
			continue
		}
		if mount["mountPath"] != environmentCustodyTrustPath || mount["readOnly"] != true || mount["subPath"] != nil || mount["subPathExpr"] != nil {
			return false, bad("container-mount-changed")
		}
		actual, ok := g.Containers[deploymentplan.String(container["name"])]
		if !ok || m.inspectContainer(ctx, g, actual, true) != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, bad("original-container-unavailable")
		}
		raw, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", "{{json .Mounts}}", actual.ID).Output()
		var mounts []struct {
			Type, Name, Destination string
			RW                      bool
		}
		if err != nil || json.Unmarshal(raw, &mounts) != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, bad("container-mount-inspection-failed")
		}
		found := ""
		for _, mount := range mounts {
			if mount.Destination == environmentCustodyTrustPath {
				if found != "" || mount.Type != "volume" || mount.RW {
					return false, bad("container-mount-invalid")
				}
				found = mount.Name
			}
		}
		if found == "" || !slices.Contains(g.Projector.volumes, found) {
			return false, bad("projection-volume-not-original")
		}
		targets[found] = true
	}
	if len(targets) == 0 {
		return false, bad("projection-mount-missing")
	}
	for target := range targets {
		if err := writeIsolatedCustodyProjection(ctx, m.docker, target, m.c.foundationOwner, old, next, mode, group, g.Log); err != nil {
			return false, err
		}
	}
	_, _, after, err := m.load(parts[0], parts[1], parts[2])
	if err != nil || after != snapshot {
		return false, bad("snapshot-changed-during-refresh")
	}
	g.Inputs[id] = current
	g.Snapshot = snapshot
	return true, nil
}

func isolatedCustodyProjectionFixture(t *testing.T) (deploymentConfig, deploymentplan.Object, deploymentplan.Object, deploymentplan.Object) {
	t.Helper()
	cfg, _, runtime, service := createServiceRecipeFixture(t, "dev")
	generation := strings.Repeat("a", 64)
	managed := service.Root
	managed.Domain = "openbao_tls"
	managed.Status = "ready"
	old, err := renderEnvironmentCustodyTrust(cfg, generation, runtime.TransportCAPEM, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	overlap, err := renderEnvironmentCustodyTrust(cfg, generation, runtime.TransportCAPEM, &managed, false)
	if err != nil {
		t.Fatal(err)
	}
	managed.Status = "active"
	final, err := renderEnvironmentCustodyTrust(cfg, generation, runtime.TransportCAPEM, &managed, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, defs := range [][]deploymentplan.Definition{old, overlap, final} {
		meta := deploymentplan.Map(defs[0].Object["metadata"])
		meta["uid"], meta["resourceVersion"] = "original-custody-configmap", "1"
	}
	return cfg, old[0].Object, overlap[0].Object, final[0].Object
}

func TestIsolatedCustodyProjectionRequiresWrittenOriginalChild(t *testing.T) {
	cfg, old, next, _ := isolatedCustodyProjectionFixture(t)
	if _, _, err := isolatedCustodyTransportDelta(cfg, old, next); err != nil {
		t.Fatal(err)
	}
	plan, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: cfg.Environment, Stack: cfg.Values["CLOUD_STACK_NAME"], Operation: "scoped", ConfigurationSHA256: "config", ReleaseSHA256: "release", BindingsSHA256: "bindings"}, []deploymentplan.Definition{{Object: next, Phase: "configuration"}}, []deploymentplan.Object{old})
	if err != nil || len(plan.Resources) != 1 {
		t.Fatal(err)
	}
	written, err := plan.Resources[0].Body(old)
	if err != nil {
		t.Fatal(err)
	}
	id := deploymentplan.ID(old)
	j := deploymentplan.Journal{PlanSHA256: plan.SHA256(), Owners: map[string]string{id: "original-custody-configmap"}, Completed: []string{id}}
	if err := isolatedCustodyWrittenConfigMap(plan, j, old, written); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"unwritten", "owner", "body", "other-key", "generation"} {
		t.Run(change, func(t *testing.T) {
			actual := deploymentplan.Clone(written)
			proof := j
			proof.Owners = map[string]string{id: "original-custody-configmap"}
			switch change {
			case "unwritten":
				proof.Completed = nil
			case "owner":
				proof.Owners[id] = "replacement"
			case "body":
				deploymentplan.Map(actual["metadata"])["uid"] = "replacement"
			case "other-key":
				deploymentplan.Map(actual["data"])["unknown"] = "foreign"
			case "generation":
				deploymentplan.Map(deploymentplan.Map(actual["metadata"])["annotations"])["rtk.realtek.com/create-generation"] = strings.Repeat("f", 64)
			}
			if isolatedCustodyWrittenConfigMap(plan, proof, old, actual) == nil {
				t.Fatal("unwritten or changed original ConfigMap accepted")
			}
		})
	}
	for _, change := range []string{"owner", "other-key", "generation", "root"} {
		t.Run("delta-"+change, func(t *testing.T) {
			actual := deploymentplan.Clone(next)
			switch change {
			case "owner":
				deploymentplan.Map(actual["metadata"])["uid"] = "replacement"
			case "other-key":
				deploymentplan.Map(actual["data"])["unknown"] = "foreign"
			case "generation":
				deploymentplan.Map(deploymentplan.Map(actual["metadata"])["annotations"])["rtk.realtek.com/create-generation"] = strings.Repeat("f", 64)
			case "root":
				deploymentplan.Map(actual["data"])["managed-root.pem"] = "foreign"
			}
			if _, _, err := isolatedCustodyTransportDelta(cfg, old, actual); err == nil {
				t.Fatal("foreign custody data accepted")
			}
		})
	}
}

func TestIsolatedCustodyConfigMapNativeAtomicRefresh(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_CONFIGMAP_REFRESH") != "1" {
		t.Skip("explicit owned native ConfigMap refresh required")
	}
	cfg, old, overlap, final := isolatedCustodyProjectionFixture(t)
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if os.Chmod(root, 0700) != nil {
		t.Fatal("private projection root unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	owner := "rtk-custody-configmap-" + environmentPreflightBytesSHA256([]byte(root))[:24]
	projector := &isolatedAccountRuntime{docker: docker, root: root, owner: owner, image: isolatedPKINativeImage}
	defer projector.close()
	namespace := deploymentplan.String(deploymentplan.Map(old["metadata"])["namespace"])
	volume, err := projector.projectVolume(ctx, namespace, deploymentplan.Map(environmentCreateServiceVolume("pki-custody-trust", "configMap", environmentCustodyTrustName)), map[string]deploymentplan.Object{deploymentplan.ID(old): old}, 10001)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(ctx, docker, "run", "--detach", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+owner, "--network", "none", "--user", "10001:10001", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--mount", "type=volume,src="+volume+",dst=/trust,readonly", "--entrypoint", "/bin/sleep", isolatedPKINativeImage, "infinity").Output()
	reader := strings.TrimSpace(string(out))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(reader) {
		t.Fatal("owned native readonly reader unavailable")
	}
	defer func() {
		raw, err := exec.Command(docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, reader).Output()
		if err == nil && strings.TrimSpace(string(raw)) == owner+"|none" {
			_ = exec.Command(docker, "rm", "--force", reader).Run()
		}
	}()
	read := func(key string) string {
		t.Helper()
		raw, err := exec.CommandContext(ctx, docker, "exec", reader, "cat", "/trust/"+key).Output()
		if err != nil {
			t.Fatal("native projected file unavailable")
		}
		return string(raw)
	}
	originalReader := reader
	before := old
	for _, target := range []deploymentplan.Object{overlap, final} {
		prior, next, err := isolatedCustodyTransportDelta(cfg, before, target)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeIsolatedCustodyProjection(ctx, docker, volume, owner, prior, next, 0644, 10001, io.Discard); err != nil {
			t.Fatal(err)
		}
		for key, value := range next {
			if read(key) != value {
				t.Fatal("native mounted public snapshot differs", key)
			}
		}
		mode, err := exec.CommandContext(ctx, docker, "exec", reader, "stat", "-Lc", "%u:%g:%a", "/trust/transport.json").Output()
		if err != nil || strings.TrimSpace(string(mode)) != "0:10001:644" {
			t.Fatal("native projection owner/mode changed")
		}
		if err := writeIsolatedCustodyProjection(ctx, docker, volume, owner, prior, next, 0644, 10001, io.Discard); err != nil {
			t.Fatal("uncertain-response replay did not verify existing native bytes", err)
		}
		before = target
	}
	if reader != originalReader {
		t.Fatal("public projection restarted its native reader")
	}
	if exec.CommandContext(ctx, docker, "exec", reader, "/bin/sh", "-ec", "printf rejected > /trust/transport.json").Run() == nil {
		t.Fatal("readonly native consumer mutated projected trust")
	}
	oldData, _ := isolatedRenderedObjectValues(old)
	nextData, _ := isolatedRenderedObjectValues(overlap)
	if writeIsolatedCustodyProjection(ctx, docker, volume, "foreign-owner", oldData, nextData, 0644, 10001, io.Discard) == nil || writeIsolatedCustodyProjection(ctx, docker, volume, owner, oldData, nextData, 0644, 10001, io.Discard) == nil {
		t.Fatal("foreign owner or stale native preimage accepted")
	}
	if read("transport.json") != deploymentplan.String(deploymentplan.Map(final["data"])["transport.json"]) {
		t.Fatal("rejected refresh changed current public trust")
	}
}
