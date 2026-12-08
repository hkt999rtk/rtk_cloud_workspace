package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

type preflightCRLExpiry struct {
	Issuer     string    `json:"issuer_id"`
	NextUpdate time.Time `json:"next_update"`
}

func (r *maintenanceRuntime) crlsExpiringBy(ctx context.Context, cutoff time.Time) ([]preflightCRLExpiry, error) {
	// Read the latest registered CRL per issuer in one PostgreSQL query. Full
	// preflight still validates signatures, ownership and consumer evidence.
	raw, err := r.query(ctx, "SELECT COALESCE(json_agg(json_build_object('issuer_id',i.id,'next_update',c.next_update) ORDER BY i.id),'[]'::json) FROM pki_issuers i LEFT JOIN LATERAL (SELECT next_update FROM pki_crls WHERE issuer_id=i.id ORDER BY number DESC LIMIT 1) c ON true WHERE i.environment='dev' AND i.status IN ('active','retiring')")
	if err != nil {
		return nil, err
	}
	var records []preflightCRLExpiry
	if json.Unmarshal(raw, &records) != nil || len(records) == 0 {
		return nil, errors.New("dev registry returned no valid active CRL inventory")
	}
	var due []preflightCRLExpiry
	for _, record := range records {
		if !environmentBootstrapOwnerUUID.MatchString(record.Issuer) {
			return nil, errors.New("dev CRL inventory contains an invalid issuer ID")
		}
		if record.NextUpdate.IsZero() {
			return nil, fmt.Errorf("issuer %s has no registered CRL", record.Issuer)
		}
		if !record.NextUpdate.After(cutoff) {
			due = append(due, record)
		}
	}
	return due, nil
}

func prepareDevUpgradeCRLs(ctx context.Context, cfg deploymentConfig, out io.Writer) error {
	if cfg.Environment != "dev" || cfg.Values["CLOUD_STACK_NAME"] != "video-cloud-dev" {
		return errors.New("preflight CRL maintenance requires the selected dev stack")
	}
	seconds, err := environmentPKIValidityWindow(cfg.Values)
	if err != nil {
		return err
	}
	window := time.Duration(seconds) * time.Second
	timeout := defaultCompleteDeploymentTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline)
	}
	runtime, err := openCRLMaintenanceRuntime(cfg, timeout)
	if err != nil {
		return err
	}
	return ensureDevPreflightCRLCoverage(ctx, window, runtime.crlsExpiringBy, func(ctx context.Context, window time.Duration) error {
		return runConfiguredCRLMaintenance(ctx, runtime, true, true, "", "", window, out, out)
	}, out)
}

func ensureDevPreflightCRLCoverage(ctx context.Context, window time.Duration, observe func(context.Context, time.Time) ([]preflightCRLExpiry, error), renew func(context.Context, time.Duration) error, out io.Writer) error {
	due, err := observe(ctx, time.Now().UTC().Add(window))
	if err != nil {
		return fmt.Errorf("CRL window inspection failed: %w", err)
	}
	if len(due) == 0 {
		return nil
	}
	for _, record := range due {
		fmt.Fprintf(out, "CRL issuer %s expires at %s before or at the end of the upgrade window\n", record.Issuer, record.NextUpdate.Format(time.RFC3339))
	}
	if err := renew(ctx, window); err != nil {
		return fmt.Errorf("CRL maintenance failed: %w", err)
	}
	due, err = observe(ctx, time.Now().UTC().Add(window))
	if err != nil {
		return fmt.Errorf("CRL window readback failed: %w", err)
	}
	if len(due) != 0 {
		return fmt.Errorf("CRL for issuer %s still expires at %s before or at the end of the upgrade window", due[0].Issuer, due[0].NextUpdate.Format(time.RFC3339))
	}
	return nil
}
