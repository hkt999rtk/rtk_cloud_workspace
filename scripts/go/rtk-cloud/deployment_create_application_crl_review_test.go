package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestApplicationResumeCRLReadiness(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			item, _, now := maintenanceFixture(t, env, time.Now().UTC().Truncate(time.Second).Add(2*time.Hour))
			i, record := item.Issuer, item.Snapshot.Prior
			checked := func(r createRootCRLRecord, until time.Time) (*applicationCRLs, error) {
				return checkApplicationCRLs(env, []environmentCreateRegisteredIssuer{i}, []createRootCRLRecord{r}, now, until)
			}
			valid, err := checked(record, now.Add(time.Hour))
			if err != nil || valid.digests[i.ID] != record.Digest {
				t.Fatal(err)
			}
			for _, s := range []int64{171, 172} {
				err := valid.checkCertificate(i.ID, &x509.Certificate{SerialNumber: big.NewInt(s)})
				if (err != nil) != (s == 171) {
					t.Fatal("wrong revocation decision", s, err)
				}
			}
			if _, err := checked(record, record.NextUpdate); err == nil {
				t.Fatal("accepted boundary")
			}
			r := record
			r.PEM = "malformed"
			if _, err := checked(r, now.Add(time.Hour)); err == nil {
				t.Fatal("malformed")
			}
			r = record
			r.Digest = strings.Repeat("f", 64)
			if _, err := checked(r, now.Add(time.Hour)); err == nil {
				t.Fatal("substitution")
			}
			r = record
			r.IssuerID = "foreign"
			if _, err := checked(r, now.Add(time.Hour)); err == nil {
				t.Fatal("foreign")
			}
			orig := i.Environment
			i.Environment = "prod"
			if _, err := checked(record, now.Add(time.Hour)); err == nil {
				t.Fatal("other target")
			}
			i.Environment = orig
			if _, err := checkApplicationCRLs(env, []environmentCreateRegisteredIssuer{i}, nil, now, now.Add(time.Hour)); err == nil {
				t.Fatal("missing")
			}
			expired, _, _ := maintenanceFixture(t, env, now.Add(-time.Hour))
			if _, err := checkApplicationCRLs(env, []environmentCreateRegisteredIssuer{expired.Issuer}, []createRootCRLRecord{expired.Snapshot.Prior}, now, now.Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "CRL_WINDOW") {
				t.Fatal("expired", err)
			}
		})
	}
}

func TestApplicationResumeRegistryCRLs(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, r, _, _ := applicationResumeFixture(t, env)
			cfg := deploymentConfig{Environment: env, Values: map[string]string{"DEPLOYMENT_UPGRADE_WINDOW_SECONDS": "3600", "CLOUD_STACK_NAME": e.Journal.Stack}}
			r.roots = map[string]environmentCreateRegisteredIssuer{}
			r.intermediates = map[string]environmentCreateRegisteredIssuer{}
			records := []createRootCRLRecord{}
			var expired []createRootCRLRecord
			now := time.Now().UTC().Truncate(time.Second)
			for _, d := range managedPKIDomains {
				for _, kind := range []string{"root", "intermediate"} {
					if d == "device" && kind == "intermediate" {
						continue
					}
					item, key, _ := maintenanceFixture(t, env, now.Add(3*time.Hour))
					issuer := item.Issuer
					issuer.ID = fmt.Sprintf("11111111-1111-4111-8111-%012d", len(records)+1)
					issuer.Kind, issuer.Domain = kind, d
					if kind == "root" {
						r.roots[d] = issuer
					} else {
						issuer.Document["parent_issuer_id"] = r.roots[d].ID
						r.intermediates[d] = issuer
					}
					rec := item.Snapshot.Prior
					rec.IssuerID = issuer.ID
					records = append(records, rec)
					if kind == "root" && d != "device" {
						rec = maintenanceSign(t, issuer, key, createRootCRLRequest{IssuerID: issuer.ID, Number: "1", ThisUpdate: now.Add(-24 * time.Hour), NextUpdate: now.Add(-time.Hour)})
					}
					expired = append(expired, rec)
				}
			}
			dir := t.TempDir()
			fixture := filepath.Join(dir, "records.json")
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("CRL_RECORDS", fixture)
			t.Setenv("EXPECT_ENV", env)
			if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(`#!/bin/sh
case "$*" in
 *"--namespace video-cloud-$EXPECT_ENV-platform exec postgresql-0"*"default_transaction_read_only=on"*"registry-read SELECT "*"FROM pki_crls"*"i.environment='$EXPECT_ENV'"*) cat "$CRL_RECORDS" ;;
 *) exit 1 ;;
esac
`), 0700); err != nil {
				t.Fatal(err)
			}
			runtime := environmentCreateBootstrapRuntime{Execution: e, Backend: environmentKubernetesBackend{Store: e.Store, KubeconfigContent: []byte("isolated-native-kubeconfig")}}
			check := func(ctx context.Context, rows []createRootCRLRecord) error {
				data, err := json.Marshal(rows)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(fixture, data, 0600); err != nil {
					t.Fatal(err)
				}
				return r.readCRLs(ctx, cfg, runtime)
			}
			if err := check(t.Context(), records); err != nil || len(r.crls.digests) != 9 {
				t.Fatal("healthy registry", err)
			}
			if err := check(t.Context(), expired); err == nil || strings.Count(err.Error(), "[CRL_WINDOW]") != 4 || r.crls != nil {
				t.Fatal("missed expired roots", err)
			}
			ctx, cancel := context.WithDeadline(t.Context(), now.Add(4*time.Hour))
			defer cancel()
			if err := check(ctx, records); err == nil || !strings.Contains(err.Error(), "[CRL_WINDOW]") {
				t.Fatal("deadline not covered", err)
			}
			records[0] = records[1]
			if err := check(t.Context(), records); err == nil {
				t.Fatal("duplicate record")
			}
		})
	}
}
