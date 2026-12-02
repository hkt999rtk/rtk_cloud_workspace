package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This is an external VM API model, not a shell interpreter or proof that native
// HAProxy, Coturn, systemd, or a registrar ran. Only byte-exact maintained install
// payloads and the finite absence/readback/activation protocol are modeled.
// Original journals, receipts, identity files, and ACKs are read, never created.
type isolatedDataPlaneSSH struct {
	mu                                      sync.Mutex
	cfg                                     deploymentConfig
	store                                   secretStore
	plan                                    environmentCreatePlan
	planSHA, objects, statePath, capability string
	server                                  *httptest.Server
}
type isolatedDataPlaneSSHRequest struct {
	Args   []string `json:"args"`
	Script string   `json:"script"`
}
type isolatedDataPlaneSSHResponse struct {
	Stdout string `json:"stdout"`
	Error  bool   `json:"error"`
}
type isolatedDataPlaneFile struct {
	Data []byte `json:"data"`
	Mode uint32 `json:"mode"`
}
type isolatedDataPlaneHost struct {
	Receipt    environmentCreateProviderReceipt `json:"receipt"`
	HostPublic string                           `json:"host_public"`
	Files      map[string]isolatedDataPlaneFile `json:"files"`
	Services   map[string]bool                  `json:"simulated_services"`
	Activated  bool                             `json:"simulated_registration"`
}
type isolatedDataPlaneRemote struct {
	Schema, Environment, Stack, PlanSHA256 string
	Hosts                                  map[string]isolatedDataPlaneHost
}

// Install before create, using its original reviewed plan/SHA and the same empty
// fake API directory. The caller adds the returned env and loopback port to its
// sandbox; its existing PATH must put bin ahead of the real SSH executable.
func installIsolatedDataPlaneSSH(t *testing.T, cfg deploymentConfig, store secretStore, plan environmentCreatePlan, planSHA, objects, bin string) (map[string]string, int) {
	t.Helper()
	if cfg.Environment != "dev" || store.Environment != cfg.Environment || plan.Environment != cfg.Environment || plan.Stack != cfg.Values["CLOUD_STACK_NAME"] || plan.Provider.Environment != cfg.Environment || plan.Provider.Stack != plan.Stack || !environmentPreflightDigest.MatchString(planSHA) || !isolatedScriptTempPath(store.Root) || !isolatedScriptTempPath(objects) || !isolatedScriptTempPath(bin) {
		t.Fatal("exact isolated original create scope is required for SSH transport")
	}
	for _, dir := range []string{objects, bin} {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 {
			t.Fatal("private isolated SSH input directory required")
		}
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	c := &isolatedDataPlaneSSH{cfg: cfg, store: store, plan: plan, planSHA: planSHA, objects: objects, statePath: filepath.Join(root, "remote.json"), capability: hex.EncodeToString(nonce[:])}
	if err := c.save(isolatedDataPlaneRemote{Schema: "rtk.test.external-vm/v1", Environment: cfg.Environment, Stack: plan.Stack, PlanSHA256: planSHA, Hosts: map[string]isolatedDataPlaneHost{}}); err != nil {
		t.Fatal(err)
	}
	c.server = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.server.Close)
	const shim = `#!/usr/bin/env python3
import base64,json,os,sys,urllib.request,urllib.error,urllib.parse
try:
 endpoint=os.environ['RTK_TEST_DATAPLANE_SSH_ENDPOINT']
 parsed=urllib.parse.urlsplit(endpoint)
 if parsed.scheme!='http' or parsed.hostname!='127.0.0.1' or parsed.path!='/ssh' or parsed.query or parsed.fragment:sys.exit(71)
 raw=sys.stdin.buffer.read((192<<20)+1)
 if len(raw)>192<<20:sys.exit(72)
 body=json.dumps({'args':sys.argv[1:],'script':raw.decode()}).encode()
 request=urllib.request.Request(endpoint,data=body,headers={'Authorization':'Bearer '+os.environ['RTK_TEST_DATAPLANE_SSH_CAPABILITY'],'Content-Type':'application/json'})
 with urllib.request.urlopen(request,timeout=60) as response:result=json.load(response)
 if result.get('error'):sys.exit(73)
 sys.stdout.write(result['stdout'])
except Exception:
 sys.stderr.write('isolated SSH protocol rejected\n')
 sys.exit(74)
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	t.Log("external VM boundary: synthetic files/services only; native HAProxy/Coturn/registrar execution is not claimed")
	return map[string]string{"RTK_TEST_DATAPLANE_SSH_ENDPOINT": c.server.URL + "/ssh", "RTK_TEST_DATAPLANE_SSH_CAPABILITY": c.capability}, c.server.Listener.Addr().(*net.TCPAddr).Port
}
func (c *isolatedDataPlaneSSH) save(state isolatedDataPlaneRemote) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(c.statePath), ".remote-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(raw); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), c.statePath)
}
func (c *isolatedDataPlaneSSH) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/ssh" || !hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("Bearer "+c.capability)) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var request isolatedDataPlaneSSHRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, (192<<20)+1))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || len(request.Script) > 192<<20 || len(request.Args) > 32 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	output, err := c.run(request)
	response := isolatedDataPlaneSSHResponse{Stdout: output, Error: err != nil}
	if err != nil {
		response.Stdout = ""
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}
func isolatedDataPlaneEntry(j environmentCreateJournal, key string) (*environmentCreateJournalEntry, error) {
	var found *environmentCreateJournalEntry
	for i := range j.Entries {
		if j.Entries[i].Key == key {
			if found != nil {
				return nil, errors.New("duplicate original stage")
			}
			found = &j.Entries[i]
		}
	}
	return found, nil
}
func (c *isolatedDataPlaneSSH) authenticate(request isolatedDataPlaneSSHRequest) (environmentCreateJournal, environmentCreateProviderResource, map[string]environmentCreateProviderReceipt, string, error) {
	bad := errors.New("original scoped SSH identity unavailable")
	paths, err := filepath.Glob(filepath.Join(c.store.Root, "deployment/create/executions", c.planSHA, "execution-*/journal.json"))
	var j environmentCreateJournal
	if err != nil || len(paths) != 1 {
		return j, environmentCreateProviderResource{}, nil, "", bad
	}
	raw, err := readBoundedDerivedArtifact(paths[0])
	if err != nil || json.Unmarshal(raw, &j) != nil || j.Environment != c.cfg.Environment || j.Stack != c.plan.Stack || j.PlanSHA256 != c.planSHA || j.OwnerToken == "" || j.AdmittedAt.IsZero() {
		return j, environmentCreateProviderResource{}, nil, "", bad
	}
	receipts := map[string]environmentCreateProviderReceipt{}
	var selected environmentCreateProviderResource
	for _, resource := range c.plan.Provider.Resources {
		entry, err := isolatedDataPlaneEntry(j, resource.Key)
		var receipt environmentCreateProviderReceipt
		if err != nil || entry == nil || entry.Phase != "provider" || entry.State != "completed" || json.Unmarshal(entry.Receipt, &receipt) != nil || receipt.Key != resource.Key || receipt.Kind != resource.Kind || receipt.Name != resource.Name || receipt.Region != resource.Region || receipt.NativeID == "" {
			return j, selected, nil, "", bad
		}
		receipts[resource.Key] = receipt
		if resource.Kind == "instance" && len(request.Args) >= 3 && request.Args[len(request.Args)-3] == "root@"+receipt.PublicIP {
			if selected.Key != "" {
				return j, selected, nil, "", bad
			}
			selected = resource
		}
	}
	if selected.Key == "" || !strings.HasPrefix(selected.Name, c.plan.Stack+"-") {
		return j, selected, nil, "", bad
	}
	materialSHA := j.ProviderMaterialPlanSHA256
	if materialSHA == "" {
		materialSHA = j.PlanSHA256
	}
	// Reconstruct read-only material and authenticate it against the original
	// allocation intent, so changing both private/public files cannot replace it.
	material, err := readOpenBaoFirstProviderMaterial(c.store, materialSHA, selected)
	entry, _ := isolatedDataPlaneEntry(j, selected.Key)
	intent, _ := json.Marshal(struct {
		Resource       environmentCreateProviderResource `json:"resource"`
		MaterialSHA256 string                            `json:"material_sha256"`
	}{selected, deploymentplan.Digest(material)})
	sha, hashErr := environmentCreatePlanSHA256(intent)
	if err != nil || hashErr != nil || entry.IntentSHA256 != sha {
		return j, selected, nil, "", bad
	}
	private, err := environmentCreateSSHIdentity(c.store, c.plan.Provider)
	if err != nil {
		return j, selected, nil, "", bad
	}
	receipt := receipts[selected.Key]
	known := filepath.Join(c.store.Root, "deployment/create/material", materialSHA, "host-identity", selected.Key, "known_hosts")
	expected := []string{"-T", "-i", private, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + known, "-o", "GlobalKnownHostsFile=/dev/null", "-o", "ControlMaster=no", "-o", "LogLevel=ERROR", "--", "root@" + receipt.PublicIP, "bash", "-s"}
	pin, err := readBoundedEnvironmentFile(known, true)
	if err != nil || !bytes.Equal(pin, []byte(receipt.PublicIP+" "+material["host_public_key"]+"\n")) || deploymentplan.Digest(expected) != deploymentplan.Digest(request.Args) {
		return j, selected, nil, "", bad
	}
	return j, selected, receipts, material["host_public_key"], nil
}
func (c *isolatedDataPlaneSSH) nodeUpstreams(receipts map[string]environmentCreateProviderReceipt) ([]lkeEdgeHAProxyUpstream, error) {
	paths, err := filepath.Glob(filepath.Join(c.objects, "Node__*.json"))
	if err != nil || len(paths) == 0 {
		return nil, errors.New("original synthetic nodes unavailable")
	}
	var nodes []deploymentplan.Object
	for _, path := range paths {
		raw, err := readBoundedEnvironmentFile(path, true)
		var node deploymentplan.Object
		if err != nil || json.Unmarshal(raw, &node) != nil || deploymentplan.Map(deploymentplan.Map(node["metadata"])["annotations"])["rtk.test/provider-cluster-id"] != receipts["lke"].NativeID {
			return nil, errors.New("Node is outside original cluster")
		}
		nodes = append(nodes, node)
	}
	return environmentCreateDataPlaneUpstreams(environmentCreateProviderValues(c.cfg), mustProviderRecoveryJSON(deploymentplan.Object{"items": nodes}))
}
func isolatedDataPlaneHereDoc(script, path, tag string) ([]byte, error) {
	marker := "cat >" + path + " <<'" + tag + "'\n"
	if path == "" {
		marker = "cat <<'" + tag + "'\n"
	}
	if strings.Count(script, marker) != 1 {
		return nil, errors.New("formal file boundary changed")
	}
	_, body, _ := strings.Cut(script, marker)
	value, _, ok := strings.Cut(body, "\n"+tag+"\n")
	if !ok {
		return nil, errors.New("formal file terminator changed")
	}
	return []byte(value + "\n"), nil
}
func (c *isolatedDataPlaneSSH) install(resource environmentCreateProviderResource, receipt environmentCreateProviderReceipt, receipts map[string]environmentCreateProviderReceipt) (string, map[string]isolatedDataPlaneFile, error) {
	files := map[string]isolatedDataPlaneFile{}
	if resource.Key == "edge" {
		upstreams, err := c.nodeUpstreams(receipts)
		if err != nil {
			return "", nil, err
		}
		maxconn, err := positiveIntValue("EDGE_MAX_CONNECTIONS", environmentCreateProviderValues(c.cfg)["EDGE_MAX_CONNECTIONS"])
		if err != nil {
			return "", nil, err
		}
		plan := lkeEdgeHAProxyPlan{Mode: "external-haproxy", EdgeVMs: []lkeEdgeHAProxyVM{{ID: mustCreateProviderID(receipt.NativeID), Label: receipt.Name, PublicIP: receipt.PublicIP, PrivateIP: receipt.PrivateIP, Region: receipt.Region}}, Upstreams: upstreams, HTTPSNodePort: 30443, MQTTSNodePort: 31883, MaxConn: maxconn, ProxyProtocol: false}
		script := renderLKEEdgeHAProxyInstallScript(plan, renderLKEEdgeHAProxyConfig(plan)) + "\nsystemctl is-active haproxy >/dev/null\nss -lnt | grep -E '[:.]443[[:space:]]' >/dev/null\nss -lnt | grep -E '[:.]8883[[:space:]]' >/dev/null\n"
		for path, tag := range map[string]string{"/etc/haproxy/haproxy.cfg": "HAPROXY", "/etc/sysctl.d/99-rtk-cloud-edge.conf": "SYSCTL", "/etc/systemd/system/haproxy.service.d/10-rtk-cloud-edge.conf": "SYSTEMD"} {
			raw, err := isolatedDataPlaneHereDoc(script, path, tag)
			if err != nil {
				return "", nil, err
			}
			files[path] = isolatedDataPlaneFile{raw, 0644}
		}
		return script, files, nil
	}
	index, err := strconv.Atoi(strings.TrimPrefix(resource.Key, "turn-"))
	if err != nil || index < 1 || index > 5 {
		return "", nil, errors.New("original TURN index invalid")
	}
	values := appendMap(environmentCreateProviderValues(c.cfg), map[string]string{"LKE_COTURN_VM_NAME": fmt.Sprintf("turn%02d", index), "LKE_COTURN_VM_INDEX": strconv.Itoa(index), "LKE_COTURN_VM_REGION": receipt.Region})
	shared, e1 := c.store.readRuntime("turn-shared")
	registry, e2 := c.store.readRuntime("turn-registry-node-auth")
	cliPath, e3 := c.store.safePath(filepath.Join("deployment/turn", values["LKE_COTURN_VM_NAME"], "cli-password"))
	cliRaw, e4 := readBoundedEnvironmentFile(cliPath, true)
	image := c.plan.Provider.TurnRegistrarImage
	if image == "" {
		image = c.plan.Release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference
	}
	binaryPath, e5 := c.store.safePath(filepath.Join("deployment/create/artifacts", environmentPreflightBytesSHA256([]byte(image)), "turnregistrar"))
	binary, e6 := readBoundedEnvironmentInputLimit(binaryPath, true, false, 128<<20)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || e6 != nil || shared == "" || registry == "" || !immutableEnvironmentImage.MatchString(image) || c.plan.Provider.TurnRegistrarSHA256 == "" || environmentPreflightBytesSHA256(binary) != c.plan.Provider.TurnRegistrarSHA256 {
		return "", nil, errors.New("original TURN runtime or qualified binary unavailable")
	}
	cli := strings.TrimSpace(string(cliRaw))
	if cli == "" {
		return "", nil, errors.New("original TURN CLI credential unavailable")
	}
	var install, registryEnv string
	environmentRenderMutex.Lock()
	clear := map[string]string{}
	for _, setting := range os.Environ() {
		key, _, _ := strings.Cut(setting, "=")
		if strings.HasPrefix(key, "LKE_") {
			clear[key] = ""
		}
	}
	restore := installAllCredentialEnvironment(appendMap(clear, values))
	install = renderLKECoturnInstallScript(values)
	registryEnv = fmt.Sprintf("VIDEO_CLOUD_ENV=%s\nVIDEO_CLOUD_TURN_REGISTRY_ADDR=%s\nVIDEO_CLOUD_TURN_REGISTRY_NODE_AUTH_KEY=%s\nVIDEO_CLOUD_TURN_NODE_ID=%s\nVIDEO_CLOUD_TURN_NODE_REGION=%s\nVIDEO_CLOUD_TURN_NODE_ZONE=%s\nVIDEO_CLOUD_TURN_NODE_PUBLIC_HOST=%s\nVIDEO_CLOUD_TURN_NODE_UDP_PORT=3478\nVIDEO_CLOUD_TURN_NODE_TCP_PORT=3478\nVIDEO_CLOUD_TURN_NODE_TLS_PORT=0\nVIDEO_CLOUD_TURN_NODE_MAX_SESSIONS=%s\nVIDEO_CLOUD_TURN_NODE_WEIGHT=%s\nVIDEO_CLOUD_TURN_NODE_SECRET_VERSION=%s\nVIDEO_CLOUD_TURN_NODE_HEARTBEAT_INTERVAL=%s\n", c.cfg.Environment, lkeTurnRegistryPublicURL(values), registry, lkeCoturnVMName(values), receipt.Region, firstNonEmpty(values["LKE_COTURN_VM_ZONE"], receipt.Region), lkeCoturnDomain(values), firstNonEmpty(values["LKE_COTURN_MAX_SESSIONS"], "6000"), firstNonEmpty(values["LKE_COTURN_NODE_WEIGHT"], "100"), firstNonEmpty(values["LKE_COTURN_SECRET_VERSION"], "1"), firstNonEmpty(values["LKE_COTURN_HEARTBEAT_INTERVAL"], "10s"))
	restore()
	environmentRenderMutex.Unlock()
	install = strings.ReplaceAll(install, "'VIDEO_CLOUD_ENV=staging'", shellQuote("VIDEO_CLOUD_ENV="+c.cfg.Environment))
	position := strings.Index(install, "systemctl enable video-cloud-turnregistrar\n")
	if position < 0 {
		return "", nil, errors.New("formal TURN activation boundary changed")
	}
	install = install[:position] + "systemctl enable video-cloud-turnregistrar\n"
	transfer := "set -eu\nbase64 -d >/tmp/video-cloud-turnregistrar <<'RTK_REGISTRAR_BINARY'\n" + base64.StdEncoding.EncodeToString(binary) + "\nRTK_REGISTRAR_BINARY\nchmod 0755 /tmp/video-cloud-turnregistrar\n"
	script := transfer + "export VIDEO_CLOUD_COTURN_SHARED_SECRET=" + shellQuote(shared) + "\nexport VIDEO_CLOUD_TURN_REGISTRY_NODE_AUTH_KEY=" + shellQuote(registry) + "\nexport COTURN_CLI_PASSWORD=" + shellQuote(cli) + "\n" + install
	tail, err := isolatedDataPlaneHereDoc(script, "", "COTURN_TAIL")
	if err != nil {
		return "", nil, err
	}
	unit, err := isolatedDataPlaneHereDoc(script, "/etc/systemd/system/video-cloud-turnregistrar.service", "TURNREGISTRAR_UNIT")
	if err != nil {
		return "", nil, err
	}
	files["/etc/turnserver.conf"] = isolatedDataPlaneFile{[]byte("use-auth-secret\nstatic-auth-secret=" + shared + "\n" + string(tail) + "cli-password=" + cli + "\nlog-file=stdout\n"), 0640}
	files["/etc/video-cloud-coturn-cli.env"] = isolatedDataPlaneFile{[]byte("COTURN_CLI_PASSWORD=" + cli + "\n"), 0600}
	files["/etc/video-cloud-turnregistrar.env"] = isolatedDataPlaneFile{[]byte(registryEnv), 0600}
	files["/etc/systemd/system/video-cloud-turnregistrar.service"] = isolatedDataPlaneFile{unit, 0644}
	files["/opt/video_cloud/bin/turnregistrar"] = isolatedDataPlaneFile{binary, 0755}
	return script, files, nil
}

const isolatedDataPlaneActivate = "set -eu\nsystemctl enable --now video-cloud-turnregistrar\nfor attempt in $(seq 1 20); do\n  systemctl is-active coturn >/dev/null\n  systemctl is-active video-cloud-turnregistrar >/dev/null\n  if journalctl -u video-cloud-turnregistrar --since '2 minutes ago' --no-pager | grep -q 'turn registry register succeeded'; then exit 0; fi\n  sleep 3\ndone\nexit 1\n"

func (c *isolatedDataPlaneSSH) run(request isolatedDataPlaneSSHRequest) (string, error) {
	j, resource, receipts, public, err := c.authenticate(request)
	if err != nil {
		return "", err
	}
	var state isolatedDataPlaneRemote
	raw, err := readBoundedEnvironmentInputLimit(c.statePath, true, false, 192<<20)
	if err != nil || json.Unmarshal(raw, &state) != nil || state.Schema != "rtk.test.external-vm/v1" || state.Environment != c.cfg.Environment || state.Stack != c.plan.Stack || state.PlanSHA256 != c.planSHA || state.Hosts == nil {
		return "", errors.New("original external VM model missing or changed")
	}
	receipt := receipts[resource.Key]
	host, exists := state.Hosts[resource.Key]
	configured, err := isolatedDataPlaneEntry(j, "configure-"+resource.Key)
	if err != nil {
		return "", err
	}
	if !exists {
		if configured != nil && configured.State != "pending" {
			return "", errors.New("recorded VM configuration model cannot be regenerated")
		}
		host = isolatedDataPlaneHost{Receipt: receipt, HostPublic: public, Files: map[string]isolatedDataPlaneFile{}, Services: map[string]bool{}}
	}
	if deploymentplan.Digest(host.Receipt) != deploymentplan.Digest(receipt) || host.HostPublic != public || host.Files == nil || host.Services == nil {
		return "", errors.New("original external VM owner changed")
	}
	if configured != nil {
		upstreams, err := c.nodeUpstreams(receipts)
		if err != nil {
			return "", err
		}
		intent, _ := json.Marshal(map[string]any{"resource": resource, "receipt": receipt, "upstreams": upstreams, "release_sha256": deploymentplan.Digest(c.plan.Release)})
		sha, err := environmentCreatePlanSHA256(intent)
		if err != nil || configured.Phase != "routing" || configured.IntentSHA256 != sha {
			return "", errors.New("original data-plane intent changed")
		}
	}
	paths := strings.Fields(createDataPlaneConfigurationFiles(resource))
	absence := "set -eu\n# RTK_DATAPLANE_ABSENCE\nfor path in " + strings.Join(paths, " ") + "; do\n  if test -e \"$path\" || test -L \"$path\"; then printf 'present\\n'; exit 0; fi\ndone\nprintf 'absent\\n'\n"
	if request.Script == absence {
		for _, path := range paths {
			if _, ok := host.Files[path]; ok {
				return "present\n", nil
			}
		}
		return "absent\n", nil
	}
	readback := "set -eu\nsystemctl is-active coturn >/dev/null\nsha256sum " + strings.Join(paths, " ") + "\n"
	service := "coturn"
	if resource.Key == "edge" {
		service = "haproxy"
		readback = "set -eu\nhaproxy -c -f /etc/haproxy/haproxy.cfg >/dev/null\nsystemctl is-active haproxy >/dev/null\nsha256sum " + strings.Join(paths, " ") + "\n"
	}
	if request.Script == readback {
		if !host.Services[service] || len(host.Files) != len(paths) {
			return "", errors.New("external configuration incomplete")
		}
		var out strings.Builder
		for _, path := range paths {
			file, ok := host.Files[path]
			if !ok {
				return "", errors.New("external file missing")
			}
			fmt.Fprintf(&out, "%s  %s\n", environmentPreflightBytesSHA256(file.Data), path)
		}
		return out.String(), nil
	}
	if resource.Key != "edge" && request.Script == "set -eu\nsystemctl is-active coturn >/dev/null\nsystemctl is-active video-cloud-turnregistrar >/dev/null\n" {
		if !host.Services["coturn"] || !host.Services["video-cloud-turnregistrar"] || !host.Activated {
			return "", errors.New("original synthetic registrar is not active")
		}
		return "", nil
	}
	if resource.Key != "edge" && request.Script == isolatedDataPlaneActivate {
		activation, err := isolatedDataPlaneEntry(j, "activate-"+resource.Key)
		if err != nil || activation == nil || activation.Phase != "routing" || activation.State != "pending" || configured == nil || configured.State != "completed" || !host.Services["coturn"] || host.Activated {
			return "", errors.New("activation is outside original stage")
		}
		intent, _ := json.Marshal(map[string]any{"native": receipt, "registry": buildGenericDNSPlan(c.cfg)})
		sha, err := environmentCreatePlanSHA256(intent)
		if err != nil || activation.IntentSHA256 != sha {
			return "", errors.New("original activation intent changed")
		}
		records, err := bindEnvironmentCreateDNS(c.plan.DNS, c.cfg, receipts)
		if err != nil {
			return "", err
		}
		for _, record := range records {
			entry, err := isolatedDataPlaneEntry(j, "dns/"+record.Type+"/"+record.Name)
			if err != nil || entry == nil || entry.State != "completed" || entry.Phase != "routing" || activeTransportJournalDigest(jsonRawObject(entry.Receipt)) != activeTransportJournalDigest(jsonRawObject(mustProviderRecoveryJSON(record))) {
				return "", errors.New("original DNS is not published")
			}
		}
		host.Activated = true
		host.Services["video-cloud-turnregistrar"] = true
	} else {
		if configured == nil || configured.Phase != "routing" || configured.State != "pending" || len(host.Files) != 0 {
			return "", errors.New("install is outside the original empty VM stage")
		}
		expected, files, err := c.install(resource, receipt, receipts)
		if err != nil || !hmac.Equal([]byte(expected), []byte(request.Script)) {
			return "", errors.New("unsupported external VM payload")
		}
		host.Files = files
		host.Services[service] = true
	}
	state.Hosts[resource.Key] = host
	if err := c.save(state); err != nil {
		return "", err
	}
	return "", nil
}

func TestIsolatedDataPlaneSSHUsesExactFormalFilesAndFrozenBinary(t *testing.T) {
	cfg, store, provider, _, _ := createProviderRuntimeFixture(t)
	cfg.Values["NODE_CLASS_LABEL_KEY"], cfg.Values["MQTT_NODE_CLASS"], cfg.Values["EDGE_MAX_CONNECTIONS"] = "rtk.io/node-class", "broker", "400000"
	objects := t.TempDir()
	node := deploymentplan.Object{"apiVersion": "v1", "kind": "Node", "metadata": deploymentplan.Object{"name": "original-broker", "labels": deploymentplan.Object{"rtk.io/node-class": "broker"}, "annotations": deploymentplan.Object{"rtk.test/provider-cluster-id": "101"}}, "status": deploymentplan.Object{"addresses": []any{deploymentplan.Object{"type": "InternalIP", "address": "10.100.1.1"}}}}
	nodePath := filepath.Join(objects, "Node__original-broker.json")
	if err := os.WriteFile(nodePath, mustProviderRecoveryJSON(node), 0600); err != nil {
		t.Fatal(err)
	}
	c := &isolatedDataPlaneSSH{cfg: cfg, store: store, plan: environmentCreatePlan{Environment: "dev", Stack: cfg.Values["CLOUD_STACK_NAME"], Provider: provider}, objects: objects}
	receipts := map[string]environmentCreateProviderReceipt{"lke": {Key: "lke", Kind: "lke", NativeID: "101"}}
	edge := environmentCreateProviderResource{Key: "edge", Kind: "instance", Name: cfg.Values["CLOUD_STACK_NAME"] + "-edge", Region: "us-sea"}
	receipt := environmentCreateProviderReceipt{Key: edge.Key, Kind: edge.Kind, Name: edge.Name, Region: edge.Region, NativeID: "123", PublicIP: "198.51.100.12", PrivateIP: "10.100.2.1"}
	payload, files, err := c.install(edge, receipt, receipts)
	if err != nil || len(files) != 3 || !strings.Contains(string(files["/etc/haproxy/haproxy.cfg"].Data), "original-broker 10.100.1.1:31883 check") || !strings.HasSuffix(payload, "ss -lnt | grep -E '[:.]8883[[:space:]]' >/dev/null\n") {
		t.Fatal("exact formal HAProxy payload unavailable", err)
	}
	deploymentplan.Map(deploymentplan.Map(node["metadata"])["annotations"])["rtk.test/provider-cluster-id"] = "foreign-cluster"
	if err := os.WriteFile(nodePath, mustProviderRecoveryJSON(node), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.install(edge, receipt, receipts); err == nil {
		t.Fatal("foreign cluster upstream was accepted")
	}
	image := "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("a", 64)
	binary := []byte("synthetic-fixture-artifact-only; no native execution claim")
	c.plan.Provider.TurnRegistrarImage, c.plan.Provider.TurnRegistrarSHA256 = image, environmentPreflightBytesSHA256(binary)
	for path, value := range map[string][]byte{"runtime/turn-shared": []byte("synthetic-shared"), "runtime/turn-registry-node-auth": []byte("synthetic-registry"), "deployment/turn/turn01/cli-password": []byte("synthetic-cli"), filepath.Join("deployment/create/artifacts", environmentPreflightBytesSHA256([]byte(image)), "turnregistrar"): binary} {
		if err := store.write(path, value, true); err != nil {
			t.Fatal(err)
		}
	}
	relay := environmentCreateProviderResource{Key: "turn-01", Kind: "instance", Name: cfg.Values["CLOUD_STACK_NAME"] + "-turn01", Region: "us-sea"}
	receipt.Key, receipt.Name = relay.Key, relay.Name
	payload, files, err = c.install(relay, receipt, receipts)
	if err != nil || len(files) != 5 || !bytes.Equal(files["/opt/video_cloud/bin/turnregistrar"].Data, binary) || files["/etc/video-cloud-coturn-cli.env"].Mode != 0600 || !strings.Contains(string(files["/etc/video-cloud-turnregistrar.env"].Data), "VIDEO_CLOUD_ENV=dev\n") || !strings.HasSuffix(payload, "systemctl enable video-cloud-turnregistrar\n") || strings.Contains(payload, "systemctl restart video-cloud-turnregistrar") {
		t.Fatal("exact frozen TURN install unavailable", err)
	}
	if !strings.Contains(string(files["/etc/turnserver.conf"].Data), "static-auth-secret=synthetic-shared\n") || !strings.Contains(string(files["/etc/turnserver.conf"].Data), "cli-password=synthetic-cli\n") {
		t.Fatal("modeled files differ from selected credentials")
	}
	if err := store.write(filepath.Join("deployment/create/artifacts", environmentPreflightBytesSHA256([]byte(image)), "turnregistrar"), []byte("changed"), true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.install(relay, receipt, receipts); err == nil {
		t.Fatal("changed qualified registrar was accepted")
	}
}

func TestIsolatedDataPlaneSSHRejectsRequestsWithoutOriginalOwner(t *testing.T) {
	cfg, store, provider, _, _ := createProviderRuntimeFixture(t)
	plan := environmentCreatePlan{Environment: cfg.Environment, Stack: cfg.Values["CLOUD_STACK_NAME"], Provider: provider}
	objects, bin := t.TempDir(), t.TempDir()
	for _, path := range []string{objects, bin} {
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	env, _ := installIsolatedDataPlaneSSH(t, cfg, store, plan, strings.Repeat("a", 64), objects, bin)
	body := mustProviderRecoveryJSON(isolatedDataPlaneSSHRequest{Args: []string{"--", "root@198.51.100.12", "bash", "-s"}, Script: "set -eu\necho unsupported\n"})
	for _, capability := range []string{"foreign", env["RTK_TEST_DATAPLANE_SSH_CAPABILITY"]} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, env["RTK_TEST_DATAPLANE_SSH_ENDPOINT"], bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+capability)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var result isolatedDataPlaneSSHResponse
		decodeErr := json.NewDecoder(response.Body).Decode(&result)
		response.Body.Close()
		if capability == "foreign" {
			if response.StatusCode != http.StatusForbidden {
				t.Fatal("foreign capability accepted")
			}
		} else if response.StatusCode != http.StatusOK || decodeErr != nil || !result.Error || result.Stdout != "" {
			t.Fatal("unrecorded original owner accepted")
		}
	}
}
