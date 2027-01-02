package main

import (
	"context"
	"crypto/x509"
	"fmt"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"strings"
	"time"
)

// The public registry is readable even when the workstation may not create
// verifier Jobs. Check every original authority before qualifying a renewal.
type applicationCRLs struct {
	records map[string]createRootCRLRecord
	until   time.Time
	digests map[string]string
	revoked map[string]map[string]bool
}

func (r *createApplicationResume) readCRLs(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime) error {
	r.crls = nil
	seconds, err := environmentPKIValidityWindow(cfg.Values)
	if err != nil {
		return err
	}
	query := "SELECT COALESCE(json_agg(json_build_object('issuer_id',i.id,'crl_sha256',c.digest,'crl_number',c.number::text,'crl_pem',c.pem,'this_update',c.this_update,'next_update',c.next_update) ORDER BY i.id),'[]'::json) FROM pki_issuers i LEFT JOIN LATERAL (SELECT * FROM pki_crls WHERE issuer_id=i.id ORDER BY number DESC LIMIT 1) c ON true WHERE i.environment='" + cfg.Environment + "' AND i.status IN ('active','retiring')"
	raw, err := readEnvironmentCreateRegistryJSON(ctx, cfg, runtime, query)
	if err != nil {
		return err
	}
	var records []createRootCRLRecord
	if decodeEnvironmentJSON(raw, &records) != nil {
		return createProviderRecoveryBlock("invalid application CRL inventory")
	}
	var issuers []environmentCreateRegisteredIssuer
	for _, domain := range managedPKIDomains {
		issuers = append(issuers, r.roots[domain])
		if domain != "device" {
			issuers = append(issuers, r.intermediates[domain])
		}
	}
	now := time.Now().UTC()
	until := now.Add(time.Duration(seconds) * time.Second)
	if deadline, ok := ctx.Deadline(); ok && deadline.After(until) {
		until = deadline
	}
	r.crls, err = checkApplicationCRLs(cfg.Environment, issuers, records, now, until)
	return err
}

func checkApplicationCRLs(env string, issuers []environmentCreateRegisteredIssuer, records []createRootCRLRecord, now, until time.Time) (*applicationCRLs, error) {
	fail := func(reason string) (*applicationCRLs, error) {
		return nil, &deploymentplan.Blocker{ID: "deployment.create.bootstrap.crl", Resource: "pki_crls", Cause: reason, Next: "recover the listed original issuers and verify signed CRLs before qualification"}
	}
	if !supportsPKIMaintenance(env) || !until.After(now) || len(issuers) == 0 || len(records) != len(issuers) {
		return fail("application CRL inventory or validity window differs")
	}
	byID := map[string]createRootCRLRecord{}
	for _, record := range records {
		if _, dup := byID[record.IssuerID]; dup || !environmentBootstrapOwnerUUID.MatchString(record.IssuerID) {
			return fail("duplicate or invalid CRL issuer")
		}
		byID[record.IssuerID] = record
	}
	a := &applicationCRLs{records: map[string]createRootCRLRecord{}, until: until, digests: map[string]string{}, revoked: map[string]map[string]bool{}}
	var failures []string
	for _, issuer := range issuers {
		record, ok := byID[issuer.ID]
		if !ok {
			return fail("missing original CRL authority")
		}
		delete(byID, issuer.ID)
		crl, err := validateMaintenanceCRL(env, issuer, record, false, now)
		label := fmt.Sprintf("%s/%s issuer=%s", issuer.Domain, issuer.Kind, issuer.ID)
		if err != nil {
			failures = append(failures, label+" [CRL_INVALID]")
			continue
		}
		cert, _ := parseFirstCertificatePEM([]byte(issuer.Certificate))
		if crl.ThisUpdate.After(now) || !crl.NextUpdate.After(until) || crl.NextUpdate.After(cert.NotAfter) {
			failures = append(failures, label+" next_update="+crl.NextUpdate.UTC().Format(time.RFC3339)+" [CRL_WINDOW]")
			continue
		}
		a.records[issuer.ID] = record
		a.digests[issuer.ID] = record.Digest
		a.revoked[issuer.ID] = map[string]bool{}
		for _, entry := range crl.RevokedCertificateEntries {
			a.revoked[issuer.ID][entry.SerialNumber.String()] = true
		}
	}
	if len(failures) > 0 {
		return fail(strings.Join(failures, ", "))
	}
	for _, i := range issuers {
		if i.Kind == "intermediate" {
			cert, _ := parseFirstCertificatePEM([]byte(i.Certificate))
			if err := a.checkCertificate(deploymentplan.String(i.Document["parent_issuer_id"]), cert); err != nil {
				return nil, err
			}
		}
	}
	return a, nil
}

func (a *applicationCRLs) checkCertificate(id string, cert *x509.Certificate) error {
	if a == nil || a.revoked[id] == nil || cert == nil || cert.SerialNumber == nil || a.revoked[id][cert.SerialNumber.String()] {
		return createProviderRecoveryBlock("untrusted or revoked application certificate [CRL_CERTIFICATE_REJECTED]")
	}
	return nil
}
