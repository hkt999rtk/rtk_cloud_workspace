package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

type initialPKIRetryTransport func(*http.Request) (*http.Response, error)

func (f initialPKIRetryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInitialPKIRetriesOnlySafeTransientRequests(t *testing.T) {
	for _, tc := range []struct {
		name, method, fault string
		auth                bool
		calls               int
		failure             bool
	}{
		{"read-eof", "GET", "eof", false, 2, false},
		{"read-unavailable", "GET", "503", false, 2, false},
		{"login-eof", "POST", "eof", true, 2, false},
		{"login-unavailable", "POST", "503", true, 2, false},
		{"read-rate-limited", "GET", "429", false, 2, false},
		{"read-partial-response", "GET", "body-eof", false, 2, false},
		{"read-bounded", "GET", "always-eof", false, deploymentReadMaxAttempts, true},
		{"read-canceled", "GET", "canceled", false, 1, true},
		{"mutation-eof", "POST", "eof", false, 1, true},
		{"mutation-partial-response", "POST", "body-eof", false, 1, true},
		{"mutation-unavailable", "POST", "503", false, 1, true},
		{"read-unauthorized", "GET", "401", false, 1, true},
		{"read-forbidden", "GET", "403", false, 1, true},
		{"read-owner-changed", "GET", "owner", false, 1, true},
		{"read-invalid-public-record", "GET", "invalid", false, 1, true},
		{"login-wrong-identity", "POST", "wrong-user", true, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const user = "11111111-1111-4111-8111-111111111111"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			client := &http.Client{Transport: initialPKIRetryTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if tc.fault == "canceled" {
					cancel()
					return nil, io.EOF
				}
				if r.Method != tc.method {
					t.Fatal("request method changed")
				}
				if r.Body != nil {
					defer r.Body.Close()
				}
				if !tc.auth && tc.method == "POST" && r.Header.Get("Idempotency-Key") != "original-operation" {
					t.Fatal("operation key changed")
				}
				if tc.fault == "always-eof" || calls == 1 && tc.fault == "eof" {
					return nil, fmt.Errorf("private-transport-canary: %w", io.EOF)
				}
				if tc.fault == "owner" {
					return nil, &deploymentplan.Blocker{ID: "deployment.ownership", Cause: "original owner changed"}
				}
				code, body := 200, `{"issuer_id":"`+user+`","environment":"dev"}`
				if tc.auth {
					body = `{"user":{"id":"` + user + `","email":"original@example.test"},"tokens":{"access_token":"isolated-token"}}`
				}
				if calls == 1 {
					switch tc.fault {
					case "503":
						code = 503
					case "429":
						code = 429
					case "401":
						code = 401
					case "403":
						code = 403
					case "invalid":
						body = `{`
					case "wrong-user":
						body = strings.ReplaceAll(body, user, "22222222-2222-4222-8222-222222222222")
					}
				}
				var response io.ReadCloser = io.NopCloser(strings.NewReader(body))
				if calls == 1 && tc.fault == "body-eof" {
					response = io.NopCloser(initialPKIRetryBrokenReader{})
				}
				return &http.Response{StatusCode: code, Header: http.Header{}, Body: response}, nil
			})}
			c, err := newEnvironmentCreatePKIClient("http://127.0.0.1:18444", client, "dev", user)
			if err != nil {
				t.Fatal(err)
			}
			if tc.auth {
				_, err = c.Authenticate(ctx, "original@example.test", "isolated-password")
			} else if tc.method == "GET" {
				_, err = c.ReadIssuer(ctx, user)
			} else {
				err = c.call(ctx, "POST", "/v1/platform/pki/operations/"+user+"/authorize", "original-operation", map[string]string{"request_sha256": "same-request"}, nil)
			}
			if (err != nil) != tc.failure || calls != tc.calls {
				t.Fatalf("incorrect safe retry/outcome: calls=%d error=%v", calls, err)
			}
			if err != nil && strings.Contains(err.Error(), "private-transport-canary") {
				t.Fatal("private transport error escaped")
			}
			if tc.fault == "always-eof" {
				var blocker *deploymentplan.Blocker
				if !errors.As(err, &blocker) || blocker.ID != "deployment.bootstrap.pki" {
					t.Fatal("safe transport failure lost its public check ID")
				}
			}
		})
	}
}

type initialPKIRetryBrokenReader struct{}

func (initialPKIRetryBrokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// A native trust update may reject both immediate reads before its next sweep.
// Follow the same original read across that window; never replay a mutation.
func TestInitialPKIReadRecoveryKeepsOriginalDeadlineAndOwner(t *testing.T) {
	for _, mode := range []string{"trust-window", "mixed-trust-window", "unavailable", "cancelled", "changed-owner"} {
		t.Run(mode, func(t *testing.T) {
			f := newProductProtocolFixture(t, true)
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			defer cancel()
			calls := 0
			var available time.Time
			client := &http.Client{Transport: initialPKIRetryTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.Path != "/v1/platform/pki/issuers/original/crl" || r.Header.Get("Authorization") != "Bearer original-token" {
					t.Fatal("original CRL read changed")
				}
				if available.IsZero() {
					available = time.Now().Add(10 * time.Second)
				}
				if mode == "cancelled" {
					cancel()
				}
				if mode == "changed-owner" {
					f.e.Journal.OwnerToken = "foreign-owner"
				}
				code, body := http.StatusServiceUnavailable, "managed service unavailable\n"
				if mode == "mixed-trust-window" && calls == 1 {
					code, body = http.StatusForbidden, "Service identity denied\n"
				} else if mode != "unavailable" && (mode != "mixed-trust-window" || calls >= 3) && !time.Now().Before(available) {
					code, body = http.StatusOK, `{}`
				}
				return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			c, err := newEnvironmentCreatePKIClient("http://127.0.0.1:18444", client, "dev", f.runtime.PKIClient.OperatorID)
			if err != nil {
				t.Fatal(err)
			}
			c.Execution, c.token = f.e, "original-token"
			err = c.call(ctx, http.MethodGet, "/v1/platform/pki/issuers/original/crl", "", nil, nil)
			switch mode {
			case "trust-window":
				if err != nil || calls != 2 {
					t.Fatal("original read did not span native trust sweep", err, calls)
				}
			case "mixed-trust-window":
				if err != nil || calls != 3 {
					t.Fatal("mixed original read recovery stopped early", err, calls)
				}
			case "unavailable":
				if err == nil || calls != deploymentReadMaxAttempts {
					t.Fatal("unavailable original read was not bounded", err, calls)
				}
			default:
				if err == nil || calls != 1 {
					t.Fatal("cancelled or foreign execution repeated read", err, calls)
				}
			}
		})
	}
}
