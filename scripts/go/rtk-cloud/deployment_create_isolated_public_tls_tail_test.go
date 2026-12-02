package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Exercise actual ACME/JWS/CSR/publication and DNS propagation against one
// explicit external provider inventory, without public network access.
func TestIsolatedPublicTLSTailUsesQualifiedHostsAndSameDNS(t *testing.T) {
	workspace := writeDeploymentFixture(t, "dev", "lke")
	selected, err := resolveDeploymentConfig(workspace, "dev", filepath.Join(workspace, "cloud_env/dev"))
	if err != nil {
		t.Fatal("maintained selected public TLS configuration unavailable", err)
	}
	cfg, store, execution, definitions, plan, ops, server, backend, apply := publicTLSProtocolFixture(t, selected)
	if len(plan.Hosts) < 5 {
		t.Fatal("maintained public consumer catalog is incomplete")
	}
	// Match the shell fixture's directory, which starts before qualification.
	server.hosts, server.dns = nil, nil
	bin := t.TempDir()
	if os.Chmod(bin, 0700) != nil {
		t.Fatal("private public TLS transport unavailable")
	}
	// Fail closed before DNS support is installed; never invoke host public DNS.
	if os.WriteFile(filepath.Join(bin, "dig"), []byte("#!/bin/sh\nexit 73\n"), 0700) != nil {
		t.Fatal("isolated DNS executable unavailable")
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	repo, revision, primary := "hkt999rtk/rtk_video_cloud", strings.Repeat("a", 40), "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api"
	ci := installIsolatedPublicationDNS(t, bin, "example.test", []isolatedPublicationInput{{Repository: repo, Revision: revision, Primary: primary, RunID: 77, Attempt: 1, Images: map[string]string{primary: "sha256:" + strings.Repeat("1", 64)}}}, nil)
	ops.DNS = func(deploymentConfig, map[string]string) (dnsAdapter, dnsAdapterContext, error) {
		return &goDaddyDNSAdapter{client: ci.dns.Client(), key: "isolated-dns-key", secret: "isolated-dns-secret", apiRoot: ci.dns.URL}, dnsAdapterContext{RootDomain: "example.test", Values: map[string]string{"CLOUD_ENV_NAME": "dev", "DNS_RECORD_TTL": "600", "DNS_PROPAGATION_TIMEOUT_SECONDS": "10", "DNS_PROPAGATION_INTERVAL_SECONDS": "1"}}, nil
	}
	if err := ci.bindPublicTLSACME(server, plan); err != nil {
		t.Fatal("qualified isolated ACME binding unavailable", err)
	}
	t.Setenv("RTK_CLOUD_GODADDY_API_ROOT", ci.dns.URL)
	ops.WaitDNS01Set = waitPublicTLSDNS01
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := executeEnvironmentPublicTLSWithOps(ctx, cfg, store, execution, plan, apply, ops); err != nil {
		t.Fatal("isolated public TLS order/finalization did not complete", err)
	}
	if server.accounts != 1 || server.orders != 1 || server.finalizes != 1 || backend.writes[plan.SecretID] != 1 {
		t.Fatal("public TLS did not issue and publish one original child")
	}
	var propagation environmentPublicTLSDNSPropagation
	if err := publicTLSReadJSON(store, filepath.Join(publicTLSBase(plan), "propagation.json"), &propagation); err != nil || len(propagation.Nameservers) != 2 || propagation.ReadyAfter.Before(propagation.ConvergedAt.Add(time.Second)) {
		t.Fatal("actual DNS propagation barrier was not retained", err)
	}
	var keys environmentPublicTLSKeys
	if err := publicTLSReadJSON(store, filepath.Join(publicTLSBase(plan), "keys.json"), &keys); err != nil {
		t.Fatal(err)
	}
	original := deploymentplan.Digest(keys)
	csr, err := base64.StdEncoding.DecodeString(keys.CSR)
	if err != nil || !bytes.Equal(server.csr, csr) {
		t.Fatal("ACME finalization did not sign the original CSR")
	}
	if err := executeEnvironmentPublicTLSWithOps(ctx, cfg, store, execution, plan, apply, ops); err != nil {
		t.Fatal("original public TLS child did not resume", err)
	}
	var after environmentPublicTLSKeys
	if err := publicTLSReadJSON(store, filepath.Join(publicTLSBase(plan), "keys.json"), &after); err != nil || deploymentplan.Digest(after) != original || server.orders != 1 || server.finalizes != 1 || backend.writes[plan.SecretID] != 1 {
		t.Fatal("resume replaced original order/key/publication", err)
	}
	resolved, err := resolveEnvironmentPublicTLSDefinitions(store, plan, definitions)
	if err != nil || deploymentplan.ID(resolved[len(resolved)-1].Object) != plan.SecretID || !resolved[len(resolved)-1].Retain {
		t.Fatal("post-public TLS mount did not retain original Secret", err)
	}
	ci.mu.Lock()
	views := append([]string(nil), ci.requests...)
	ci.mu.Unlock()
	for _, server := range []string{"8.8.8.8", "1.1.1.1", "9.9.9.9"} {
		if !slices.Contains(views, "DNS NS false "+server) || !slices.Contains(views, "DNS TXT false "+server) {
			t.Fatal("maintained independent recursive DNS views were not queried")
		}
	}
	for _, server := range []string{"ns1.example.test", "ns2.example.test"} {
		if !slices.Contains(views, "DNS SOA true "+server) || !slices.Contains(views, "DNS TXT true "+server) {
			t.Fatal("maintained authoritative DNS and SOA views were not queried")
		}
	}
	for _, host := range plan.Hosts {
		ci.mu.Lock()
		records := append([]map[string]any(nil), ci.records["TXT/"+dnsRecordName(plan.RootDomain, "_acme-challenge."+host)]...)
		ci.mu.Unlock()
		values := []string{}
		for _, record := range records {
			if value, ok := record["data"].(string); ok {
				values = append(values, value)
			}
		}
		if !slices.Equal(values, []string{"unrelated-original-txt"}) {
			t.Fatal("cleanup changed unrelated TXT or left owned challenge")
		}
	}
}
