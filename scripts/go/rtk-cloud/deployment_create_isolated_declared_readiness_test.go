package main

import (
	"errors"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedAccountReadinessUsesOnlyDeclaredProbes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared bool
		wantErr  bool
	}{
		{name: "no declared readiness", declared: false, wantErr: false},
		{name: "declared failing readiness", declared: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, g, _ := isolatedNativeCurrentObservationFixture(t, false)
			c := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])[0])
			c["image"] = isolatedAccountNativeImage
			delete(c, "command")
			if tc.declared {
				c["readinessProbe"] = deploymentplan.Object{"httpGet": deploymentplan.Object{"path": "/ready", "port": float64(8080)}}
			}
			// An unavailable target makes any actual network probe fail. A Pod
			// without a declared probe must not invent one merely for its image.
			delete(g.Targets, 8080)
			m.mu.Lock()
			err := m.verifyCapturedNativeProbes(t.Context(), g)
			m.mu.Unlock()
			if (err != nil) != tc.wantErr {
				t.Fatalf("declared=%v: unexpected readiness result: %v", tc.declared, err)
			}
		})
	}
}

func TestIsolatedNativeProbeFailureIdentifiesUnavailableDeclaredTCP(t *testing.T) {
	m, g, _ := isolatedNativeCurrentObservationFixture(t, false)
	c := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])[0])
	err := m.probe(t.Context(), g, c, deploymentplan.Object{"tcpSocket": deploymentplan.Object{"port": float64(12345)}})
	if !errors.Is(err, errIsolatedNativeProbeNotReady) {
		t.Fatalf("probe failure classification lost: %v", err)
	}
	if got := isolatedNativeReadinessReason(err); got != "declared TCP target unavailable" {
		t.Fatalf("unhelpful readiness reason: %q", got)
	}
}
