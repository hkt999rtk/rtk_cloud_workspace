package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestCreateFailureReportsAllSafeDependencyIDs(t *testing.T) {
	ids := []string{
		"ConfigMap/video-cloud-dev-account-manager/kube-root-ca.crt",
		"ConfigMap/video-cloud-dev-secrets/kube-root-ca.crt",
		"ConfigMap/video-cloud-dev-video-cloud/kube-root-ca.crt",
	}
	var many []string
	for i := 0; i < 1400; i++ {
		many = append(many, fmt.Sprintf("ConfigMap/video-cloud-dev-video-cloud/consumer-%03d", i))
	}
	for _, tc := range []struct {
		name, resource string
		safe           bool
	}{
		{"single", ids[0], true},
		{"all-missing-namespaces", strings.Join(ids, ","), true},
		{"long-safe-list", strings.Join(many[:20], ","), true},
		{"private-path", "/private/tmp/PRIVATE_SENTINEL", false},
		{"mixed-private-path", ids[0] + ",/private/tmp/PRIVATE_SENTINEL", false},
		{"mixed-unknown-kind", ids[0] + ",PRIVATE_SENTINEL/ns/name", false},
		{"mixed-control", ids[0] + ",Secret/ns/PRIVATE_SENTINEL\n", false},
		{"empty-item", ids[0] + ",", false},
		{"oversized", strings.Join(many, ","), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := unifiedDeploymentReport{Environment: "dev", Operation: "create", Decision: "NO-GO"}
			var out, diagnostics bytes.Buffer
			err := emitEnvironmentCreateFailure(&out, &diagnostics, unifiedDeploymentOptions{}, &report, &deploymentplan.Blocker{
				ID: "deployment.dependency.missing", Resource: tc.resource,
				Cause: "required lifecycle dependencies are absent", Next: "verify every listed original producer",
			})
			if err == nil || len(report.Gates) != 1 || !strings.Contains(out.String(), "completed=false") {
				t.Fatal("dependency failure lost its original status", err, out.String())
			}
			if tc.safe {
				if report.Gates[0].Resource != tc.resource || !strings.Contains(out.String(), "  resource: "+tc.resource+"\n") {
					t.Fatal("safe dependency IDs disappeared from report or human log", out.String())
				}
			} else if report.Gates[0].Resource != "" || strings.Contains(out.String(), "  resource:") || strings.Contains(out.String(), "PRIVATE_SENTINEL") {
				t.Fatal("unsafe dependency text escaped diagnostic filtering")
			}
		})
	}
}
