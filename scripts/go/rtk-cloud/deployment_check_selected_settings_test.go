package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestDeploymentHealthSecretChecksUseSelectedEnvironmentSettings(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			foreign := t.TempDir()
			if err := os.MkdirAll(filepath.Join(foreign, "cloud_env", "staging"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(foreign, "cloud_env", "staging", "environment.env"), []byte(fmt.Sprintf("SUPPORT_TICKETS_ENABLED=%t\n", !enabled)), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("RTK_CLOUD_WORKSPACE", foreign)
			deps, _ := facadeFixture(t, true)
			resolve := deps.resolve
			deps.resolve = func(workspace, environment, root string) (deploymentConfig, error) {
				cfg, err := resolve(workspace, environment, root)
				cfg.Values = map[string]string{"SUPPORT_TICKETS_ENABLED": fmt.Sprint(enabled)}
				cfg.AdapterResolved = map[string]string{"LKE_BILLING_BACKUP_ENABLED": fmt.Sprint(enabled)}
				return cfg, err
			}
			deps.local = func(store secretStore) error {
				if got := supportSecretRequired(store, "zammad-postgres-password"); got != enabled {
					t.Errorf("support setting = %t, want %t", got, enabled)
				}
				flags, err := billingLifecycleStoreFlags(store)
				if err != nil || flags.Backup != enabled {
					t.Errorf("backup setting = %+v, want %t: %v", flags, enabled, err)
				}
				return nil
			}
			if err := runDeploymentCheckWithDependencies(context.Background(), []string{"--environment", "staging", "--read-only"}, io.Discard, io.Discard, deps); err != nil {
				t.Fatal(err)
			}
		})
	}
}
