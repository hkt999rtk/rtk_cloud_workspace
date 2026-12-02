package main

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// These exact native listener responses precede handler dispatch. A second
// request must retain the original body, key and execution owner.
func TestCreatePKITrustRejectionPreservesOriginalRequest(t *testing.T) {
	for _, rejection := range []string{"Service identity denied\n", "management identity denied\n"} {
		t.Run(strings.TrimSpace(rejection), func(t *testing.T) {
			f := newProductProtocolFixture(t, true)
			calls, mutations := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/platform/pki/operations" || r.Header.Get("Idempotency-Key") != "original-intent" || string(body) != `{"original":"body"}` {
					t.Error("original request changed")
				}
				if calls == 1 {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, rejection)
					return
				}
				mutations++
				_, _ = io.WriteString(w, `{}`)
			}))
			defer server.Close()
			client, err := newEnvironmentCreatePKIClient(server.URL, server.Client(), "dev", f.runtime.PKIClient.OperatorID)
			if err != nil {
				t.Fatal(err)
			}
			client.Execution = f.e
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			if err := client.call(ctx, http.MethodPost, "/v1/platform/pki/operations", "original-intent", map[string]string{"original": "body"}, nil); err != nil || calls != 2 || mutations != 1 {
				t.Fatal("known pre-dispatch rejection did not resume exact original request", err, calls, mutations)
			}
		})
	}
}

func TestCreatePKITrustRejectionNeverReplaysUnknownMutation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		truncated  bool
	}{
		{"ordinary-denial", "pki authorization denied\n", 403, false},
		{"json-denial", `{"code":"pki_denied","message":"Service identity denied"}`, 403, false},
		{"prefix", "Service identity denied\nPRIVATE_SENTINEL", 403, false},
		{"oversize", "Service identity denied\n" + strings.Repeat("x", 8192), 403, false},
		{"truncated", "Service identity denied\n", 403, true},
		{"uncertain-server", "Service identity denied\n", 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if tc.truncated {
					w.Header().Set("Content-Length", "100")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client, err := newEnvironmentCreatePKIClient(server.URL, server.Client(), "dev", "")
			if err != nil {
				t.Fatal(err)
			}
			err = client.call(t.Context(), http.MethodPost, "/v1/platform/pki/operations", "same-intent", nil, nil)
			if err == nil || calls != 1 || strings.Contains(err.Error(), "PRIVATE_SENTINEL") {
				t.Fatal("unknown rejection replayed or leaked response", err, calls)
			}
		})
	}
}

func TestCreatePKITrustRejectionChecksCancellationAndOriginalOwner(t *testing.T) {
	for _, mode := range []string{"cancelled", "changed-owner"} {
		t.Run(mode, func(t *testing.T) {
			f := newProductProtocolFixture(t, true)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if mode == "cancelled" {
					cancel()
				} else {
					f.e.Journal.OwnerToken = "foreign-owner"
				}
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "Service identity denied\n")
			}))
			defer server.Close()
			client, err := newEnvironmentCreatePKIClient(server.URL, server.Client(), "dev", f.runtime.PKIClient.OperatorID)
			if err != nil {
				t.Fatal(err)
			}
			client.Execution = f.e
			if err := client.call(ctx, http.MethodPost, "/v1/platform/pki/operations", "same-intent", nil, nil); err == nil || calls != 1 {
				t.Fatal("cancelled or foreign execution retried", err, calls)
			}
		})
	}
}

// A signed current CRL is useful only if it covers the exact original leaf.
func TestCreateFinalizerRevocationRequiresOriginalCoveringCRL(t *testing.T) {
	f := newProductProtocolFixture(t, true)
	f.issue("service:deployment-bootstrap")
	leafBlock, _ := pem.Decode([]byte(f.bootstrap["bootstrap.crt"]))
	leaf, err := x509.ParseCertificate(leafBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	certificate := productPEM("CERTIFICATE", leafBlock.Bytes)
	fingerprint := environmentPreflightBytesSHA256(leafBlock.Bytes)
	s := environmentCreateServiceCeremony{Intermediate: f.next}
	now := time.Now().UTC().Truncate(time.Second)
	makeCRL := func(include bool) environmentCreateFinalizationCRL {
		entries := []x509.RevocationListEntry{}
		if include {
			entries = append(entries, x509.RevocationListEntry{SerialNumber: leaf.SerialNumber, RevocationTime: now.Add(-time.Minute)})
		}
		der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{Number: big.NewInt(7), ThisUpdate: now.Add(-time.Minute), NextUpdate: now.Add(time.Hour), RevokedCertificateEntries: entries}, f.ica, f.icaKey)
		if err != nil {
			t.Fatal(err)
		}
		return environmentCreateFinalizationCRL{Issuer: f.next.ID, Digest: environmentPreflightBytesSHA256(der), Number: "7", PEM: productPEM("X509 CRL", der), This: now.Add(-time.Minute), Next: now.Add(time.Hour)}
	}
	original := makeCRL(true)
	if !environmentCreateFinalizationCRLCovers(s, fingerprint, certificate, original) {
		t.Fatal("original signed revocation rejected")
	}
	for _, mode := range []string{"missing-serial", "foreign-issuer", "wrong-digest", "wrong-number", "wrong-times", "wrong-fingerprint", "malformed-leaf", "extra-leaf", "damaged-signature"} {
		t.Run(mode, func(t *testing.T) {
			crl, fp, cert := original, fingerprint, certificate
			switch mode {
			case "missing-serial":
				crl = makeCRL(false)
			case "foreign-issuer":
				crl.Issuer = "99999999-9999-4999-8999-999999999999"
			case "wrong-digest":
				crl.Digest = strings.Repeat("0", 64)
			case "wrong-number":
				crl.Number = "8"
			case "wrong-times":
				crl.Next = now.Add(2 * time.Hour)
			case "wrong-fingerprint":
				fp = strings.Repeat("0", 64)
			case "malformed-leaf":
				cert = "PRIVATE_SENTINEL"
			case "extra-leaf":
				cert += certificate
			case "damaged-signature":
				block, _ := pem.Decode([]byte(crl.PEM))
				block.Bytes[len(block.Bytes)-1] ^= 1
				crl.PEM = productPEM("X509 CRL", block.Bytes)
				crl.Digest = environmentPreflightBytesSHA256(block.Bytes)
			}
			if environmentCreateFinalizationCRLCovers(s, fp, cert, crl) {
				t.Fatal("unproven revocation permitted continuation")
			}
		})
	}
}
