package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This is a native cleanup DB fixture, not a finalizer/ACK acceptance result.
// Registry rows below are explicit synthetic inputs. The unchanged pinned CLI
// must validate original native-generated key/CSR/certificate ownership, write
// its own marker and unlink its own credentials on the same retained process.
func TestIsolatedNativeCustodyHolderCleanup(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_CUSTODY_CLEANUP") != "1" {
		t.Skip("explicit isolated native custody cleanup required")
	}
	postgresImage := os.Getenv("RTK_TEST_POSTGRES_IMAGE")
	if !immutableEnvironmentImage.MatchString(postgresImage) {
		t.Fatal("selected immutable PostgreSQL image required")
	}
	owner := environmentCreateApplicationOwner{Name: "bootstrap-custody", Role: "deployment-bootstrap", Claim: "pki-service-bootstrap-state", StateRoot: "/run/pki-bootstrap", ClientState: "/run/pki-bootstrap/client.json"}
	m, g, admission := isolatedNativeHostnameReaderFixture(t, owner, false)
	api := newIsolatedKubernetesAPI(t, m.c.objects)
	if err := api.PrepareDockerBinary(t.Context()); err != nil {
		t.Fatal("post-retirement API fixture preparation failed", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	log, err := os.OpenFile(filepath.Join(m.root, "native-cleanup-db.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer func() {
		if !t.Failed() {
			return
		}
		retained, err := os.MkdirTemp(os.TempDir(), "rtk-native-custody-cleanup-")
		if err != nil || os.Chmod(retained, 0700) != nil {
			return
		}
		paths, _ := filepath.Glob(filepath.Join(m.root, "native-exec-stderr-*"))
		paths = append(paths, log.Name())
		if g.Log != nil {
			paths = append(paths, g.Log.Name())
		}
		for _, path := range paths {
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 8<<20 {
				continue
			}
			if raw, err := os.ReadFile(path); err == nil {
				_ = os.WriteFile(filepath.Join(retained, filepath.Base(path)), raw, 0600)
			}
		}
		capture, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, actual := range g.Containers {
			raw, err := exec.CommandContext(capture, m.docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.deployment"}}|{{index .Config.Labels "rtk.test.template"}}`, actual.ID).Output()
			if err == nil && strings.TrimSpace(string(raw)) == m.c.foundationOwner+"|"+g.UID+"|"+g.Template {
				if raw, err := exec.CommandContext(capture, m.docker, "logs", actual.ID).CombinedOutput(); err == nil && len(raw) <= 8<<20 {
					_ = os.WriteFile(filepath.Join(retained, "native-"+actual.ID+".log"), raw, 0600)
				}
			}
		}
		t.Log("private native cleanup failure diagnostics:", retained)
	}()
	dockerRun := func(args []string, input []byte) ([]byte, error) {
		t.Helper()
		cmd := exec.CommandContext(ctx, m.docker, args...)
		cmd.Stdin = bytes.NewReader(input)
		cmd.Stderr = log
		return cmd.Output()
	}
	raw, err := dockerRun([]string{"image", "inspect", "--format", "{{.Id}}", postgresImage}, nil)
	pgImageID := strings.TrimSpace(string(raw))
	if err != nil || !strings.HasPrefix(pgImageID, "sha256:") {
		t.Fatal("selected PostgreSQL config unavailable")
	}
	password := strings.ReplaceAll(g.UID, "-", "")
	envPath := filepath.Join(m.root, "postgres.env")
	if os.WriteFile(envPath, []byte("POSTGRES_USER=postgres\nPOSTGRES_DB=video_cloud\nPOSTGRES_PASSWORD="+password+"\n"), 0600) != nil {
		t.Fatal("private database configuration unavailable")
	}
	raw, err = dockerRun([]string{"run", "--detach", "--pull=never", "--name", m.c.foundationOwner + "-pg", "--label", "rtk.test.owner=" + m.c.foundationOwner, "--network", m.c.foundationNetwork, "--network-alias", "postgresql", "--tmpfs", "/var/lib/postgresql/data:rw,size=128m", "--env-file", envPath, postgresImage}, nil)
	_ = os.Remove(envPath)
	pg := strings.TrimSpace(string(raw))
	if err != nil || len(pg) != 64 {
		t.Fatal("owned native PostgreSQL startup unavailable", err)
	}
	pgOwned := func() bool {
		raw, err := exec.Command(m.docker, "inspect", "--format", `{{.Id}}|{{.Image}}|{{.Config.Image}}|{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, pg).Output()
		return err == nil && strings.TrimSpace(string(raw)) == strings.Join([]string{pg, pgImageID, postgresImage, m.c.foundationOwner, m.c.foundationNetwork}, "|")
	}
	t.Cleanup(func() {
		if pgOwned() {
			_ = exec.Command(m.docker, "rm", "--force", "--volumes", pg).Run()
		}
	})
	sql := func(text string) ([]byte, int, error) {
		t.Helper()
		if !pgOwned() {
			t.Fatal("original native PostgreSQL owner changed")
		}
		return executeIsolatedOwnedContainer(ctx, m.docker, m.root, m.c.foundationOwner, m.c.foundationNetwork, pg, []string{"psql", "-X", "-v", "ON_ERROR_STOP=1", "-A", "-t", "-U", "postgres", "-d", "video_cloud"}, []byte(text))
	}
	ready := false
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if raw, code, err := sql("SELECT 1;\n"); err == nil && code == 0 && strings.TrimSpace(string(raw)) == "1" {
			ready = true
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("native database interrupted")
		case <-time.After(150 * time.Millisecond):
		}
	}
	if !ready {
		t.Fatal("native PostgreSQL did not answer SQL")
	}
	namespace := strings.Split(g.ID, "/")[1]
	session := "33333333-3333-4333-8333-333333333333"
	plan := environmentCreateBootstrapPlan{Environment: "dev", Stack: "video-cloud-dev", Image: isolatedPKINativeImage}
	service := environmentCreateServiceCeremony{CustodyReader: "pki-bootstrap-custody-0123456789ab", BootstrapClaim: owner.Claim, BootstrapSessionID: session, BootstrapCredentialNamespace: namespace}
	object := renderEnvironmentCreateCustodyReader(m.c.cfg, plan, service).Object
	meta := deploymentplan.Map(object["metadata"])
	meta["uid"] = g.UID
	meta["resourceVersion"] = "1"
	meta["generation"] = float64(1)
	meta["labels"] = deploymentplan.Object{"rtk.realtek.com/stack": plan.Stack}
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	oldPath := filepath.Join(m.c.objects, "Deployment_"+namespace+"_"+strings.Split(g.ID, "/")[2]+".json")
	if os.Remove(oldPath) != nil {
		t.Fatal("synthetic unlaunched reader replacement unavailable")
	}
	objectPath := filepath.Join(m.c.objects, "Deployment_"+namespace+"_"+service.CustodyReader+".json")
	if writer.writeObject(objectPath, object) != nil {
		t.Fatal("original native custody definition unavailable")
	}
	secret := environmentCreateSecret(namespace, "pki-migration-database", map[string]string{"url": "postgres://postgres:" + password + "@postgresql:5432/video_cloud?sslmode=disable"}).Object
	deploymentplan.Map(secret["metadata"])["uid"] = "original-synthetic-migration-secret"
	if writer.writeObject(filepath.Join(m.c.objects, "Secret_"+namespace+"_pki-migration-database.json"), secret) != nil {
		t.Fatal("original native database binding unavailable")
	}
	object, inputs, snapshot, err := m.load("Deployment", namespace, service.CustodyReader)
	if err != nil {
		t.Fatal("actual custody inventory unavailable", err)
	}
	delete(m.active, g.ID)
	g.ID = deploymentplan.ID(object)
	g.Object = object
	g.Inputs = inputs
	g.Snapshot = snapshot
	g.Template = deploymentplan.Digest(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"]))
	g.ReplicaName = service.CustodyReader + "-native-" + g.Template[:12]
	g.PodName = g.ReplicaName + "-0"
	m.active[g.ID] = g
	originalBody := deploymentplan.Digest(g.Object)
	originalInputs := deploymentplan.Digest(g.Inputs)
	// Only this brand-new empty synthetic PVC is initialized, as the bootstrap
	// producer does before the custody reader. Existing private state is untouched.
	claimRoot := m.pvcRoots[namespace+"/"+owner.Claim]
	raw, err = dockerRun([]string{"run", "--rm", "--pull=never", "--label", "rtk.test.owner=" + m.c.foundationOwner, "--network", "none", "--user", "0:0", "--mount", "type=bind,src=" + claimRoot + ",dst=/new-claim", "--entrypoint", "/bin/sh", isolatedPKINativeImage, "-ec", "test -z \"$(ls -A /new-claim)\"; chown 10001:10001 /new-claim; chmod 0700 /new-claim"}, nil)
	if err != nil {
		t.Fatal("new original synthetic PVC initialization unavailable", err)
	}
	if err = m.launch(ctx, g, admission); err != nil {
		t.Fatal("actual rendered native custody holder rejected", err)
	}
	if err = m.record(ctx, g); err != nil {
		t.Fatal("native custody publication unavailable", err)
	}
	actual := g.Containers["custody"]
	if actual.ID == "" {
		t.Fatal("original custody process not captured")
	}
	run := func(argv []string, input []byte) []byte {
		t.Helper()
		raw, code, err := m.execute(ctx, namespace, "deployment/"+service.CustodyReader, "custody", argv, input)
		if err != nil || code != 0 {
			t.Fatalf("original native custody command failed code=%d err=%v argv=%s", code, err, argv[0])
		}
		return raw
	}
	run([]string{"env", "PKI_BOOTSTRAP_SUBJECT=service:deployment-bootstrap", "/app/serviceidentity-bootstrap", "generate-bootstrap"}, nil)
	csrPEM := run([]string{"cat", "/run/pki-bootstrap/bootstrap.csr"}, nil)
	block, _ := pem.Decode(csrPEM)
	if block == nil {
		t.Fatal("native CSR unavailable")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil || csr.Subject.CommonName != "service:deployment-bootstrap" {
		t.Fatal("original native CSR invalid")
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	rootTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Synthetic native cleanup root"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTemplate, rootTemplate, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := x509.ParseCertificate(rootDER)
	leafTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: csr.Subject, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(30 * time.Minute), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, root, csr.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	rootHash, leafHash := environmentPreflightBytesSHA256(rootDER), environmentPreflightBytesSHA256(leafDER)
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER})...)
	run([]string{"/bin/sh", "-ec", "umask 077; test ! -e /run/pki-bootstrap/bootstrap.crt; cat > /run/pki-bootstrap/bootstrap.crt"}, chain)
	fileHashes := map[string]string{}
	for _, name := range []string{"bootstrap.key", "bootstrap.csr", "bootstrap.crt"} {
		raw := run([]string{"sha256sum", "/run/pki-bootstrap/" + name}, nil)
		parts := strings.Fields(string(raw))
		if len(parts) != 2 {
			t.Fatal("native private material digest unavailable")
		}
		fileHashes[name] = parts[0]
	}
	// Deliberate synthetic database fixture, never a deployment completion proof.
	schema := `CREATE TABLE pki_deployment_bootstrap_sessions(environment text,deployment_id text,session_id uuid,caller text,issuer_id uuid,root_sha256 text,bootstrap_fingerprint text,subjects text[],installed_subjects text[],expires_at timestamptz,status text,sealed_at timestamptz,created_at timestamptz,finalized_crl_sha256 text,cleanup_sha256 text,finalized_at timestamptz);`
	insert := `INSERT INTO pki_deployment_bootstrap_sessions VALUES('dev','synthetic-native-cleanup','` + session + `','service:deployment-bootstrap','11111111-1111-4111-8111-111111111111','` + rootHash + `','` + leafHash + `','{}','{}',now()+interval '1 hour','sealed',now(),now(),'` + strings.Repeat("a", 64) + `','` + strings.Repeat("b", 64) + `',NULL);`
	if _, code, err := sql(schema + insert); err != nil || code != 0 {
		t.Fatal("explicit synthetic cleanup DB fixture unavailable", code, err)
	}
	cleanup := []string{"env", "PKI_BOOTSTRAP_CERT_PATH=/run/pki-bootstrap/bootstrap.crt", "/app/serviceidentity-bootstrap", "cleanup-credentials"}
	if _, code, err := m.execute(ctx, namespace, "deployment/"+service.CustodyReader, "custody", cleanup, nil); err != nil || code == 0 {
		t.Fatal("native unfinalized cleanup was not rejected", code, err)
	}
	run([]string{"/bin/sh", "-ec", "test -s /run/pki-bootstrap/bootstrap.key && test -s /run/pki-bootstrap/bootstrap.csr && test -s /run/pki-bootstrap/bootstrap.crt && test ! -e /run/pki-bootstrap/bootstrap.finalized.json"}, nil)
	if _, code, err := sql("UPDATE pki_deployment_bootstrap_sessions SET finalized_at='" + now.Format(time.RFC3339) + "';"); err != nil || code != 0 {
		t.Fatal("synthetic finalized DB input unavailable", code, err)
	}
	run(cleanup, nil)
	marker := run([]string{"cat", "/run/pki-bootstrap/bootstrap.finalized.json"}, nil)
	var closed struct {
		Schema       string            `json:"schema"`
		Root         string            `json:"root_sha256"`
		Files        map[string]string `json:"file_sha256"`
		Finalization struct {
			Environment string    `json:"environment"`
			Session     string    `json:"session_id"`
			Leaf        string    `json:"bootstrap_leaf_sha256"`
			At          time.Time `json:"finalized_at"`
		} `json:"finalization"`
	}
	if json.Unmarshal(marker, &closed) != nil || closed.Schema != "rtk-cloud.bootstrap-credentials/v1" || closed.Root != rootHash || closed.Finalization.Environment != "dev" || closed.Finalization.Session != session || closed.Finalization.Leaf != leafHash || !closed.Finalization.At.Equal(now) || deploymentplan.Digest(closed.Files) != deploymentplan.Digest(fileHashes) {
		t.Fatal("native-created cleanup marker differs from actual original material and DB fixture")
	}
	absent := []string{"/bin/sh", "-ec", "test ! -e /run/pki-bootstrap/bootstrap.key && test ! -e /run/pki-bootstrap/bootstrap.csr && test ! -e /run/pki-bootstrap/bootstrap.crt"}
	run(absent, nil)
	run(cleanup, nil)
	if !bytes.Equal(marker, run([]string{"cat", "/run/pki-bootstrap/bootstrap.finalized.json"}, nil)) {
		t.Fatal("native idempotent cleanup changed original marker")
	}
	if err = m.VerifyInventory(ctx, "Deployment", namespace, service.CustodyReader); err != nil {
		t.Fatal("unchanged original cleaned holder is not observable", err)
	}
	if g.Containers["custody"] != actual || deploymentplan.Digest(g.Object) != originalBody || deploymentplan.Digest(g.Inputs) != originalInputs || m.inspectContainer(ctx, g, actual, true) != nil {
		t.Fatal("cleanup replaced original actor/input identity")
	}
	// Formal conditional parent deletion and native termination precede original
	// child GC; the original PVC and native completion marker remain retained.
	body, _ := json.Marshal(deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground", "preconditions": deploymentplan.Object{"uid": g.UID, "resourceVersion": "1"}})
	if err = m.prepareDeploymentRetirement(ctx, namespace, service.CustodyReader, body); err != nil {
		t.Fatal("original cleaned actor retirement rejected", err)
	}
	if os.Remove(objectPath) != nil {
		t.Fatal("synthetic exact-parent DELETE unavailable")
	}
	if err = m.afterDeploymentRetirement(ctx, namespace, service.CustodyReader, body); err != nil {
		t.Fatal("actual owned custody process retirement failed", err)
	}
	stopped, stoppedErr := dockerRun([]string{"inspect", "--format", "{{.State.Running}}", actual.ID}, nil)
	if m.active[g.ID] != nil || stoppedErr != nil || strings.TrimSpace(string(stopped)) != "false" {
		t.Fatal("original actor was not actually retired")
	}
	for _, p := range []string{"Pod_" + namespace + "_" + g.PodName + ".json", "ReplicaSet_" + namespace + "_" + g.ReplicaName + ".json"} {
		if _, err := os.Lstat(filepath.Join(m.c.objects, p)); !os.IsNotExist(err) {
			t.Fatal("original stopped child remains")
		}
	}
	if raw, err := dockerRun([]string{"run", "--rm", "--pull=never", "--label", "rtk.test.owner=" + m.c.foundationOwner, "--network", "none", "--read-only", "--user", "10001:10001", "--cap-drop", "ALL", "--mount", "type=bind,src=" + claimRoot + ",dst=/retained,readonly", "--entrypoint", "cat", isolatedPKINativeImage, "/retained/bootstrap.finalized.json"}, nil); err != nil || !bytes.Equal(raw, marker) {
		t.Fatal("retirement lost native completion marker")
	}
	if err = m.VerifyInventory(ctx, "Deployment", namespace, service.CustodyReader); err != nil {
		t.Fatal("retired inventory not observable", err)
	}
	// Retirement has completed. The independent API/inventory scenario must
	// not inherit the time already consumed by native cleanup and retirement.
	postRetirement, cancelPostRetirement := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancelPostRetirement()
	verifyIsolatedClaimInventoryAfterNativeRetirement(t, postRetirement, m, api)
}
