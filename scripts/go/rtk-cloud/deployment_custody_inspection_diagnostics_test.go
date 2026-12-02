package main

import (
	"errors"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"strings"
	"testing"
)

func TestCustodyPodListDiagnosticsAreDistinctAndSanitized(t *testing.T) {
	for _, tc := range []struct {
		name   string
		input  []byte
		source error
		want   string
	}{
		{"timeout", nil, &deploymentRuntimeError{"KUBE_TIMEOUT", "private-diagnostic-secret"}, "KUBE_TIMEOUT"},
		{"invalid", []byte("private-diagnostic-secret"), nil, "invalid response"},
		{"multiple", []byte(`{"items":[{},{}]}`), nil, "multiple original Pods"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeCustodyHelperPods(tc.input, tc.source)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-diagnostic-secret") {
				t.Fatalf("unsafely classified custody Pod list: %v", err)
			}
			if tc.name == "timeout" {
				var c interface{ CheckCode() string }
				if !errors.As(err, &c) || c.CheckCode() != "KUBE_TIMEOUT" {
					t.Fatalf("timeout class lost: %v", err)
				}
			}
		})
	}
	if pods, err := decodeCustodyHelperPods([]byte(`{"items":[]}`), nil); err != nil || len(pods) != 0 {
		t.Fatalf("empty list must remain pending: %v", err)
	}
	if pods, err := decodeCustodyHelperPods([]byte(`{"items":[{"kind":"Pod"}]}`), nil); err != nil || len(pods) != 1 {
		t.Fatalf("unique Pod rejected: %v", err)
	}
}

func TestCustodyCRLReadDiagnosticsShowOnlySafeStage(t *testing.T) {
	source := &deploymentRuntimeError{"KUBE_TIMEOUT", "private-diagnostic-secret"}
	for _, stage := range []string{"consumer-discovery", "committed-readback", "running-projection"} {
		err := custodyCRLReadFailure(&custodyCRLStageError{stage: stage, cause: source})
		var code interface{ CheckCode() string }
		if err == nil || !strings.Contains(err.Error(), stage) || strings.Contains(err.Error(), "private-diagnostic-secret") || !errors.As(err, &code) || code.CheckCode() != "KUBE_TIMEOUT" {
			t.Fatalf("unsafe or missing CRL stage %s: %v", stage, err)
		}
	}
	err := custodyCRLReadFailure(errors.New("private-diagnostic-secret"))
	if err == nil || strings.Contains(err.Error(), "private-diagnostic-secret") {
		t.Fatalf("raw CRL error leaked: %v", err)
	}
}

// Public diagnostics classify only known helper failures and never echo arbitrary causes.
func TestCustodyCRLReadDiagnosticsClassifyKnownHelperFailures(t *testing.T) {
	for _, tc := range []struct{ cause, want string }{
		{"native custody helper Pod allocation exceeded selected deadline", "helper-allocation"},
		{"native public custody helper did not become ready", "helper-not-ready"},
		{"native custody helper returned no bounded public proof", "helper-operation"},
		{"private-diagnostic-secret", ""},
	} {
		source := &deploymentplan.Blocker{ID: "deployment.pki.custody-inspection", Cause: tc.cause}
		err := custodyCRLReadFailure(&custodyCRLStageError{stage: "committed-readback", cause: source})
		if err == nil || (tc.want != "" && !strings.Contains(err.Error(), tc.want)) || strings.Contains(err.Error(), "private-diagnostic-secret") {
			t.Fatalf("unsafe or missing helper classification for %q: %v", tc.want, err)
		}
	}
}
