package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This adapter runs the original rendered Account container on the existing
// test-owned foundation network. Only its Kubernetes owner envelope is
// synthetic. Native HTTP responses, runtime identity and Secret files are real;
// no receipt, ACK, identity, database row, or successful response is invented.
// An unknown launch outcome is retained as an exclusive intent and never replayed.
type isolatedAccountRuntime struct {
	t                                                           *testing.T
	mu                                                          sync.Mutex
	docker, root, objects, network, owner, stack, image         string
	original, replicaUID, podUID, container, imageID, startedAt string
	pendingName, deploymentUID                                  string
	endpointURL, target                                         string
	listener                                                    net.Listener
	nativeCancel                                                context.CancelFunc
	capturedObject                                              deploymentplan.Object
	capturedInputs                                              map[string]deploymentplan.Object
	projectionStops                                             []func()
	volumes                                                     []string
	volumeHolders                                               map[string]string
}

const isolatedAccountNativeImage = "ghcr.io/hkt999rtk/rtk_account_manager/account-manager@sha256:1d118e86ec9bbc35c213f0e162b3a974a6ab49adc535491727d12c7e1b8e58a0"
const isolatedAccountNativeConfig = "sha256:10441aae65ee84b882e5f3c7f199bc1ee00eeac8d8916ceaf59f7ccb0588e80d"

func newIsolatedAccountRuntime(t *testing.T, docker, root, objects, network, owner, stack, selectedImage string) *isolatedAccountRuntime {
	t.Helper()
	if !filepath.IsAbs(docker) || !isolatedMigrationControllerRootValid(root) || !isolatedMigrationControllerRootValid(objects) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(network) || owner == "" || !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(stack) || selectedImage != isolatedAccountNativeImage {
		t.Fatal("exact private isolated Account runtime inputs required")
	}
	c := &isolatedAccountRuntime{t: t, docker: docker, root: root, objects: objects, network: network, owner: owner, stack: stack, image: selectedImage}
	t.Cleanup(c.close)
	return c
}

func (c *isolatedAccountRuntime) namespace() string { return c.stack + "-account-manager" }

func (c *isolatedAccountRuntime) load() (deploymentplan.Object, map[string]deploymentplan.Object, string, error) {
	bad := errors.New("isolated Account original configuration unavailable")
	var deployment deploymentplan.Object
	ns := c.namespace()
	if readExecutionJSON(filepath.Join(c.objects, "Deployment_"+ns+"_account-manager.json"), &deployment) != nil || deployment["kind"] != "Deployment" {
		return nil, nil, "", bad
	}
	meta := deploymentplan.Map(deployment["metadata"])
	uid := deploymentplan.String(meta["uid"])
	if meta["name"] != "account-manager" || meta["namespace"] != ns || !regexp.MustCompile(`^[A-Za-z0-9.-]+$`).MatchString(uid) || meta["deletionTimestamp"] != nil || deploymentplan.Map(meta["labels"])["rtk.realtek.com/stack"] != c.stack {
		return nil, nil, "", bad
	}
	pod := environmentPKIPod(deployment)
	containers := certIssuerObjectList(pod["containers"])
	if len(containers) != 1 || deploymentplan.Map(containers[0])["image"] != c.image {
		return nil, nil, "", bad
	}
	container := deploymentplan.Map(containers[0])
	inventory := map[string]deploymentplan.Object{}
	load := func(kind, name string) bool {
		if !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`).MatchString(name) {
			return false
		}
		id := kind + "/" + ns + "/" + name
		if inventory[id] != nil {
			return true
		}
		var object deploymentplan.Object
		if readExecutionJSON(filepath.Join(c.objects, kind+"_"+ns+"_"+name+".json"), &object) != nil || object["kind"] != kind {
			return false
		}
		m := deploymentplan.Map(object["metadata"])
		if m["name"] != name || m["namespace"] != ns || deploymentplan.String(m["uid"]) == "" || m["deletionTimestamp"] != nil {
			return false
		}
		inventory[id] = object
		return true
	}
	for _, raw := range certIssuerObjectList(container["envFrom"]) {
		ref := deploymentplan.Map(deploymentplan.Map(raw)["secretRef"])
		if !load("Secret", deploymentplan.String(ref["name"])) {
			return nil, nil, "", bad
		}
	}
	for _, raw := range certIssuerObjectList(container["env"]) {
		ref := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(raw)["valueFrom"])["secretKeyRef"])
		if len(ref) > 0 && !load("Secret", deploymentplan.String(ref["name"])) {
			return nil, nil, "", bad
		}
	}
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		volume := deploymentplan.Map(raw)
		if ref := deploymentplan.Map(volume["secret"]); len(ref) > 0 {
			if !load("Secret", deploymentplan.String(ref["secretName"])) {
				return nil, nil, "", bad
			}
		} else if ref := deploymentplan.Map(volume["configMap"]); len(ref) > 0 {
			if !load("ConfigMap", deploymentplan.String(ref["name"])) {
				return nil, nil, "", bad
			}
		} else {
			return nil, nil, "", bad
		}
	}
	// Status is generated from this process and may change; the original owner,
	// generation, template and every referenced Secret UID/content may not.
	original := deploymentplan.Clone(deployment)
	delete(original, "status")
	digest := deploymentplan.Digest(deploymentplan.Object{"deployment": original, "inventory": inventory})
	return deployment, inventory, digest, nil
}

func isolatedRenderedObjectValues(object deploymentplan.Object) (map[string]string, error) {
	bad := errors.New("isolated rendered Secret or ConfigMap unavailable")
	values := map[string]string{}
	for key, raw := range deploymentplan.Map(object["data"]) {
		value, ok := raw.(string)
		if !ok {
			return nil, bad
		}
		if object["kind"] == "Secret" {
			decoded, err := base64.StdEncoding.DecodeString(value)
			if err != nil {
				return nil, bad
			}
			value = string(decoded)
		}
		values[key] = value
	}
	if object["kind"] == "ConfigMap" && len(deploymentplan.Map(object["binaryData"])) > 0 {
		return nil, bad
	}
	for key, raw := range deploymentplan.Map(object["stringData"]) {
		value, ok := raw.(string)
		if !ok {
			return nil, bad
		}
		if _, duplicate := values[key]; duplicate {
			return nil, bad
		}
		values[key] = value
	}
	return values, nil
}

// Kubernetes treats omitted and null EnvVar fields as their zero values.
// An empty value may accompany valueFrom; a nonempty value and a source still
// conflict. Work on a clone so the selected original Pod stays unchanged.
func isolatedNormalizeEnvItem(raw any) deploymentplan.Object {
	item := deploymentplan.Clone(deploymentplan.Map(raw))
	if value, present := item["valueFrom"]; present && value == nil {
		delete(item, "valueFrom")
	}
	if value, present := item["value"]; present && value == nil {
		delete(item, "value")
	}
	if item["valueFrom"] != nil && item["value"] == "" {
		delete(item, "value")
	}
	if len(item) == 1 && item["name"] != nil {
		item["value"] = ""
	}
	return item
}

// Translate only the single-container envelope actually needed by the initial
// native runtime. Scheduling constraints are intentionally not simulated.
func isolatedRenderedContainerEnvironment(container deploymentplan.Object, namespace string, objects map[string]deploymentplan.Object) (map[string]string, error) {
	bad := errors.New("isolated rendered container environment unsupported")
	values := map[string]string{}
	validName := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	put := func(name, value string) bool {
		if !validName.MatchString(name) || strings.ContainsAny(value, "\r\n\x00") {
			return false
		}
		values[name] = value
		return true
	}
	for _, raw := range certIssuerObjectList(container["envFrom"]) {
		item := deploymentplan.Map(raw)
		ref := deploymentplan.Map(item["secretRef"])
		if len(item) != 1 || len(ref) != 1 {
			return nil, fmt.Errorf("%w: unsupported envFrom shape", bad)
		}
		object := objects["Secret/"+namespace+"/"+deploymentplan.String(ref["name"])]
		if object == nil {
			return nil, fmt.Errorf("%w: envFrom Secret missing", bad)
		}
		source, err := isolatedRenderedObjectValues(object)
		if err != nil {
			return nil, fmt.Errorf("%w: envFrom Secret data invalid", bad)
		}
		for k, v := range source {
			if !put(k, v) {
				return nil, fmt.Errorf("%w: envFrom contains an invalid name or unsupported multiline value", bad)
			}
		}
	}
	seen := map[string]bool{}
	for _, raw := range certIssuerObjectList(container["env"]) {
		item := isolatedNormalizeEnvItem(raw)
		name := deploymentplan.String(item["name"])
		if len(item) != 2 || seen[name] {
			if validName.MatchString(name) {
				_, hasValue := item["value"]
				_, hasValueFrom := item["valueFrom"]
				return nil, fmt.Errorf("%w: explicit env %s (fields=%d value=%t valueFrom=%t valueFromType=%T valueFromFields=%d duplicate=%t)", bad, name, len(item), hasValue, hasValueFrom, item["valueFrom"], len(deploymentplan.Map(item["valueFrom"])), seen[name])
			}
			return nil, fmt.Errorf("%w: duplicate or unsupported explicit env shape", bad)
		}
		seen[name] = true
		value, direct := item["value"].(string)
		if !direct {
			from := deploymentplan.Map(item["valueFrom"])
			ref := deploymentplan.Map(from["secretKeyRef"])
			if len(from) != 1 || len(ref) != 2 {
				return nil, fmt.Errorf("%w: unsupported env valueFrom shape", bad)
			}
			object := objects["Secret/"+namespace+"/"+deploymentplan.String(ref["name"])]
			if object == nil {
				return nil, fmt.Errorf("%w: referenced env Secret missing", bad)
			}
			source, err := isolatedRenderedObjectValues(object)
			if err != nil {
				return nil, fmt.Errorf("%w: referenced env Secret data invalid", bad)
			}
			var exists bool
			value, exists = source[deploymentplan.String(ref["key"])]
			if !exists {
				secretName, secretKey := deploymentplan.String(ref["name"]), deploymentplan.String(ref["key"])
				if regexp.MustCompile(`^[A-Za-z0-9_.-]+$`).MatchString(secretName) && regexp.MustCompile(`^[A-Za-z0-9_.-]+$`).MatchString(secretKey) {
					return nil, fmt.Errorf("%w: referenced env Secret key missing for %s/%s", bad, secretName, secretKey)
				}
				return nil, fmt.Errorf("%w: referenced env Secret key missing", bad)
			}
		}
		// Kubernetes expansion is unsupported until a native need exists.
		if strings.Contains(value, "$(") || !put(name, value) {
			return nil, fmt.Errorf("%w: invalid env name, expansion or multiline value", bad)
		}
	}
	return values, nil
}

func isolatedRenderedSecurityAndResources(pod, container deploymentplan.Object) ([]string, int64, error) {
	bad := errors.New("isolated rendered security or resources unsupported")
	security := deploymentplan.Map(pod["securityContext"])
	for key := range security {
		switch key {
		case "runAsNonRoot", "runAsUser", "runAsGroup", "fsGroup", "fsGroupChangePolicy", "seccompProfile":
		default:
			return nil, 0, bad
		}
	}
	user, uok := security["runAsUser"].(float64)
	group, gok := security["runAsGroup"].(float64)
	fsGroup, fok := security["fsGroup"].(float64)
	if !uok || !gok || !fok || user <= 0 || group <= 0 || fsGroup <= 0 || user != float64(int64(user)) || group != float64(int64(group)) || fsGroup != float64(int64(fsGroup)) || security["runAsNonRoot"] != true {
		return nil, 0, bad
	}
	if policy := security["fsGroupChangePolicy"]; policy != nil && policy != "OnRootMismatch" && policy != "Always" {
		return nil, 0, bad
	}
	if seccomp := deploymentplan.Map(security["seccompProfile"]); len(seccomp) != 1 || seccomp["type"] != "RuntimeDefault" {
		return nil, 0, bad
	}
	args := []string{"--user", fmt.Sprintf("%d:%d", int64(user), int64(group)), "--group-add", strconv.FormatInt(int64(fsGroup), 10)}
	cs := deploymentplan.Map(container["securityContext"])
	for key := range cs {
		switch key {
		case "allowPrivilegeEscalation", "capabilities", "readOnlyRootFilesystem":
		default:
			return nil, 0, bad
		}
	}
	if value := cs["allowPrivilegeEscalation"]; value != nil {
		if value != false {
			return nil, 0, bad
		}
		args = append(args, "--security-opt", "no-new-privileges")
	}
	if value := cs["readOnlyRootFilesystem"]; value != nil {
		if value != true {
			return nil, 0, bad
		}
		args = append(args, "--read-only")
	}
	if caps := deploymentplan.Map(cs["capabilities"]); len(caps) > 0 {
		drop := certIssuerObjectList(caps["drop"])
		if len(caps) != 1 || len(drop) != 1 || drop[0] != "ALL" {
			return nil, 0, bad
		}
		args = append(args, "--cap-drop", "ALL")
	}
	for kind, raw := range deploymentplan.Map(container["resources"]) {
		if kind != "limits" && kind != "requests" {
			return nil, 0, bad
		}
		for resource, rawValue := range deploymentplan.Map(raw) {
			value := deploymentplan.String(rawValue)
			switch resource {
			case "cpu":
				if !regexp.MustCompile(`^[0-9]+(\.[0-9]+)?m?$`).MatchString(value) {
					return nil, 0, bad
				}
				number, err := strconv.ParseFloat(strings.TrimSuffix(value, "m"), 64)
				if err != nil || number <= 0 {
					return nil, 0, bad
				}
				if strings.HasSuffix(value, "m") {
					number /= 1000
				}
				if kind == "limits" {
					args = append(args, "--cpus", strconv.FormatFloat(number, 'f', -1, 64))
				}
			case "memory":
				match := regexp.MustCompile(`^([1-9][0-9]*)(Ki|Mi|Gi)$`).FindStringSubmatch(value)
				if len(match) != 3 {
					return nil, 0, bad
				}
				number, err := strconv.ParseUint(match[1], 10, 52)
				if err != nil {
					return nil, 0, bad
				}
				multiplier := map[string]uint64{"Ki": 1024, "Mi": 1024 * 1024, "Gi": 1024 * 1024 * 1024}[match[2]]
				if number > (^uint64(0))/multiplier {
					return nil, 0, bad
				}
				if kind == "limits" {
					args = append(args, "--memory", strconv.FormatUint(number*multiplier, 10))
				}
			default:
				return nil, 0, bad
			}
		}
	}
	return args, int64(fsGroup), nil
}

func (c *isolatedAccountRuntime) networkOwned(ctx context.Context) bool {
	raw, err := exec.CommandContext(ctx, c.docker, "network", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}|{{.Internal}}`, c.network).Output()
	return err == nil && strings.TrimSpace(string(raw)) == c.owner+"|true"
}

// Project Secret/ConfigMap bytes through private Docker volumes. The helper
// uses the same pinned image, no network, and only file-ownership capabilities.
// fsGroup adds group-read permission just as kubelet does for Secret volumes;
// the application mounts the populated volume read-only with its rendered UID.
func (c *isolatedAccountRuntime) projectVolume(ctx context.Context, namespace string, volume deploymentplan.Object, objects map[string]deploymentplan.Object, fsGroup int64) (string, error) {
	bad := errors.New("isolated rendered volume unsupported")
	if len(volume) != 2 {
		return "", bad
	}
	ref := deploymentplan.Map(volume["secret"])
	kind, name := "Secret", deploymentplan.String(ref["secretName"])
	if len(ref) == 0 {
		ref = deploymentplan.Map(volume["configMap"])
		kind, name = "ConfigMap", deploymentplan.String(ref["name"])
	}
	for key := range ref {
		if key != "secretName" && key != "name" && key != "defaultMode" && key != "items" {
			return "", bad
		}
	}
	object := objects[kind+"/"+namespace+"/"+name]
	if object == nil {
		return "", bad
	}
	values, err := isolatedRenderedObjectValues(object)
	if err != nil {
		return "", bad
	}
	mode := int64(0644)
	if raw := ref["defaultMode"]; raw != nil {
		number, ok := raw.(float64)
		if !ok || number < 0 || number > 0777 || number != float64(int64(number)) {
			return "", bad
		}
		mode = int64(number)
	}
	type entry struct {
		key, target string
		mode        int64
	}
	var entries []entry
	if items := certIssuerObjectList(ref["items"]); len(items) > 0 {
		for _, raw := range items {
			item := deploymentplan.Map(raw)
			if len(item) < 2 || len(item) > 3 {
				return "", bad
			}
			itemMode := mode
			if raw := item["mode"]; raw != nil {
				number, ok := raw.(float64)
				if !ok || number < 0 || number > 0777 || number != float64(int64(number)) {
					return "", bad
				}
				itemMode = int64(number)
			}
			entries = append(entries, entry{deploymentplan.String(item["key"]), deploymentplan.String(item["path"]), itemMode})
		}
	} else {
		for _, key := range sortedMapKeys(values) {
			entries = append(entries, entry{key, key, mode})
		}
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	seen := map[string]bool{}
	for _, item := range entries {
		value, exists := values[item.key]
		if !exists || item.target == "" || item.target != path.Clean(item.target) || strings.Contains(item.target, "/") || item.target == "." || item.target == ".." || seen[item.target] {
			_ = tw.Close()
			return "", bad
		}
		seen[item.target] = true
		if kind == "ConfigMap" && item.target == serviceSessionReferenceKey {
			if err := writeIsolatedBootstrapSessionProjection(tw, value, item.mode|0040, fsGroup); err != nil {
				return "", err
			}
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: item.target, Mode: item.mode | 0040, Uid: 0, Gid: int(fsGroup), Size: int64(len(value)), Typeflag: tar.TypeReg}); err != nil {
			return "", bad
		}
		if _, err := io.WriteString(tw, value); err != nil {
			return "", bad
		}
	}
	if err := tw.Close(); err != nil {
		return "", bad
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", bad
	}
	name = "rtk-account-secret-" + hex.EncodeToString(nonce[:])
	if exec.CommandContext(ctx, c.docker, "volume", "create", "--label", "rtk.test.owner="+c.owner, name).Run() != nil {
		return "", bad
	}
	c.volumes = append(c.volumes, name)
	args := []string{"run", "--rm", "--interactive", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + c.owner, "--network", "none", "--user", "0:0", "--read-only", "--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--mount", "type=volume,src=" + name + ",dst=/volume", "--entrypoint", "/bin/tar", c.image, "--extract", "--file", "-", "--directory", "/volume", "--same-owner", "--same-permissions"}
	cmd := exec.CommandContext(ctx, c.docker, args...)
	cmd.Stdin = &archive
	if cmd.Run() != nil {
		return "", bad
	}
	return name, nil
}

// Validate the concrete initial native Pod envelope before touching Docker.
// Scheduling is owned by the external Kubernetes model; its declared fields
// remain present in the synthetic Pod and are never converted to app settings.
func validateIsolatedInitialRuntimePod(pod deploymentplan.Object, role string) error {
	allowed := map[string]bool{"containers": true, "volumes": true, "imagePullSecrets": true, "topologySpreadConstraints": true, "securityContext": true, "automountServiceAccountToken": true, "dnsPolicy": true, "restartPolicy": true, "schedulerName": true, "terminationGracePeriodSeconds": true, "nodeSelector": true, "tolerations": true, "affinity": true}
	for key, want := range map[string]string{"dnsPolicy": "ClusterFirst", "restartPolicy": "Always", "schedulerName": "default-scheduler"} {
		if value, present := pod[key]; present && value != want {
			return fmt.Errorf("isolated initial native unsupported API default %q", key)
		}
	}
	if raw, present := pod["terminationGracePeriodSeconds"]; present {
		value, ok := raw.(float64)
		if !ok || value < 0 || value != float64(int64(value)) {
			return errors.New("isolated initial native termination grace invalid")
		}
	}
	if raw, present := pod["nodeSelector"]; present {
		selector, ok := raw.(map[string]any)
		if !ok {
			return errors.New("isolated initial native node selector invalid")
		}
		for key, value := range selector {
			if key == "" {
				return errors.New("isolated initial native node selector invalid")
			}
			if _, ok := value.(string); !ok {
				return errors.New("isolated initial native node selector invalid")
			}
		}
	}
	if raw, present := pod["tolerations"]; present {
		list, ok := raw.([]any)
		if !ok {
			return errors.New("isolated initial native tolerations invalid")
		}
		for _, raw := range list {
			item, ok := raw.(map[string]any)
			if !ok {
				return errors.New("isolated initial native toleration invalid")
			}
			for key, value := range item {
				switch key {
				case "key", "value":
					if _, ok := value.(string); !ok {
						return errors.New("isolated initial native toleration value invalid")
					}
				case "operator":
					if value != "Equal" && value != "Exists" {
						return errors.New("isolated initial native toleration operator invalid")
					}
				case "effect":
					if value != "" && value != "NoSchedule" && value != "PreferNoSchedule" && value != "NoExecute" {
						return errors.New("isolated initial native toleration effect invalid")
					}
				case "tolerationSeconds":
					number, ok := value.(float64)
					if !ok || number < 0 || number != float64(int64(number)) {
						return errors.New("isolated initial native toleration duration invalid")
					}
				default:
					return fmt.Errorf("isolated initial native toleration field=%q", key)
				}
			}
		}
	}
	if raw, present := pod["affinity"]; present {
		affinity, ok := raw.(map[string]any)
		if !ok {
			return errors.New("isolated initial native affinity invalid")
		}
		for key, raw := range affinity {
			if key != "nodeAffinity" && key != "podAffinity" && key != "podAntiAffinity" {
				return fmt.Errorf("isolated initial native affinity field=%q", key)
			}
			terms, ok := raw.(map[string]any)
			if !ok {
				return errors.New("isolated initial native affinity terms invalid")
			}
			for name, value := range terms {
				switch name {
				case "requiredDuringSchedulingIgnoredDuringExecution":
					if key == "nodeAffinity" {
						if _, ok := value.(map[string]any); !ok {
							return errors.New("isolated initial native required node affinity invalid")
						}
					} else if _, ok := value.([]any); !ok {
						return errors.New("isolated initial native required Pod affinity invalid")
					}
				case "preferredDuringSchedulingIgnoredDuringExecution":
					if _, ok := value.([]any); !ok {
						return errors.New("isolated initial native preferred affinity invalid")
					}
				default:
					return fmt.Errorf("isolated initial native affinity term=%q", name)
				}
			}
		}
	}
	if role == "pki-controller" || role == "certissuer" {
		allowed["serviceAccountName"] = true
	} else if role != "account-manager" {
		return errors.New("isolated initial native role unavailable")
	}
	for key := range pod {
		if !allowed[key] {
			return fmt.Errorf("isolated initial native pod-envelope field=%q", key)
		}
	}
	for _, raw := range certIssuerObjectList(pod["containers"]) {
		container := deploymentplan.Map(raw)
		for key := range container {
			switch key {
			case "name", "image", "imagePullPolicy", "ports", "envFrom", "env", "volumeMounts", "command", "args", "resources", "securityContext", "readinessProbe", "livenessProbe":
			case "terminationMessagePath":
				if container[key] != "/dev/termination-log" {
					return errors.New("isolated initial native termination log path unsupported")
				}
			case "terminationMessagePolicy":
				if container[key] != "File" {
					return errors.New("isolated initial native termination log policy unsupported")
				}
			default:
				return fmt.Errorf("isolated initial native container-envelope field=%q", key)
			}
		}
	}
	return nil
}

func (c *isolatedAccountRuntime) start(ctx context.Context, deployment deploymentplan.Object, objects map[string]deploymentplan.Object, digest string) error {
	bad := func(boundary string) error { return errors.New("isolated Account runtime rejected: " + boundary) }
	if !c.networkOwned(ctx) {
		return bad("network-owner")
	}
	raw, err := exec.CommandContext(ctx, c.docker, "image", "inspect", "--format", "{{.Id}}|{{.Os}}/{{.Architecture}}", c.image).Output()
	if err != nil || strings.TrimSpace(string(raw)) != isolatedAccountNativeConfig+"|linux/amd64" {
		return bad("selected-image")
	}
	pod := environmentPKIPod(deployment)
	if replicas := deploymentplan.Map(deployment["spec"])["replicas"]; replicas != float64(1) {
		return bad("single-replica")
	}
	if err := validateIsolatedInitialRuntimePod(pod, "account-manager"); err != nil {
		return err
	}
	if value := pod["automountServiceAccountToken"]; value != nil && value != false {
		return bad("service-account")
	}
	containers := certIssuerObjectList(pod["containers"])
	if len(containers) != 1 {
		return bad("container-count")
	}
	container := deploymentplan.Map(containers[0])
	values, err := isolatedRenderedContainerEnvironment(container, c.namespace(), objects)
	if err != nil {
		return err
	}
	security, fsGroup, err := isolatedRenderedSecurityAndResources(pod, container)
	if err != nil {
		return err
	}
	// The native image's regular HTTP port is the official Account tunnel.
	portFound := false
	for _, raw := range certIssuerObjectList(container["ports"]) {
		p := deploymentplan.Map(raw)
		if p["name"] == "http" && p["containerPort"] == float64(8080) {
			portFound = true
		}
	}
	if !portFound {
		return bad("native-port")
	}
	uid := deploymentplan.String(deploymentplan.Map(deployment["metadata"])["uid"])
	intent, err := os.OpenFile(filepath.Join(c.root, "account-intent-"+uid), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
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
	c.captureNativeInputs(deployment, objects)
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return bad("nonce")
	}
	name := "rtk-account-runtime-" + hex.EncodeToString(nonce[:])
	c.pendingName, c.deploymentUID = name, uid
	args := []string{"run", "--detach", "--platform", "linux/amd64", "--pull=never", "--name", name, "--label", "rtk.test.owner=" + c.owner, "--label", "rtk.test.deployment=" + uid, "--network", c.network, "--network-alias", "account-manager." + c.namespace() + ".svc", "--network-alias", "account-manager." + c.namespace() + ".svc.cluster.local"}
	args = append(args, security...)
	env, err := os.CreateTemp(c.root, ".account-env-")
	if err != nil {
		return bad("environment-file")
	}
	defer os.Remove(env.Name())
	if err := env.Chmod(0600); err != nil {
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
		v := deploymentplan.Map(raw)
		n := deploymentplan.String(v["name"])
		if n == "" || volumes[n] != nil {
			return bad("volume-name")
		}
		volumes[n] = v
	}
	mounted := map[string]bool{}
	for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
		mount := deploymentplan.Map(raw)
		n := deploymentplan.String(mount["name"])
		target := deploymentplan.String(mount["mountPath"])
		if len(mount) != 3 || mount["readOnly"] != true || volumes[n] == nil || mounted[n] || !strings.HasPrefix(target, "/") || target != path.Clean(target) || strings.ContainsAny(target, ",\r\n\x00") {
			return bad("volume-mount")
		}
		mounted[n] = true
		volume, err := c.projectVolume(ctx, c.namespace(), volumes[n], objects, fsGroup)
		if err != nil {
			return err
		}
		args = append(args, "--mount", "type=volume,src="+volume+",dst="+target+",readonly")
	}
	if len(mounted) != len(volumes) {
		return bad("unmounted-volume")
	}
	command := certIssuerObjectList(container["command"])
	if len(command) > 0 {
		first, ok := command[0].(string)
		if !ok || first == "" {
			return bad("command")
		}
		args = append(args, "--entrypoint", first)
	}
	args = append(args, c.image)
	program := certIssuerObjectList(container["args"])
	if len(command) > 0 {
		program = append(command[1:], program...)
	}
	for _, raw := range program {
		value, ok := raw.(string)
		if !ok || strings.ContainsRune(value, '\x00') {
			return bad("arguments")
		}
		args = append(args, value)
	}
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
	c.endpointURL = "http://" + c.target
	transportCtx, cancel := context.WithCancel(context.Background())
	c.nativeCancel = cancel
	go func() { _ = serveIsolatedNativeTCP(transportCtx, listener, c.docker, c.owner, id, 8080, c.inspect) }()
	return nil
}

func (c *isolatedAccountRuntime) inspect(ctx context.Context) error {
	bad := errors.New("isolated Account actual process unavailable")
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(c.container) || !c.networkOwned(ctx) {
		return bad
	}
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .State.StartedAt}},{{json (index .Config.Labels "rtk.test.owner")}},{{json .HostConfig.NetworkMode}},{{json .Config.User}},{{json (index .Config.Labels "rtk.test.deployment")}}]`
	raw, err := exec.CommandContext(ctx, c.docker, "inspect", "--format", format, c.container).Output()
	var actual []any
	if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 9 || actual[0] != c.container || actual[1] != isolatedAccountNativeConfig || actual[2] != c.image || actual[3] != true || actual[5] != c.owner || actual[6] != c.network || actual[7] != "10001:10001" || actual[8] != c.deploymentUID {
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
		c.startedAt = started
		c.imageID = deploymentplan.String(actual[1])
	}
	return nil
}

func (c *isolatedAccountRuntime) nativeReady(ctx context.Context, deployment deploymentplan.Object) error {
	bad := errors.New("isolated Account native readiness unavailable")
	if c.target == "" || c.inspect(ctx) != nil {
		return bad
	}
	container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(deployment)["containers"])[0])
	probe := deploymentplan.Map(container["readinessProbe"])
	probePath := "/v1/health" // The selected native Account image has no /readyz.
	if len(probe) > 0 {
		get := deploymentplan.Map(probe["httpGet"])
		if len(get) == 0 || get["host"] != nil || get["httpHeaders"] != nil || get["scheme"] != nil && get["scheme"] != "HTTP" {
			return bad
		}
		port := get["port"]
		if port != "http" && port != float64(8080) {
			return bad
		}
		probePath = deploymentplan.String(get["path"])
		if !strings.HasPrefix(probePath, "/") || strings.HasPrefix(probePath, "//") || strings.ContainsAny(probePath, "?#\r\n") {
			return bad
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	client := http.Client{Timeout: 2 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+c.target+probePath, nil)
	if err != nil {
		return bad
	}
	response, err := client.Do(request)
	if err != nil {
		return bad
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil || len(body) > 4096 || response.StatusCode != http.StatusOK {
		return bad
	}
	if len(probe) == 0 {
		var health struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(body, &health) != nil || health.Status != "ok" {
			return bad
		}
	}
	return c.inspect(ctx)
}

func (c *isolatedAccountRuntime) observe(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	deployment, objects, digest, err := c.load()
	if err != nil {
		return err
	}
	if c.original != "" && c.original != digest {
		return errors.New("isolated Account original owner or configuration changed")
	}
	if c.container == "" {
		if err := c.start(ctx, deployment, objects, digest); err != nil {
			return err
		}
	}
	ready := false
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); {
		if c.nativeReady(ctx, deployment) == nil {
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
		c.retainPrivateLogs()
		return errors.New("isolated Account native process did not become ready")
	}
	return c.recordObservation(ctx, deployment)
}

// endpoint verifies the original inventory and current native process; opening
// a tunnel never launches or replays a container or HTTP operation.
func (c *isolatedAccountRuntime) endpoint(ctx context.Context, namespace, resource string, remotePort int) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if namespace != c.namespace() || resource != "deployment/account-manager" || remotePort != 8080 || c.listener == nil {
		return "", errors.New("isolated Account tunnel scope rejected")
	}
	deployment, _, digest, err := c.load()
	if err != nil || digest != c.original {
		return "", errors.New("isolated Account tunnel original owner changed")
	}
	if err := c.nativeReady(ctx, deployment); err != nil {
		return "", err
	}
	return c.endpointURL, nil
}

func (c *isolatedAccountRuntime) recordObservation(ctx context.Context, original deploymentplan.Object) error {
	bad := errors.New("isolated Account observation owner changed")
	if c.container == "" || c.imageID != isolatedAccountNativeConfig || c.startedAt == "" || c.nativeReady(ctx, original) != nil {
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
	if c.replicaUID == "" {
		for _, name := range []string{"ReplicaSet_" + c.namespace() + "_account-manager-isolated.json", "Pod_" + c.namespace() + "_account-manager-isolated-0.json"} {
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
		if readExecutionJSON(filepath.Join(c.objects, "ReplicaSet_"+c.namespace()+"_account-manager-isolated.json"), &rs) != nil || readExecutionJSON(filepath.Join(c.objects, "Pod_"+c.namespace()+"_account-manager-isolated-0.json"), &pod) != nil || deploymentplan.Map(rs["metadata"])["uid"] != c.replicaUID || deploymentplan.Map(pod["metadata"])["uid"] != c.podUID {
			return bad
		}
		owner := deploymentplan.Map(current["metadata"])["uid"]
		if !isolatedAccountControllerOwner(rs, "Deployment", "account-manager", owner) || !isolatedAccountControllerOwner(pod, "ReplicaSet", "account-manager-isolated", c.replicaUID) || deploymentplan.Digest(pod["spec"]) != deploymentplan.Digest(environmentPKIPod(current)) {
			return bad
		}
	}
	meta := deploymentplan.Map(current["metadata"])
	uid := deploymentplan.String(meta["uid"])
	status, err := isolatedFoundationControllerStatus(current, uid, true)
	if err != nil {
		return err
	}
	podSpec := deploymentplan.Clone(environmentPKIPod(current))
	container := deploymentplan.Map(certIssuerObjectList(podSpec["containers"])[0])
	labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(current["spec"])["template"])["metadata"])["labels"]))
	rs := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": "account-manager-isolated", "namespace": c.namespace(), "uid": c.replicaUID, "resourceVersion": "isolated-native-process", "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "name": "account-manager", "uid": uid, "controller": true}}}}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "account-manager-isolated-0", "namespace": c.namespace(), "uid": c.podUID, "resourceVersion": "isolated-native-process", "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": "account-manager-isolated", "uid": c.replicaUID, "controller": true}}}, "spec": podSpec, "status": deploymentplan.Object{"phase": "Running", "conditions": []any{deploymentplan.Object{"type": "Ready", "status": "True"}}, "containerStatuses": []any{deploymentplan.Object{"name": container["name"], "image": c.image, "imageID": c.imageID, "containerID": "docker://" + c.container, "ready": true, "started": true, "state": deploymentplan.Object{"running": deploymentplan.Object{"startedAt": c.startedAt}}}}}}
	current["status"] = status
	for _, object := range []deploymentplan.Object{rs, pod, current} {
		m := deploymentplan.Map(object["metadata"])
		if err := c.writeObject(filepath.Join(c.objects, deploymentplan.String(object["kind"])+"_"+c.namespace()+"_"+deploymentplan.String(m["name"])+".json"), object); err != nil {
			return err
		}
	}
	return nil
}

func isolatedAccountControllerOwner(object deploymentplan.Object, kind, name string, uid any) bool {
	refs := certIssuerObjectList(deploymentplan.Map(object["metadata"])["ownerReferences"])
	if len(refs) != 1 {
		return false
	}
	ref := deploymentplan.Map(refs[0])
	return ref["kind"] == kind && ref["name"] == name && ref["uid"] == uid && ref["controller"] == true
}

func (c *isolatedAccountRuntime) writeObject(target string, object deploymentplan.Object) error {
	raw, err := json.Marshal(object)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(c.objects, ".account-observation-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(raw)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), target)
}
func (c *isolatedAccountRuntime) retainPrivateLogs() {
	if c.container == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	file, err := os.OpenFile(filepath.Join(c.root, "account-native.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	cmd := exec.CommandContext(ctx, c.docker, "logs", c.container)
	cmd.Stdout = file
	cmd.Stderr = file
	_ = cmd.Run()
}

// The caller holds c.mu and stops the original application containers first.
// Keep each exact holder CID until its owned Pod memory volumes are released.
func (c *isolatedAccountRuntime) stopVolumeHolders(ctx context.Context) error {
	for holder, volume := range c.volumeHolders {
		raw, err := exec.CommandContext(ctx, c.docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.emptydir"}}|{{.Config.Image}}|{{.HostConfig.NetworkMode}}`, holder).Output()
		if err != nil || strings.TrimSpace(string(raw)) != c.owner+"|"+volume+"|"+c.image+"|none" {
			return errors.New("original owned emptyDir lifetime holder unavailable")
		}
		if exec.CommandContext(ctx, c.docker, "rm", "--force", holder).Run() != nil {
			return errors.New("original owned emptyDir lifetime holder stop unverified")
		}
		delete(c.volumeHolders, holder)
	}
	return nil
}

func (c *isolatedAccountRuntime) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nativeCancel != nil {
		c.nativeCancel()
	}
	if c.listener != nil {
		_ = c.listener.Close()
		c.listener = nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	container := c.container
	if container == "" {
		container = c.pendingName
	}
	if container != "" {
		raw, err := exec.CommandContext(ctx, c.docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.deployment"}}`, container).Output()
		if err == nil && strings.TrimSpace(string(raw)) == c.owner+"|"+c.deploymentUID {
			_ = exec.CommandContext(ctx, c.docker, "rm", "--force", "--volumes", container).Run()
		}
	}
	c.stopTokenProjections()
	_ = c.stopVolumeHolders(ctx)
	for _, volume := range c.volumes {
		raw, err := exec.CommandContext(ctx, c.docker, "volume", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, volume).Output()
		if err == nil && strings.TrimSpace(string(raw)) == c.owner {
			_ = exec.CommandContext(ctx, c.docker, "volume", "rm", volume).Run()
		}
	}
}

func TestIsolatedAccountRuntimeRejectsMissingProcessAndForeignConfiguration(t *testing.T) {
	for _, change := range []string{"missing-deployment", "foreign-namespace", "foreign-stack", "wrong-image", "missing-secret", "missing-process", "stale-process-evidence"} {
		t.Run(change, func(t *testing.T) {
			root, objects := t.TempDir(), t.TempDir()
			for _, dir := range []string{root, objects} {
				if err := os.Chmod(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			c := &isolatedAccountRuntime{root: root, objects: objects, stack: "video-cloud-dev", image: isolatedAccountNativeImage}
			deployment := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": "account-manager", "namespace": c.namespace(), "uid": "original-owner", "labels": deploymentplan.Object{"rtk.realtek.com/stack": c.stack}}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "app", "image": c.image, "envFrom": []any{deploymentplan.Object{"secretRef": deploymentplan.Object{"name": "account-manager-runtime"}}}}}}}}}
			secret := deploymentplan.Object{"kind": "Secret", "metadata": deploymentplan.Object{"name": "account-manager-runtime", "namespace": c.namespace(), "uid": "original-secret"}, "stringData": deploymentplan.Object{"CANARY": "synthetic"}}
			switch change {
			case "foreign-namespace":
				deploymentplan.Map(deployment["metadata"])["namespace"] = "foreign"
			case "foreign-stack":
				deploymentplan.Map(deploymentplan.Map(deployment["metadata"])["labels"])["rtk.realtek.com/stack"] = "foreign"
			case "wrong-image":
				deploymentplan.Map(certIssuerObjectList(environmentPKIPod(deployment)["containers"])[0])["image"] = "foreign@sha256:" + strings.Repeat("a", 64)
			}
			if change != "missing-deployment" {
				if err := c.writeObject(filepath.Join(objects, "Deployment_"+c.namespace()+"_account-manager.json"), deployment); err != nil {
					t.Fatal(err)
				}
			}
			if change != "missing-secret" {
				if err := c.writeObject(filepath.Join(objects, "Secret_"+c.namespace()+"_account-manager-runtime.json"), secret); err != nil {
					t.Fatal(err)
				}
			}
			actual, _, _, err := c.load()
			if change == "missing-process" || change == "stale-process-evidence" {
				if err != nil {
					t.Fatal(err)
				}
				if change == "stale-process-evidence" {
					c.container, c.imageID, c.startedAt = strings.Repeat("b", 64), isolatedAccountNativeConfig, time.Now().UTC().Format(time.RFC3339Nano)
				}
				if c.nativeReady(t.Context(), actual) == nil {
					t.Fatal("unavailable native process accepted")
				}
				if c.recordObservation(t.Context(), actual) == nil {
					t.Fatal("unavailable process produced readiness")
				}
			} else if err == nil {
				t.Fatal("foreign or incomplete configuration accepted")
			}
			if _, err := os.Lstat(filepath.Join(objects, "Pod_"+c.namespace()+"_account-manager-isolated-0.json")); !os.IsNotExist(err) {
				t.Fatal("rejected input produced synthetic readiness")
			}
		})
	}
}

func TestIsolatedAccountRuntimeEnvironmentPreservesExplicitOverrides(t *testing.T) {
	ns := "video-cloud-dev-account-manager"
	objects := map[string]deploymentplan.Object{"Secret/" + ns + "/runtime": {"kind": "Secret", "stringData": deploymentplan.Object{"JWT_SIGNER_PROVIDER": "hs256", "KEEP": "synthetic"}}}
	container := deploymentplan.Object{"envFrom": []any{deploymentplan.Object{"secretRef": deploymentplan.Object{"name": "runtime"}}}, "env": []any{deploymentplan.Object{"name": "JWT_SIGNER_PROVIDER", "value": "pem"}, deploymentplan.Object{"name": "EMPTY", "value": ""}}}
	values, err := isolatedRenderedContainerEnvironment(container, ns, objects)
	if err != nil || values["JWT_SIGNER_PROVIDER"] != "pem" || values["KEEP"] != "synthetic" || values["EMPTY"] != "" {
		t.Fatal("rendered Kubernetes env precedence was lost", err)
	}
	container["env"] = append(certIssuerObjectList(container["env"]), deploymentplan.Object{"name": "JWT_SIGNER_PROVIDER", "value": "foreign"})
	if _, err := isolatedRenderedContainerEnvironment(container, ns, objects); err == nil {
		t.Fatal("ambiguous repeated explicit environment accepted")
	}
}

// This small opt-in native check uses only the already selected Account image
// and a uniquely labelled Docker volume. It creates no application database or
// deployment readiness and never reads an environment store.
func TestIsolatedAccountRuntimeProjectsNativeReadOnlySecret(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_ACCOUNT_PROJECTION") != "1" {
		t.Skip("explicit isolated native Account Secret projection required")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-account-projection-test-" + hex.EncodeToString(nonce[:])
	c := &isolatedAccountRuntime{docker: docker, root: root, owner: owner, stack: "video-cloud-dev", image: isolatedAccountNativeImage}
	t.Cleanup(c.close)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	secret := deploymentplan.Object{"kind": "Secret", "stringData": deploymentplan.Object{"access.key": "synthetic-private-key\n"}}
	inventory := map[string]deploymentplan.Object{"Secret/" + c.namespace() + "/account-manager-jwt": secret}
	volume, err := c.projectVolume(ctx, c.namespace(), deploymentplan.Object{"name": "account-jwt", "secret": deploymentplan.Object{"secretName": "account-manager-jwt", "defaultMode": float64(0400)}}, inventory, 10001)
	if err != nil {
		t.Fatal(err)
	}
	// Print only fixed permission/identity fields and the fixed synthetic value.
	script := `test "$(id -u)" = 10001 && test "$(stat -c '%u:%g:%a' /run/account-jwt/access.key)" = '0:10001:440' && test "$(cat /run/account-jwt/access.key)" = synthetic-private-key && if printf unexpected >> /run/account-jwt/access.key 2>/dev/null; then exit 17; fi`
	args := []string{"run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", "none", "--user", "10001:10001", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--mount", "type=volume,src=" + volume + ",dst=/run/account-jwt,readonly", "--entrypoint", "/bin/sh", c.image, "-ec", script}
	if exec.CommandContext(ctx, docker, args...).Run() != nil {
		t.Fatal("native Secret file content, fsGroup permissions or read-only access differed")
	}
}

func TestIsolatedAccountRuntimeRejectsForeignNativeNetwork(t *testing.T) {
	root := t.TempDir()
	docker := filepath.Join(root, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\n[ \"$1\" = network ] && [ \"$2\" = inspect ] || exit 19\nprintf '%s\\n' 'foreign-owner|true'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := &isolatedAccountRuntime{docker: docker, network: strings.Repeat("a", 64), owner: "original-synthetic-owner"}
	err := c.start(t.Context(), nil, nil, "original")
	if err == nil || !strings.HasSuffix(err.Error(), "network-owner") || c.container != "" || len(c.volumes) != 0 {
		t.Fatal("foreign native network reached execution")
	}
}

func TestIsolatedAccountRuntimeAcceptsMaintainedInitialPod(t *testing.T) {
	cfg, store, release, snapshot := runtimeDependencyFixture(t, "dev")
	selected := release.Images["LKE_ACCOUNT_MANAGER_IMAGE"]
	selected.Reference = isolatedAccountNativeImage
	release.Images["LKE_ACCOUNT_MANAGER_IMAGE"] = selected
	selected = release.Images["LKE_VIDEO_CLOUD_IMAGE"]
	selected.Reference = isolatedPKINativeImage
	release.Images["LKE_VIDEO_CLOUD_IMAGE"] = selected
	var definitions []deploymentplan.Definition
	err := withEnvironmentRenderInputs(cfg, store, release, snapshot, func(map[string]string) error {
		var err error
		definitions, err = renderEnvironmentCreateAccountFoundation(cfg, release, snapshot.Operator)
		if err != nil {
			return err
		}
		listeners, err := renderEnvironmentCreateInitialPKIListeners(cfg, release, "11111111-1111-4111-8111-111111111111", snapshot.Operator)
		if err != nil {
			return err
		}
		definitions = append(definitions, listeners...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	backend, _, _ := unifiedSessionNativeBackend(t, store, nil, nil)
	seen := 0
	for _, definition := range definitions {
		if definition.Object["kind"] != "Deployment" {
			continue
		}
		actual, err := backend.Write(t.Context(), "create", definition.Object, false)
		if err != nil {
			t.Fatal(err)
		}
		name := deploymentplan.String(deploymentplan.Map(actual["metadata"])["name"])
		pod := environmentPKIPod(actual)
		if pod["dnsPolicy"] != "ClusterFirst" {
			t.Fatal("actual native Kubernetes default missing")
		}
		if err := validateIsolatedInitialRuntimePod(pod, name); err != nil {
			t.Fatal(name, err)
		}
		seen++
	}
	if seen != 3 {
		t.Fatal("maintained initial native listener set changed", seen)
	}
}
