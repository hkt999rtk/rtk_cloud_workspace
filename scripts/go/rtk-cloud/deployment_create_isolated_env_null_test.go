package main

import (
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedRenderedEnvironmentMatchesKubernetesNulls(t *testing.T) {
	objects := map[string]deploymentplan.Object{"Secret/ns/s": {"kind": "Secret", "stringData": deploymentplan.Object{"key": "resolved"}}}
	cases := []struct {
		name  string
		entry deploymentplan.Object
		want  string
		valid bool
	}{
		{"null valueFrom", deploymentplan.Object{"name": "A", "value": "literal", "valueFrom": nil}, "literal", true},
		{"null value with Secret", deploymentplan.Object{"name": "A", "value": nil, "valueFrom": deploymentplan.Object{"secretKeyRef": deploymentplan.Object{"name": "s", "key": "key"}}}, "resolved", true},
		{"empty default with Secret", deploymentplan.Object{"name": "A", "value": "", "valueFrom": deploymentplan.Object{"secretKeyRef": deploymentplan.Object{"name": "s", "key": "key"}}}, "resolved", true},
		{"name only", deploymentplan.Object{"name": "A"}, "", true},
		{"conflicting nonempty value and source", deploymentplan.Object{"name": "A", "value": "literal", "valueFrom": deploymentplan.Object{"secretKeyRef": deploymentplan.Object{"name": "s", "key": "key"}}}, "", false},
		{"unknown field", deploymentplan.Object{"name": "A", "value": "literal", "extra": "x"}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := deploymentplan.Digest(tc.entry)
			container := deploymentplan.Object{"env": []any{tc.entry}}
			got, err := isolatedDeploymentEnvironment(container, "ns", "pod", "127.0.0.1", objects, "original-uid")
			if deploymentplan.Digest(tc.entry) != original {
				t.Fatal("environment normalization changed the original selected Pod")
			}
			if tc.valid && (err != nil || got["A"] != tc.want) || !tc.valid && err == nil {
				t.Fatalf("valid=%t, value=%q, error=%v", tc.valid, got["A"], err)
			}
		})
	}
}
