package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Only an unmatched owner may fall through to another native actor adapter.
// Preserve failures from a known original owner for private failure diagnostics.
var errIsolatedNativeExecOwnerUnavailable = errors.New("native exec owner is unavailable")

// Kubernetes port-forward is a simulated external transport in this fixture.
// The unchanged Account transport still authenticates its original Kubernetes
// owners around each request; this proxy returns only native process responses.
func isolatedAccountHTTPProxy(t *testing.T, endpoint func(context.Context) (string, error), diagnostics string) *httptest.Server {
	t.Helper()
	if !validIsolatedKubernetesDirectory(filepath.Dir(diagnostics)) {
		t.Fatal("private native Account HTTP diagnostic parent unavailable")
	}
	if err := os.Mkdir(diagnostics, 0700); err != nil && !os.IsExist(err) {
		t.Fatal("private native Account HTTP diagnostic directory unavailable")
	}
	if !validIsolatedKubernetesDirectory(diagnostics) {
		t.Fatal("private native Account HTTP diagnostic directory unavailable")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	t.Cleanup(transport.CloseIdleConnections)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin, err := endpoint(r.Context())
		if err != nil {
			t.Log("isolated Account bridge: original endpoint unavailable; request not forwarded")
			http.Error(w, "native Account transport unavailable", http.StatusBadGateway)
			return
		}
		target, err := url.Parse(origin)
		if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" || target.Path != "" {
			t.Log("isolated Account bridge: invalid endpoint; request not forwarded")
			http.Error(w, "invalid native target", http.StatusBadGateway)
			return
		}
		forward := r.Clone(r.Context())
		forward.URL.Scheme, forward.URL.Host = target.Scheme, target.Host
		forward.Host, forward.RequestURI = "", ""
		response, err := transport.RoundTrip(forward)
		if err != nil {
			t.Log("isolated Account bridge: upstream transport failed; request outcome unknown")
			http.Error(w, "native Account response unavailable", http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		var body io.Reader = response.Body
		if response.StatusCode >= 300 && strings.HasPrefix(r.URL.Path, "/v1/") && validIsolatedKubernetesDirectory(diagnostics) {
			file, err := os.CreateTemp(diagnostics, "response-*.log")
			if err == nil {
				defer file.Close()
				// Keep only response bytes and bounded route metadata. Request
				// headers, queries and bodies can carry authentication secrets.
				method, route := r.Method, r.URL.Path
				if len(method) > 16 {
					method = "omitted"
				}
				if len(route) > 512 {
					route = route[:512]
				}
				if file.Chmod(0600) == nil {
					_, _ = fmt.Fprintf(file, "status=%d method=%q path=%q body-prefix-limit=65536\n\n", response.StatusCode, method, route)
					body = io.TeeReader(response.Body, &isolatedAccountHTTPDiagnosticWriter{file: file, remaining: 64 << 10})
					t.Log("private native Account HTTP response:", file.Name())
				}
			}
		}
		for key, values := range response.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

// Tee only the bounded actual response prefix into its private log. Always
// consume the complete write, so diagnostic bounds or disk errors cannot alter
// upstream bytes, status, headers or the caller's request/retry behavior.
type isolatedAccountHTTPDiagnosticWriter struct {
	file      *os.File
	remaining int
	truncated bool
}

func (d *isolatedAccountHTTPDiagnosticWriter) Write(raw []byte) (int, error) {
	n := min(len(raw), d.remaining)
	if n > 0 {
		_, _ = d.file.Write(raw[:n])
		d.remaining -= n
	}
	if n < len(raw) && !d.truncated {
		_, _ = io.WriteString(d.file, "\n[truncated=true]\n")
		d.truncated = true
	}
	return len(raw), nil
}

// Overlay only the native Kubernetes port-forward boundary. No qualification,
// bootstrap, execution, finalization or health function is replaced.
func isolatedNativeTunnelOverlay(source string) (string, error) {
	const signature = "func openEnvironmentCreateTunnel(ctx context.Context, backend environmentKubernetesBackend, namespace, resource string, remotePort int) (string, func(), error) {"
	start := strings.Index(source, signature)
	if start < 0 || strings.Count(source, signature) != 1 || strings.Contains(source[start+len(signature):], "\nfunc ") {
		return "", errors.New("native tunnel overlay source changed")
	}
	const body = `
 if os.Getenv("RTK_CLOUD_TEST_MODE") != "1" { return "",func(){},environmentCreateBlocker("deployment.bootstrap.tunnel","isolated transport marker missing") }
 var targets map[string]string
 if json.Unmarshal([]byte(os.Getenv("RTK_TEST_NATIVE_TUNNELS")),&targets)!=nil { return "",func(){},environmentCreateBlocker("deployment.bootstrap.tunnel","isolated tunnel map unavailable") }
 origin:=targets[fmt.Sprintf("%s/%s:%d",namespace,resource,remotePort)]
 target,err:=url.Parse(origin)
 if err!=nil || target.Scheme!="http" || target.Hostname()!="127.0.0.1" || target.Port()=="" || target.User!=nil || target.Path!="" || target.RawQuery!="" || target.Fragment!="" { return "",func(){},environmentCreateBlocker("deployment.bootstrap.tunnel","isolated native endpoint unavailable") }
 return origin,func(){},ctx.Err()
}
`
	// Removing the original final function makes its private imports unused.
	result := source[:start] + signature + body
	for _, name := range []string{"bufio", "net", "os/exec"} {
		result = strings.Replace(result, "\n\t\""+name+"\"", "", 1)
	}
	return result, nil
}

func installIsolatedAccountRuntimeBridge(t *testing.T, c *isolatedMigrationController, foundation *isolatedOpenBaoFirstController, release environmentRelease, env []string) ([]string, []int) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	image, apiImage := release.Images["LKE_ACCOUNT_MANAGER_IMAGE"].Reference, release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference
	account := newIsolatedAccountRuntime(t, c.docker, root, c.objects, c.network, c.owner, c.stack, image)
	c.account, c.foundation = account, foundation
	claimsRoot := filepath.Join(foundation.volumeParent, "claims")
	if err := os.Mkdir(claimsRoot, 0700); err != nil {
		t.Fatal(err)
	}
	c.claims = newIsolatedClaimController(t, c.objects, claimsRoot, c.stack, foundation.cfg.Values["DURABLE_DATA_STORAGE_CLASS"])
	c.claims.start(t.Context())
	c.deployments = newIsolatedDeploymentRuntime(t, foundation, map[string]string{})
	foundation.onDelete = newIsolatedOpenBaoOnDelete(t, foundation, c.deployments)
	c.custodyJobs = newIsolatedCustodyJobs(t, foundation, c.deployments)
	c.deployments.registerInitialAccount(account)
	c.workloads = newIsolatedKubernetesWorkloadModel(t, foundation.cfg, release, c.objects, c.claims)
	c.pki = map[string]*isolatedPKIRuntime{}
	pkiTargets := map[string]string{}
	var ports []int
	for _, name := range []string{"pki-controller", "certissuer"} {
		private := t.TempDir()
		if err := os.Chmod(private, 0700); err != nil {
			t.Fatal(err)
		}
		runtime := newIsolatedPKIRuntime(t, c.docker, private, c.objects, c.network, c.owner, c.stack, name, apiImage, foundation.kubeAPI)
		c.pki[name] = runtime
		c.deployments.registerInitialPKI(runtime)
		origin, port := isolatedNativeTCPProxy(t, func(ctx context.Context) (string, error) {
			origin, err := c.deployments.endpoint(ctx, runtime.namespace(), "deployment/"+name, runtime.port)
			if err != nil {
				return "", err
			}
			return strings.TrimPrefix(origin, "http://"), nil
		})
		pkiTargets[runtime.namespace()+"/deployment/"+name+":"+strconv.Itoa(runtime.port)] = origin
		ports = append(ports, port)
	}
	proxy := isolatedAccountHTTPProxy(t, func(ctx context.Context) (string, error) {
		return c.deployments.endpoint(ctx, account.namespace(), "deployment/account-manager", 8080)
	}, filepath.Join(c.root, "account-http"))
	origin, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(origin.Port())
	if err != nil {
		t.Fatal(err)
	}
	pkiTargets[account.namespace()+"/deployment/account-manager:8080"] = proxy.URL
	targets, err := json.Marshal(pkiTargets)
	if err != nil {
		t.Fatal(err)
	}
	// Maintained public probes invoke kubectl through PATH; use the same
	// authenticated native bridge as the Go backend, with its frozen fallback.
	pathCount := 0
	for i, item := range env {
		if strings.HasPrefix(item, "PATH=") {
			env[i] = "PATH=" + c.root + string(os.PathListSeparator) + strings.TrimPrefix(item, "PATH=")
			pathCount++
		}
	}
	if pathCount != 1 {
		t.Fatal("one isolated executable PATH is required")
	}
	env = append(env, "RTK_TEST_NATIVE_TUNNELS="+string(targets))
	return env, append(ports, port)
}

func TestIsolatedNativeTunnelOverlayKeepsOrchestration(t *testing.T) {
	root := mustWorkspaceRoot(t)
	source, err := os.ReadFile(filepath.Join(root, "scripts/go/rtk-cloud/deployment_create_foundation.go"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := isolatedNativeTunnelOverlay(string(source))
	if err != nil {
		t.Fatal(err)
	}
	prefix := strings.Split(string(source), "func openEnvironmentCreateTunnel(")[0]
	// Import cleanup is the only change before the external boundary.
	for _, name := range []string{"bufio", "net", "os/exec"} {
		prefix = strings.Replace(prefix, "\n\t\""+name+"\"", "", 1)
	}
	if !strings.HasPrefix(result, prefix) || !strings.Contains(result, "RTK_TEST_NATIVE_TUNNELS") || strings.Contains(result, "cmd.Start()") {
		t.Fatal("overlay changed orchestration or failed to replace the simulated transport")
	}
}

func isolatedNativeTCPProxy(t *testing.T, endpoint func(context.Context) (string, error)) (string, int) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
				defer cancel()
				target, err := endpoint(ctx)
				if err != nil {
					return
				}
				server, err := (&net.Dialer{}).DialContext(ctx, "tcp", target)
				if err != nil {
					return
				}
				defer server.Close()
				done := make(chan struct{})
				go func() {
					_, _ = io.Copy(server, client)
					if tcp, ok := server.(*net.TCPConn); ok {
						_ = tcp.CloseWrite()
					}
					close(done)
				}()
				_, _ = io.Copy(client, server)
				_ = client.Close()
				<-done
			}()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	return "http://" + listener.Addr().String(), port
}

func (c *isolatedMigrationController) nativeExec(ctx context.Context, namespace, target, container string, args []string, input string) ([]byte, int, error) {
	raw, err := base64.StdEncoding.DecodeString(input)
	if err != nil || len(raw) > 4<<20 {
		return nil, -1, errors.New("invalid native exec input")
	}
	if c.foundation == nil {
		return nil, -1, errors.New("native fixture unavailable")
	}
	if c.custodyJobs != nil && c.custodyJobs.Owns(namespace, target) {
		return c.custodyJobs.Execute(ctx, namespace, target, container, args, raw)
	}
	if c.deployments != nil {
		out, code, err := c.deployments.execute(ctx, namespace, target, container, args, raw)
		if err == nil || !errors.Is(err, errIsolatedNativeExecOwnerUnavailable) {
			return out, code, err
		}
	}
	if namespace == c.stack+"-platform" && (target == "redis" || target == "deployment/redis" || target == "pod/redis" || strings.HasPrefix(strings.TrimPrefix(target, "pod/"), "redis-")) {
		return executeIsolatedFoundationRedis(ctx, c.foundation, namespace, target, container, args, raw)
	}
	if container == "" {
		container, err = inferIsolatedNativePodContainer(ctx, c.foundation, namespace, target)
		if err != nil {
			return nil, -1, err
		}
	}

	return executeIsolatedNativeExec(ctx, c.foundation, namespace, target, container, args, raw)
}

func (c *isolatedMigrationController) waitClaim(ctx context.Context, namespace, name string) error {
	if c.claims == nil {
		return errors.New("claim controller unavailable")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		foundationClaim := namespace == c.stack+"-platform" && (name == "data-postgresql-0" || name == "redis-data") || namespace == c.stack+"-secrets" && (name == "data-openbao-0" || name == "audit-openbao-0")
		if foundationClaim {
			bound, err := c.originalFoundationClaimBound(namespace, name)
			if err != nil || bound {
				return err
			}
		} else {
			roots, err := c.claims.roots()
			if err != nil {
				return err
			}
			if roots[namespace+"/"+name] != "" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Foundation owns the OpenBao, Redis and PostgreSQL synthetic CSI bindings;
// the generic claim allocator intentionally excludes them. Observe their
// recorded original identities without creating a volume or changing a claim.
func (c *isolatedMigrationController) originalFoundationClaimBound(namespace, name string) (bool, error) {
	bad := errors.New("original isolated foundation claim or PV identity unavailable")
	f := c.foundation
	if f == nil {
		return false, bad
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cfg.Values["CLOUD_STACK_NAME"] != c.stack {
		return false, bad
	}
	var pvcUID, pvUID, root, handle, ownerName string
	switch {
	case namespace == c.stack+"-platform" && name == "data-postgresql-0":
		pvcUID, pvUID, root, handle, ownerName = f.postgresPVCUID, f.postgresPVUID, f.postgresVolumeRoot, "390004", "postgresql"
	case namespace == c.stack+"-platform" && name == "redis-data":
		pvcUID, pvUID, root, handle = f.redisPVCUID, f.redisPVUID, f.redisVolumeRoot, "390003"
	case namespace == c.stack+"-secrets" && (name == "data-openbao-0" || name == "audit-openbao-0"):
		if f.namespace != namespace {
			return false, bad
		}
		volumeName := strings.TrimSuffix(name, "-openbao-0")
		v := f.mockVolumes[volumeName]
		pvcUID, pvUID, root, handle, ownerName = v.PVCUID, v.PVUID, f.volumeRoot, v.Handle, "openbao"
	default:
		return false, bad
	}
	if pvcUID == "" && pvUID == "" {
		return false, nil
	}
	if pvcUID == "" || pvUID == "" || root == "" || handle == "" {
		return false, bad
	}
	var pvc, pv deploymentplan.Object
	if readExecutionJSON(filepath.Join(f.objects, "PersistentVolumeClaim_"+namespace+"_"+name+".json"), &pvc) != nil || readExecutionJSON(filepath.Join(f.objects, "PersistentVolume__isolated-mock-"+pvUID+".json"), &pv) != nil {
		return false, bad
	}
	meta, spec := deploymentplan.Map(pvc["metadata"]), deploymentplan.Map(pvc["spec"])
	pvMeta, pvSpec := deploymentplan.Map(pv["metadata"]), deploymentplan.Map(pv["spec"])
	claim, csi := deploymentplan.Map(pvSpec["claimRef"]), deploymentplan.Map(pvSpec["csi"])
	if pvc["kind"] != "PersistentVolumeClaim" || meta["name"] != name || meta["namespace"] != namespace || meta["uid"] != pvcUID || meta["deletionTimestamp"] != nil || spec["volumeName"] != "isolated-mock-"+pvUID || pv["kind"] != "PersistentVolume" || pvMeta["name"] != "isolated-mock-"+pvUID || pvMeta["uid"] != pvUID || pvMeta["deletionTimestamp"] != nil || claim["namespace"] != namespace || claim["name"] != name || claim["uid"] != pvcUID || csi["driver"] != "linodebs.csi.linode.com" || csi["volumeHandle"] != handle {
		return false, bad
	}
	if ownerName != "" {
		var owner deploymentplan.Object
		if readExecutionJSON(filepath.Join(f.objects, "StatefulSet_"+namespace+"_"+ownerName+".json"), &owner) != nil {
			return false, bad
		}
		refs := certIssuerObjectList(meta["ownerReferences"])
		ownerMeta := deploymentplan.Map(owner["metadata"])
		if len(refs) != 1 || deploymentplan.Map(refs[0])["kind"] != "StatefulSet" || deploymentplan.Map(refs[0])["name"] != ownerName || deploymentplan.Map(refs[0])["uid"] == "" || deploymentplan.Map(refs[0])["uid"] != ownerMeta["uid"] || deploymentplan.Map(refs[0])["controller"] != true || owner["kind"] != "StatefulSet" || ownerMeta["namespace"] != namespace || ownerMeta["name"] != ownerName || ownerMeta["deletionTimestamp"] != nil {
			return false, bad
		}
	}
	return deploymentplan.Map(pvc["status"])["phase"] == "Bound" && deploymentplan.Map(pv["status"])["phase"] == "Bound", nil
}

func (c *isolatedMigrationController) waitNativeJob(namespace, name string) isolatedMigrationResult {
	bad := isolatedMigrationResult{Code: -1, Error: true}
	if c.foundation == nil || !strings.HasPrefix(namespace, c.stack+"-") || !regexpSafeIsolatedComponent(name) {
		return bad
	}
	path := filepath.Join(c.objects, "Job_"+namespace+"_"+name+".json")
	var job deploymentplan.Object
	if readExecutionJSON(path, &job) != nil || job["kind"] != "Job" {
		return bad
	}
	meta := deploymentplan.Map(job["metadata"])
	uid := deploymentplan.String(meta["uid"])
	if !regexpSafeIsolatedComponent(uid) || meta["namespace"] != namespace || meta["name"] != name {
		return bad
	}
	key := namespace + "/" + name + "/" + uid
	snapshot := deploymentplan.Clone(job)
	delete(snapshot, "status")
	digest := deploymentplan.Digest(snapshot)
	c.mu.Lock()
	if prior := c.runs[key]; prior != nil {
		c.mu.Unlock()
		if prior.snapshot != digest {
			return bad
		}
		<-prior.done
		return prior.result
	}
	intent, err := os.OpenFile(filepath.Join(c.root, "intent-"+uid), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		c.mu.Unlock()
		return bad
	}
	_ = intent.Close()
	pending := &isolatedMigrationPending{done: make(chan struct{}), snapshot: digest, result: bad}
	c.runs[key] = pending
	c.mu.Unlock()
	defer close(pending.done)
	roots, err := c.claims.roots()
	if err != nil {
		return bad
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	logPath := filepath.Join(c.foundation.volumeParent, "job-"+uid+".log")
	runtime, err := runIsolatedNativeJob(ctx, c.foundation, job, roots, logPath)
	if err != nil {
		failure := err.Error()
		// Startup may fail before a CID or business log exists. Keep that
		// first cause beside this exact original Job's private native output.
		var log *os.File
		logErr := errors.New("native Job diagnostic parent is not private")
		if validIsolatedKubernetesDirectory(c.foundation.volumeParent) {
			log, logErr = os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0600)
		}
		if logErr == nil {
			info, statErr := log.Stat()
			if statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
				logErr = errors.New("native Job diagnostic log is not private and regular")
			} else {
				_, logErr = fmt.Fprintln(log, "native Job failed:", err)
			}
			if closeErr := log.Close(); logErr == nil {
				logErr = closeErr
			}
		}
		if logErr != nil {
			failure += "; private native Job diagnostic log unavailable"
		}
		c.traceMu.Lock()
		c.diagnostic = failure
		c.traceMu.Unlock()
		return bad
	}
	if err := c.recordActualJobStatus(path, job, runtime); err != nil {
		return bad
	}
	pending.result = isolatedMigrationResult{Code: runtime.ExitCode}
	return pending.result
}

func regexpSafeIsolatedComponent(name string) bool {
	if name == "" {
		return false
	}
	for _, b := range name {
		if b != '-' && b != '.' && (b < 'a' || b > 'z') && (b < '0' || b > '9') {
			return false
		}
	}
	return true
}

func (c *isolatedMigrationController) observeWorkload(ctx context.Context, kind, namespace, name string) error {
	if kind == "Deployment" && namespace == c.stack+"-video-cloud" && name == "certissuer" {
		c.mu.Lock()
		if c.publicTransport == nil {
			var err error
			c.publicTransport, err = installIsolatedPublicCertIssuerTransport(c.foundation.t, c.foundation, isolatedPKINativeImage)
			if err != nil {
				c.mu.Unlock()
				return err
			}
		}
		transport := c.publicTransport
		c.mu.Unlock()
		if err := transport.verify(ctx); err != nil {
			return fmt.Errorf("public-transport: %w", err)
		}
	}
	if c.workloads != nil && c.workloads.supports(kind, namespace, name) {
		return c.workloads.observe(kind, namespace, name)
	}
	if c.deployments == nil || c.claims == nil {
		return errors.New("native workload controller unavailable")
	}
	if err := c.claims.reconcile(); err != nil {
		return fmt.Errorf("claim-inventory: %w", err)
	}
	roots, err := c.claims.roots()
	if err != nil {
		return fmt.Errorf("claim-roots: %w", err)
	}
	if err := c.deployments.refreshPVCRoots(roots); err != nil {
		return fmt.Errorf("claim-projection: %w", err)
	}
	if err := c.deployments.observe(ctx, kind, namespace, name); err != nil {
		return fmt.Errorf("native-observation: %w", err)
	}
	return nil
}

// Keep native fixture diagnostics private even though TempDir is cleaned later.
// Only test-owned containers and synthetic roots are inspected.
// Keep recovered native HTTP errors after a successful complete flow too.
// This selection reads no unrelated native logs and performs no Docker work.
func (c *isolatedMigrationController) retainAccountHTTPDiagnostics(t *testing.T, destination string) {
	t.Helper()
	directory := filepath.Join(c.root, "account-http")
	if _, err := os.Lstat(directory); os.IsNotExist(err) {
		return
	}
	if !isolatedScriptTempPath(c.root) || !validIsolatedKubernetesDirectory(directory) || !validIsolatedKubernetesDirectory(destination) {
		t.Error("isolated HTTP diagnostic scope is not private")
		return
	}
	paths, err := filepath.Glob(filepath.Join(directory, "response-*.log"))
	if err != nil {
		t.Error("isolated HTTP diagnostic selection failed", err)
		return
	}
	for _, path := range paths {
		raw, err := readBoundedEnvironmentInputLimit(path, true, false, 70<<10)
		if err != nil {
			t.Error("private HTTP diagnostic unavailable", err)
			continue
		}
		file, err := os.OpenFile(filepath.Join(destination, "native-account-http-"+filepath.Base(path)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Error("private HTTP diagnostic retention unavailable", err)
			continue
		}
		_, writeErr := file.Write(raw)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Error("private HTTP diagnostic retention incomplete", writeErr, closeErr)
		}
	}
}

func (c *isolatedMigrationController) retainNativeDiagnostics(t *testing.T, destination string) {
	t.Helper()
	if err := retainIsolatedAccountRegistryDiagnostic(c.foundation, destination); err != nil {
		t.Log("isolated Account registry summary unavailable")
	}
	if c.publicTransport != nil {
		c.publicTransport.retainLogs()
	}
	roots := []string{c.root}
	if c.account != nil {
		c.account.retainPrivateLogs()
		roots = append(roots, c.account.root)
	}
	for _, r := range c.pki {
		r.retainPKILogs()
		roots = append(roots, r.root)
	}
	if c.foundation != nil {
		roots = append(roots, c.foundation.volumeParent, filepath.Join(c.foundation.store.Root, "deployment/diagnostics"))
		if rpc := c.foundation.rpc; rpc != nil && rpc.containerOwned() {
			retainIsolatedNativeContainerLog(t, destination, c.docker, rpc.container, rpc.owner, "openbao")
		}
		if api := c.foundation.kubeAPI; api != nil {
			roots = append(roots, api.Root)
			api.mu.Lock()
			cid := api.containerID
			api.mu.Unlock()
			if cid != "" {
				retainIsolatedNativeContainerLog(t, destination, c.docker, cid, c.foundation.foundationOwner, "kubernetes-api")
			}
		}
	}
	if c.deployments != nil {
		c.deployments.mu.Lock()
		for _, g := range c.deployments.history {
			// Keep declared mount/security context next to actual container
			// logs. Omit environment values, Secret data and argument bodies.
			pod := environmentPKIPod(g.Object)
			declared := deploymentplan.Object{"securityContext": pod["securityContext"], "volumes": pod["volumes"]}
			for _, field := range []string{"containers", "initContainers"} {
				var containers []any
				for _, raw := range certIssuerObjectList(pod[field]) {
					original := deploymentplan.Map(raw)
					view := deploymentplan.Object{"name": original["name"], "image": original["image"], "securityContext": original["securityContext"], "volumeMounts": original["volumeMounts"]}
					if command := certIssuerObjectList(original["command"]); len(command) > 0 {
						view["entrypoint"] = command[0]
					}
					var names []string
					for _, rawEnv := range certIssuerObjectList(original["env"]) {
						names = append(names, deploymentplan.String(deploymentplan.Map(rawEnv)["name"]))
					}
					sort.Strings(names)
					view["environment_names"] = names
					containers = append(containers, view)
				}
				declared[field] = containers
			}
			record := deploymentplan.Object{"controller_id": g.ID, "controller_uid": g.UID, "pod_uid": g.PodUID, "template_sha256": g.Template, "child_plan_sha256": g.Child, "declared_pod": declared, "recorded_container_starts": g.Containers, "recorded_initializer_completions": g.Initializers, "first_launch_error": g.LaunchError}
			if g.RestartPublication != nil {
				record["pending_container_starts"] = g.RestartPublication.containers
			}
			file, err := os.CreateTemp(destination, "native-owner-"+g.UID+"-*.json")
			if err != nil {
				t.Error("native owner diagnostics unavailable")
			} else {
				_, writeErr := file.Write(mustProviderRecoveryJSON(record))
				closeErr := file.Close()
				if writeErr != nil || closeErr != nil {
					t.Error("native owner diagnostics incomplete")
				}
			}
			for _, actual := range g.Containers {
				// Keep exact exit/OOM evidence before cleanup, selecting no env,
				// arguments, mount contents or arbitrary Docker error strings.
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				observed, err := exec.CommandContext(ctx, c.docker, "inspect", "--format", `{"id":{{json .Id}},"owner":{{json (index .Config.Labels "rtk.test.owner")}},"deployment_uid":{{json (index .Config.Labels "rtk.test.deployment")}},"template_sha256":{{json (index .Config.Labels "rtk.test.template")}},"running":{{json .State.Running}},"status":{{json .State.Status}},"exit_code":{{json .State.ExitCode}},"oom_killed":{{json .State.OOMKilled}},"started_at":{{json .State.StartedAt}},"finished_at":{{json .State.FinishedAt}},"restart_count":{{json .RestartCount}}}`, actual.ID).Output()
				cancel()
				var state struct {
					ID            string `json:"id"`
					Owner         string `json:"owner"`
					DeploymentUID string `json:"deployment_uid"`
					Template      string `json:"template_sha256"`
					Running       bool   `json:"running"`
					Status        string `json:"status"`
					ExitCode      int    `json:"exit_code"`
					OOMKilled     bool   `json:"oom_killed"`
					StartedAt     string `json:"started_at"`
					FinishedAt    string `json:"finished_at"`
					RestartCount  int    `json:"restart_count"`
				}
				if err != nil || len(observed) > 16<<10 || json.Unmarshal(observed, &state) != nil || state.ID != actual.ID || state.Owner != c.owner || state.DeploymentUID != g.UID || state.Template != g.Template {
					continue
				}
				encoded, _ := json.Marshal(state)
				if err := os.WriteFile(filepath.Join(destination, "native-"+actual.ID+"-state.json"), encoded, 0600); err != nil {
					t.Log("native process state diagnostic unavailable")
				}
				path := filepath.Join(destination, "native-"+actual.ID+".log")
				file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					t.Error("native diagnostics unavailable")
					continue
				}
				ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
				cmd := exec.CommandContext(ctx, c.docker, "logs", "--tail", "2000", actual.ID)
				cmd.Stdout, cmd.Stderr = file, file
				_ = cmd.Run()
				cancel()
				_ = file.Close()
			}
		}
		c.deployments.mu.Unlock()
	}
	seen := map[string]bool{}
	index := 0
	for _, root := range roots {
		if !isolatedScriptTempPath(root) {
			t.Error("non-isolated diagnostic root")
			continue
		}
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry == nil {
				return nil
			}
			execStderr := strings.HasPrefix(entry.Name(), "native-exec-stderr-")
			if entry.IsDir() || (!strings.Contains(entry.Name(), "log") && !execStderr) || seen[path] {
				return nil
			}
			seen[path] = true
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 || (execStderr && (info.Mode().Perm() != 0600 || info.Size() == 0)) {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			index++
			return os.WriteFile(filepath.Join(destination, fmt.Sprintf("native-diagnostic-%03d-%s", index, entry.Name())), raw, 0600)
		})
		if err != nil {
			t.Error("native diagnostic retention failed", err)
		}
	}
	// Opt-in diagnostics retain this synthetic runtime before Test cleanup.
	// Normal runs and prerequisite tests never wait here. No acceptance result
	// is changed, and the original failure remains a failure after release.
	if os.Getenv("RTK_TEST_LIFECYCLE_COMPLETE") == "1" && os.Getenv("RTK_TEST_LIFECYCLE_FAILURE_HOLD") == "1" && isolatedScriptTempPath(destination) {
		marker := filepath.Join(destination, "diagnostic-release")
		t.Log("isolated failure runtime retained; release with private marker:", marker)
		deadline := time.NewTimer(30 * time.Minute)
		defer deadline.Stop()
		poll := time.NewTicker(100 * time.Millisecond)
		defer poll.Stop()
		for {
			if info, err := os.Lstat(marker); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
				return
			}
			select {
			case <-t.Context().Done():
				return
			case <-deadline.C:
				t.Log("isolated diagnostic hold deadline reached")
				return
			case <-poll.C:
			}
		}
	}
}

// Retain only exact test-owned infrastructure CIDs, before TempDir cleanup.
// Native diagnostic contents stay private and never enter a deployment proof.
func retainIsolatedNativeContainerLog(t *testing.T, destination, docker, cid, owner, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, docker, "inspect", "--format", `{{.Id}}|{{index .Config.Labels "rtk.test.owner"}}`, cid).Output()
	if err != nil || strings.TrimSpace(string(raw)) != cid+"|"+owner {
		t.Error("native infrastructure diagnostic owner unavailable")
		return
	}
	file, err := os.OpenFile(filepath.Join(destination, "native-"+name+".log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Error("native infrastructure diagnostic file unavailable")
		return
	}
	defer file.Close()
	cmd := exec.CommandContext(ctx, docker, "logs", "--tail", "2000", cid)
	cmd.Stdout, cmd.Stderr = file, file
	_ = cmd.Run()
}
