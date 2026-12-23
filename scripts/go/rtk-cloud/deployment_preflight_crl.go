package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

type preflightCRLExpiry struct {
	Issuer     string    `json:"issuer_id"`
	NextUpdate time.Time `json:"next_update"`
	Digest     string    `json:"digest"`
	Pending    bool      `json:"-"`
}

func (r *maintenanceRuntime) crlsNeedingMaintenance(ctx context.Context, cutoff time.Time) ([]preflightCRLExpiry, error) {
	// Read the latest registered CRL per issuer in one PostgreSQL query. Full
	// preflight still validates signatures, ownership and consumer evidence.
	raw, err := r.queryPKIRegistry(ctx, "SELECT COALESCE(json_agg(json_build_object('issuer_id',i.id,'next_update',c.next_update,'digest',c.digest) ORDER BY i.id),'[]'::json) FROM pki_issuers i LEFT JOIN LATERAL (SELECT next_update,digest FROM pki_crls WHERE issuer_id=i.id ORDER BY number DESC LIMIT 1) c ON true WHERE i.environment='%s' AND i.status IN ('active','retiring')")
	if err != nil {
		return nil, err
	}
	var records []preflightCRLExpiry
	if json.Unmarshal(raw, &records) != nil || len(records) == 0 {
		return nil, errors.New("selected registry returned no valid active CRL inventory")
	}
	var due []preflightCRLExpiry
	for _, record := range records {
		if !environmentBootstrapOwnerUUID.MatchString(record.Issuer) {
			return nil, errors.New("selected CRL inventory contains an invalid issuer ID")
		}
		if record.NextUpdate.IsZero() {
			return nil, fmt.Errorf("issuer %s has no registered CRL", record.Issuer)
		}
		if !environmentPreflightDigest.MatchString(record.Digest) {
			return nil, fmt.Errorf("issuer %s has no valid registered CRL digest", record.Issuer)
		}
		var journal crlMaintenanceJournal
		err := maintenanceRead(r.store, crlMaintenanceJournalPath(record.Issuer), &journal)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("issuer %s: current CRL maintenance journal is unreadable [CRL_JOURNAL_UNREADABLE]", record.Issuer)
		}
		// Once the registry has moved past the predecessor, the maintenance
		// engine must reconcile its journal and verify actual consumer receipt.
		record.Pending = err == nil && !journal.Completed && record.Digest != journal.Original.Snapshot.Prior.Digest
		if record.Pending || !record.NextUpdate.After(cutoff) {
			due = append(due, record)
		}
	}
	return due, nil
}

// Use the Doctor's frozen Kubernetes target. A private runtime copy keeps
// maintenance helpers, the lease and its timeout local to this operation.
func prepareUpgradeCRLs(ctx context.Context, runtime maintenanceRuntime, window time.Duration, out io.Writer) error {
	if !managedPKITarget(runtime.cfg) || runtime.store.Environment != runtime.cfg.Environment || runtime.backend.Store != runtime.store {
		return errors.New("preflight CRL maintenance requires the selected dev or staging OpenBao stack")
	}
	if window <= 0 {
		return validityWindowBlocker()
	}
	runtime.backend.RolloutTimeout = defaultCompleteDeploymentTimeout
	if deadline, ok := ctx.Deadline(); ok {
		runtime.backend.RolloutTimeout = time.Until(deadline)
	}
	return ensurePreflightCRLCoverage(ctx, window, runtime.crlsNeedingMaintenance, func(ctx context.Context, window time.Duration) error {
		return runConfiguredCRLMaintenance(ctx, &runtime, true, true, "", "", window, out, out)
	}, out)
}

func ensurePreflightCRLCoverage(ctx context.Context, window time.Duration, observe func(context.Context, time.Time) ([]preflightCRLExpiry, error), renew func(context.Context, time.Duration) error, out io.Writer) error {
	due, err := observe(ctx, time.Now().UTC().Add(window))
	if err != nil {
		return fmt.Errorf("CRL window inspection failed: %w", err)
	}
	if len(due) == 0 {
		return nil
	}
	for _, record := range due {
		if record.Pending {
			fmt.Fprintf(out, "CRL issuer %s has an incomplete publication journal; verify consumer installation and acknowledgments\n", record.Issuer)
			continue
		}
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
		if due[0].Pending {
			return fmt.Errorf("CRL for issuer %s still has an incomplete publication journal [CRL_JOURNAL_INCOMPLETE]", due[0].Issuer)
		}
		return fmt.Errorf("CRL for issuer %s still expires at %s before or at the end of the upgrade window", due[0].Issuer, due[0].NextUpdate.Format(time.RFC3339))
	}
	return nil
}
