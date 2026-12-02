package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func isolatedCeremonyBridgeArgs(root string, command ...string) []string {
	return append([]string{"run", "--rm", "--platform", "linux/amd64", "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--mount", "type=bind,src=" + root + ",dst=/store", "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m", "--entrypoint", "/app/pkiceremony", isolatedPKINativeImage}, command...)
}

func callIsolatedCeremonyBridge(t *testing.T, b *isolatedRegistrarBridge, args []string) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(isolatedRegistrarRequest{Args: args})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, b.server.URL+"/docker", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	client := &http.Client{Timeout: 35 * time.Second}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal("native ceremony bridge request failed")
	}
	defer response.Body.Close()
	out, err := io.ReadAll(io.LimitReader(response.Body, 256<<10))
	if err != nil {
		t.Fatal("native ceremony bridge response unavailable")
	}
	return response.StatusCode, out
}

func TestIsolatedCeremonyBridgeRejectsForeignScopeBeforeNativeLaunch(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil || os.Chmod(root, 0700) != nil {
		t.Fatal("private ceremony fixture root unavailable")
	}
	for _, name := range []string{"issuer.json", "passphrase", "existing-output"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("original-private-fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "public-mode"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "issuer.json"), filepath.Join(root, "symlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(root, "parent-link")); err != nil {
		t.Fatal(err)
	}
	calls := 0
	b := newIsolatedRegistrarBridge(t, root, isolatedPKINativeImage, strings.Repeat("a", 40), func(context.Context, ...string) ([]byte, error) {
		calls++
		return nil, errors.New("must not launch")
	})
	good := isolatedCeremonyBridgeArgs(root, "generate", "--issuer", "/store/issuer.json", "--passphrase-file", "/store/passphrase", "--out", "/store/new-output", "--expected-request-sha256", strings.Repeat("a", 64))
	change := func(flag, value string) []string {
		copy := append([]string(nil), good...)
		for i := 0; i+1 < len(copy); i++ {
			if copy[i] == flag {
				copy[i+1] = value
				return copy
			}
		}
		t.Fatal("fixture flag absent", flag)
		return nil
	}
	foreignImage := append([]string(nil), good...)
	foreignImage[19] += "foreign"
	foreignCommand := append([]string(nil), good...)
	foreignCommand[20] = "crl-digest"
	for name, args := range map[string][]string{
		"network":         change("--network", "host"),
		"user":            change("--user", fmt.Sprintf("%d:%d", os.Getuid()+1, os.Getgid())),
		"mount":           change("--mount", "type=bind,src=/,dst=/store"),
		"tmpfs":           change("--tmpfs", "/tmp:rw,exec,size=16m"),
		"foreign-image":   foreignImage,
		"unknown-command": foreignCommand,
		"extra-mount":     append(append([]string(nil), good...), "--mount", "type=bind,src=/,dst=/extra"),
		"unknown-flag":    append(append([]string(nil), good...), "--unreviewed", "value"),
		"duplicate-flag":  append(append([]string(nil), good...), "--issuer", "/store/issuer.json"),
		"missing-value":   append(append([]string(nil), good...), "--parent"),
		"foreign-path":    change("--issuer", "/etc/passwd"),
		"escaping-path":   change("--out", "/store/../foreign"),
		"input-symlink":   change("--issuer", "/store/symlink"),
		"parent-symlink":  change("--issuer", "/store/parent-link/issuer.json"),
		"input-mode":      change("--issuer", "/store/public-mode"),
		"existing-output": change("--out", "/store/existing-output"),
		"invalid-digest":  change("--expected-request-sha256", "not-a-digest"),
	} {
		t.Run(name, func(t *testing.T) {
			if status, _ := callIsolatedCeremonyBridge(t, b, args); status != http.StatusBadRequest {
				t.Fatal("foreign ceremony scope accepted", status)
			}
		})
	}
	if calls != 0 {
		t.Fatal("rejected ceremony reached the native Docker runner")
	}
	if raw, err := os.ReadFile(filepath.Join(root, "existing-output")); err != nil || string(raw) != "original-private-fixture" {
		t.Fatal("original output changed after rejected native ceremony")
	}
}

func TestIsolatedCeremonyBridgePreservesNativeFailureAndCleansOnlyOwnedCID(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprintf("foreign=%t", foreign), func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil || os.Chmod(root, 0700) != nil {
				t.Fatal("private ceremony fixture root unavailable")
			}
			for _, name := range []string{"issuer.json", "passphrase"} {
				if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			id, owner, removed, launches := strings.Repeat("c", 64), "", 0, 0
			run := func(_ context.Context, args ...string) ([]byte, error) {
				switch args[0] {
				case "run":
					launches++
					if args[1] != "--pull=never" {
						t.Fatal("native ceremony may pull an unreviewed image")
					}
					for i, arg := range args {
						if arg == "--cidfile" {
							if err := os.WriteFile(args[i+1], []byte(id), 0600); err != nil {
								t.Fatal(err)
							}
						}
						if strings.HasPrefix(arg, "rtk.test.owner=") {
							owner = strings.TrimPrefix(arg, "rtk.test.owner=")
						}
					}
					return []byte("real-native-failure-marker"), errors.New("native failure")
				case "inspect":
					actualOwner := owner
					if foreign {
						actualOwner += "-foreign"
					}
					return []byte(id + "|" + actualOwner + "|" + isolatedPKINativeImage + "|/app/pkiceremony"), nil
				case "rm":
					removed++
					return nil, nil
				default:
					t.Fatal("unreviewed native Docker action")
					return nil, nil
				}
			}
			b := newIsolatedRegistrarBridge(t, root, isolatedPKINativeImage, strings.Repeat("a", 40), run)
			args := isolatedCeremonyBridgeArgs(root, "generate", "--issuer", "/store/issuer.json", "--passphrase-file", "/store/passphrase", "--out", "/store/new-output", "--expected-request-sha256", strings.Repeat("a", 64))
			status, output := callIsolatedCeremonyBridge(t, b, args)
			wantRemoved := 1
			if foreign {
				wantRemoved = 0
			}
			if status != http.StatusBadGateway || string(output) != "real-native-failure-marker" || launches != 1 || removed != wantRemoved {
				t.Fatal("native failure or owned CID cleanup changed", status, launches, removed)
			}
		})
	}
}

// The actual cached native CLI generates the encrypted Root, signs its CSR and
// a real intermediate CSR, and signs a complete reviewed CRL. Go only verifies
// the resulting signatures; no key, certificate or manifest is synthesized by
// the bridge, and no environment identity or receipt is involved.
func TestIsolatedNativeCeremonyBridgeGenerateSignAndCRL(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_PKI_CEREMONY") != "1" {
		t.Skip("explicit isolated native PKI ceremony check required")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("native ceremony Docker unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, docker, "image", "inspect", "--format", "{{.Id}}|{{.Os}}/{{.Architecture}}", isolatedPKINativeImage).Output()
	if err != nil || strings.TrimSpace(string(raw)) != isolatedPKINativeConfig+"|linux/amd64" {
		t.Fatal("exact cached native ceremony image unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil || os.Chmod(root, 0700) != nil {
		t.Fatal("private native ceremony root unavailable")
	}
	b := newIsolatedRegistrarBridge(t, root, isolatedPKINativeImage, strings.Repeat("a", 40), func(ctx context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, docker, args...).Output()
	})
	write := func(name string, value any) string {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil || os.WriteFile(filepath.Join(root, name), raw, 0600) != nil {
			t.Fatal("private native ceremony metadata write failed")
		}
		return "/store/" + name
	}
	read := func(name string) []byte {
		t.Helper()
		path := filepath.Join(root, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			t.Fatal("native ceremony output is not a real private file")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("native ceremony output unavailable")
		}
		return raw
	}
	run := func(args ...string) {
		t.Helper()
		status, output := callIsolatedCeremonyBridge(t, b, isolatedCeremonyBridgeArgs(root, args...))
		if status != http.StatusOK {
			_ = os.WriteFile(filepath.Join(root, "native-error.private.log"), output, 0600)
			t.Fatal("actual native ceremony command failed", args[0], status)
		}
	}
	parseCertificate := func(raw []byte) *x509.Certificate {
		t.Helper()
		block, rest := pem.Decode(raw)
		if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
			t.Fatal("native ceremony certificate encoding differs")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal("native ceremony certificate invalid")
		}
		return cert
	}
	if err := os.WriteFile(filepath.Join(root, "passphrase"), []byte(strings.Repeat("isolated-ceremony-", 4)), 0600); err != nil {
		t.Fatal(err)
	}
	const rootID = "7cc50ac1-5594-45cb-9375-48ee488d6aad"
	request := environmentCreateIssuerRequest{Environment: "dev", Domain: "service", Kind: "root"}
	issuer := map[string]any{"issuer_id": rootID, "issuer_version": 1, "environment": "dev", "trust_domain": "service", "kind": "root", "signer_provider": "offline", "status": "approved"}
	issuerPath := write("root.json", issuer)
	generate := []string{"generate", "--issuer", issuerPath, "--passphrase-file", "/store/passphrase", "--out", "/store/root-key", "--expected-request-sha256", deploymentplan.Digest(request)}
	run(generate...)
	keyBefore := read("root-key/ca-key.encrypted.pem")
	block, _ := pem.Decode(keyBefore)
	if block == nil || block.Type != "ENCRYPTED PRIVATE KEY" {
		t.Fatal("native ceremony did not generate an encrypted Root key")
	}
	csrPEM := read("root-key/csr.pem")
	block, _ = pem.Decode(csrPEM)
	if block == nil {
		t.Fatal("native Root CSR absent")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		t.Fatal("native Root CSR signature invalid")
	}
	issuer["status"], issuer["csr_pem"] = "provisioning", string(csrPEM)
	issuerPath = write("root.json", issuer)
	csrHash := sha256.Sum256(csr.Raw)
	run("sign", "--issuer", issuerPath, "--key", "/store/root-key/ca-key.encrypted.pem", "--passphrase-file", "/store/passphrase", "--out", "/store/root-signed", "--expected-request-sha256", deploymentplan.Digest(request), "--expected-csr-sha256", hex.EncodeToString(csrHash[:]))
	certificatePEM := read("root-signed/certificate.pem")
	certificate := parseCertificate(certificatePEM)
	if !certificate.IsCA || certificate.CheckSignatureFrom(certificate) != nil || !bytes.Equal(read("root-signed/chain.pem"), certificatePEM) {
		t.Fatal("native Root did not self-sign its original CSR")
	}
	fingerprint := sha256.Sum256(certificate.Raw)
	issuer["status"], issuer["certificate_pem"], issuer["chain_pem"] = "active", string(certificatePEM), string(certificatePEM)
	issuer["certificate_fingerprint_sha256"] = hex.EncodeToString(fingerprint[:])
	issuer["not_before"], issuer["not_after"] = certificate.NotBefore, certificate.NotAfter
	parentPath := write("root.json", issuer)
	childKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	childDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "native isolated Service intermediate"}}, childKey)
	if err != nil {
		t.Fatal(err)
	}
	childRequest := environmentCreateIssuerRequest{ServerDNSNames: []string{"controller.internal.example"}, ServiceClientIDs: []string{"service:account-manager"}, Environment: "dev", Domain: "service", Kind: "intermediate", ParentID: rootID}
	child := map[string]any{"issuer_id": "07520206-d61c-48cc-9370-96b3ecabf373", "issuer_version": 1, "environment": "dev", "trust_domain": "service", "kind": "intermediate", "parent_issuer_id": rootID, "signer_provider": "openbao", "status": "provisioning", "server_dns_names": childRequest.ServerDNSNames, "service_client_ids": childRequest.ServiceClientIDs, "csr_pem": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: childDER}))}
	childPath := write("child.json", child)
	childHash := sha256.Sum256(childDER)
	run("sign", "--issuer", childPath, "--parent", parentPath, "--key", "/store/root-key/ca-key.encrypted.pem", "--passphrase-file", "/store/passphrase", "--expected-request-sha256", deploymentplan.Digest(childRequest), "--expected-parent-sha256", hex.EncodeToString(fingerprint[:]), "--expected-csr-sha256", hex.EncodeToString(childHash[:]), "--out", "/store/child-signed")
	childPEM := read("child-signed/certificate.pem")
	childCertificate := parseCertificate(childPEM)
	if !childCertificate.IsCA || childCertificate.CheckSignatureFrom(certificate) != nil || !bytes.Equal(read("child-signed/chain.pem"), append(append([]byte(nil), childPEM...), certificatePEM...)) {
		t.Fatal("native intermediate did not preserve its original parent chain")
	}
	now := time.Now().UTC().Truncate(time.Second)
	crlRequest := createRootCRLRequest{IssuerID: rootID, Fingerprint: hex.EncodeToString(fingerprint[:]), Number: "1", ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(24 * time.Hour), Entries: []createRootCRLRevocation{{Serial: childCertificate.SerialNumber.Text(16), RevokedAt: now.Add(-2 * time.Minute), Reason: 1}}}
	crlPath := write("crl.json", crlRequest)
	run("crl", "--issuer", parentPath, "--crl-request", crlPath, "--key", "/store/root-key/ca-key.encrypted.pem", "--passphrase-file", "/store/passphrase", "--expected-request-sha256", deploymentplan.Digest(crlRequest), "--out", "/store/root-crl")
	block, _ = pem.Decode(read("root-crl/revocations.pem"))
	if block == nil || block.Type != "X509 CRL" {
		t.Fatal("native CRL encoding invalid")
	}
	crl, err := x509.ParseRevocationList(block.Bytes)
	if err != nil || crl.CheckSignatureFrom(certificate) != nil || crl.Number.String() != "1" || len(crl.RevokedCertificateEntries) != 1 || crl.RevokedCertificateEntries[0].SerialNumber.Cmp(childCertificate.SerialNumber) != 0 || crl.RevokedCertificateEntries[0].ReasonCode != 1 {
		t.Fatal("native CRL signature or reviewed complete revocation manifest differs")
	}
	for _, name := range []string{"root-key/public-manifest.json", "root-signed/public-manifest.json", "child-signed/public-manifest.json", "root-crl/public-manifest.json"} {
		if !json.Valid(read(name)) {
			t.Fatal("actual native ceremony manifest invalid")
		}
	}
	if status, _ := callIsolatedCeremonyBridge(t, b, isolatedCeremonyBridgeArgs(root, generate...)); status != http.StatusBadRequest || !bytes.Equal(keyBefore, read("root-key/ca-key.encrypted.pem")) {
		t.Fatal("retry replaced the original encrypted custody output")
	}
	badDigest := []string{"generate", "--issuer", issuerPath, "--passphrase-file", "/store/passphrase", "--out", "/store/rejected-output", "--expected-request-sha256", strings.Repeat("0", 64)}
	status, output := callIsolatedCeremonyBridge(t, b, isolatedCeremonyBridgeArgs(root, badDigest...))
	if status != http.StatusBadGateway || !bytes.Contains(output, []byte("approved request digest does not match")) {
		t.Fatal("native request-digest failure was hidden or bypassed", status)
	}
	if _, err := os.Lstat(filepath.Join(root, "rejected-output")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unapproved native request wrote an output")
	}
}
