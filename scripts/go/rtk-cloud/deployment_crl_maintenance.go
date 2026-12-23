package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"time"
)

const crlMaintenanceBase = "deployment/crl-maintenance"
const crlMaintenanceLead = 48 * time.Hour

type crlMaintenanceIssuer struct {
	Issuer   environmentCreateRegisteredIssuer
	Snapshot createRootCRLNativeSnapshot
}
type crlMaintenanceConsumer struct {
	Namespace, Pod, PodUID, Container, StatePath, IssuerID, ConsumerID string
	Custody                                                            bool `json:"custody,omitempty"`
}
type crlMaintenanceInventory struct {
	Issuers       []crlMaintenanceIssuer
	Consumers     []crlMaintenanceConsumer
	Public        []maintenancePublicCRL
	Required      map[string][]string
	Restart       bool
	ResumeIssuers map[string]bool
}

func (i crlMaintenanceInventory) includesIssuer(id string) bool {
	return i.ResumeIssuers == nil || i.ResumeIssuers[id]
}

type crlMaintenanceOptions struct {
	Environment, ClusterSHA string
	Execute, Recover        bool
	ResumePublished         string
	RenewBefore             time.Time
	Now                     func() time.Time
}
type crlMaintenanceDependencies struct {
	Prepare  func(context.Context, crlMaintenanceIssuer) (crlMaintenanceIssuer, error)
	Observe  func(context.Context) (crlMaintenanceInventory, error)
	Sign     func(context.Context, crlMaintenanceIssuer, createRootCRLRequest, string) (createRootCRLRecord, error)
	Import   func(context.Context, crlMaintenanceIssuer, createRootCRLRequest, createRootCRLRecord) error
	Converge func(context.Context, crlMaintenanceInventory, map[string]createRootCRLRecord) error
}
type crlMaintenanceStatus struct {
	// Initial CRLs have no renewal journal. Only a complete convergence can
	// attest their exact digests until the first renewal.
	InitialRoots       map[string]string                   `json:"initial_roots,omitempty"`
	UnconfirmedLease   *deploymentplan.LeaseOwner          `json:"unconfirmed_lease,omitempty"`
	Environment        string                              `json:"environment"`
	CheckedAt          time.Time                           `json:"checked_at"`
	NextExpiry         time.Time                           `json:"next_expiry"`
	LastSuccess        time.Time                           `json:"last_success,omitempty"`
	Due                bool                                `json:"due"`
	Completed          bool                                `json:"completed"`
	Issuers            int                                 `json:"issuers"`
	Consumers          int                                 `json:"consumers"`
	Failure            string                              `json:"failure,omitempty"`
	RegistryTransports []maintenanceRegistryTransportProof `json:"registry_transports,omitempty"`
}
type crlMaintenanceJournal struct {
	Schema      string               `json:"schema"`
	Environment string               `json:"environment"`
	ClusterSHA  string               `json:"cluster_sha256"`
	Original    crlMaintenanceIssuer `json:"original"`
	Request     createRootCRLRequest `json:"request"`
	Signed      createRootCRLRecord  `json:"signed"`
	Completed   bool                 `json:"completed"`
}

func crlMaintenanceJournalPath(issuerID string) string {
	return crlMaintenanceBase + "/issuers/" + issuerID + "/current.json"
}

func maintenanceRead(store secretStore, relative string, value any) error {
	path, err := maintenancePath(store, relative)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	raw, err := readBoundedEnvironmentFile(path, true)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, value)
}
func maintenanceWrite(store secretStore, relative string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = maintenancePath(store, relative)
	if err != nil {
		return err
	}
	return store.write(relative, raw, true)
}

func maintenancePath(store secretStore, relative string) (string, error) {
	path, err := store.safePath(relative)
	if err != nil {
		return "", err
	}
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		info, e := os.Lstat(p)
		if e == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 {
				return "", errors.New("CRL evidence requires private real directories")
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			return "", e
		}
		if p == store.ConfigRoot {
			break
		}
		if p == filepath.Dir(p) {
			return "", errors.New("CRL evidence escaped environment")
		}
	}
	if info, e := os.Lstat(path); e == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return "", errors.New("CRL evidence requires private regular files")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	return path, nil
}

// The engine signs once, reconciles ambiguous publication against native state,
// and retries installation until actual consumer evidence is complete.
func executeCRLMaintenance(ctx context.Context, store secretStore, o crlMaintenanceOptions, d crlMaintenanceDependencies) (status crlMaintenanceStatus, resultErr error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	now := o.Now().UTC().Truncate(time.Second)
	renewBefore := o.RenewBefore
	if renewBefore.IsZero() {
		renewBefore = now.Add(crlMaintenanceLead)
	}
	status = crlMaintenanceStatus{Environment: o.Environment, CheckedAt: now}
	var last crlMaintenanceStatus
	if maintenanceRead(store, crlMaintenanceBase+"/status.json", &last) == nil && last.Environment == o.Environment {
		status.LastSuccess = last.LastSuccess
	}
	if store.Environment != o.Environment || (o.Environment != "dev" && o.Environment != "staging" && o.Environment != "prod") {
		return status, errors.New("explicit matching dev, staging or prod environment required")
	}
	defer func() {
		if !o.Execute {
			return
		}
		if resultErr != nil {
			status.Failure = resultErr.Error()
		}
		if err := maintenanceWrite(store, crlMaintenanceBase+"/status.json", status); resultErr == nil && err != nil {
			resultErr = err
		}
	}()
	inventory, err := d.Observe(ctx)
	if err != nil {
		return status, err
	}
	status.Issuers = len(inventory.Issuers)
	status.Consumers = len(inventory.Consumers)
	if len(inventory.Issuers) == 0 {
		return status, errors.New("selected registry has no active issuers")
	}
	records := map[string]createRootCRLRecord{}
	journals := map[string]crlMaintenanceJournal{}
	initial := map[string]string{}
	for _, item := range inventory.Issuers {
		if err := ctx.Err(); err != nil {
			return status, err
		}
		issuer := item.Issuer
		issuerSHA := deploymentplan.Digest(issuer)
		prior := item.Snapshot.Prior
		if _, exists := records[issuer.ID]; exists {
			return status, errors.New("duplicate registry issuer")
		}
		if _, err := validateMaintenanceCRL(o.Environment, issuer, prior, false, now); err != nil {
			return status, fmt.Errorf("issuer %s: %w", issuer.ID, err)
		}
		records[issuer.ID] = prior
		if status.NextExpiry.IsZero() || prior.NextUpdate.Before(status.NextExpiry) {
			status.NextExpiry = prior.NextUpdate
		}
		offline := issuer.Kind == "root" && issuer.Document["signer_provider"] == "offline"
		due := !prior.NextUpdate.After(renewBefore)
		if offline && due {
			status.Due = true
		}
		if !o.Execute {
			continue
		}
		if !prior.NextUpdate.After(now) && !o.Recover {
			return status, errors.New("expired CRL requires explicit --recover")
		}
		if !offline {
			continue
		}
		relative := crlMaintenanceJournalPath(issuer.ID)
		var j crlMaintenanceJournal
		err := maintenanceRead(store, relative, &j)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return status, fmt.Errorf("original CRL renewal journal cannot be read: %w", err)
		}
		if supportsPKIMaintenance(o.Environment) && errors.Is(err, os.ErrNotExist) && !due && prior.Number == "1" {
			initial[issuer.ID] = prior.Digest
		}
		resume := err == nil && !j.Completed
		if o.ResumePublished != "" {
			if !resume {
				continue
			}
			if prior.Number != o.ResumePublished {
				return status, fmt.Errorf("issuer %s: current published CRL is v%s, expected v%s [CRL_RESUME_VERSION_MISMATCH]", issuer.ID, prior.Number, o.ResumePublished)
			}
			if j.Signed.Digest != prior.Digest {
				return status, fmt.Errorf("issuer %s: journal does not match the current published CRL [CRL_RESUME_NOT_PUBLISHED]", issuer.ID)
			}
		}
		prepared := false
		// An unpublished journal can still belong to scheduled maintenance.
		// A dev upgrade should resume a published successor even when fresh.
		if !due && (!resume || (!o.RenewBefore.IsZero() && prior.Digest == j.Original.Snapshot.Prior.Digest)) {
			continue
		}
		if resume {
			if j.Schema != "rtk-crl-maintenance/v1" || j.Environment != o.Environment || j.ClusterSHA != o.ClusterSHA || j.Original.Issuer.ID != issuer.ID || j.Original.Issuer.RootFingerprint != issuer.RootFingerprint || j.Original.Issuer.Environment != issuer.Environment || j.Original.Issuer.Certificate != issuer.Certificate || j.Original.Issuer.Domain != issuer.Domain || j.Original.Issuer.Kind != issuer.Kind || j.Original.Issuer.Reference != issuer.Reference {
				return status, errors.New("CRL renewal journal belongs to another authority or cluster")
			}
			if prior.Digest != j.Original.Snapshot.Prior.Digest && prior.Digest != j.Signed.Digest {
				return status, errors.New("registry advanced beyond interrupted CRL renewal; preserve evidence")
			}
			// Validate retained evidence before either reusing or superseding it.
			expected, err := buildMaintenanceCRLRequest(o.Environment, j.Original, j.Request.ThisUpdate)
			if err != nil || j.Request.ThisUpdate.After(now) || deploymentplan.Digest(expected) != deploymentplan.Digest(j.Request) {
				return status, errors.New("journal request differs from original authority or revocations")
			}
			if j.Signed.Digest != "" {
				if err := validateMaintenanceSuccessor(o.Environment, j.Original, j.Request, j.Signed, j.Request.ThisUpdate); err != nil {
					return status, err
				}
			} else if deploymentplan.Digest(j.Signed) != deploymentplan.Digest(createRootCRLRecord{}) {
				return status, errors.New("journal contains incomplete signed metadata")
			}
			replace := o.ResumePublished == "" && !j.Request.NextUpdate.After(now.Add(45*time.Minute))
			if o.ResumePublished == "" && !o.RenewBefore.IsZero() && prior.Digest == j.Signed.Digest {
				replace = due
			}
			if prior.Digest == j.Original.Snapshot.Prior.Digest {
				// A revocation may commit after signing but before guarded import.
				// Refresh unpublished candidates on every retry rather than freezing
				// an incomplete revocation set until their six-day validity expires.
				if d.Prepare == nil {
					return status, errors.New("native revocation export required to resume unpublished CRL")
				}
				fresh, err := d.Prepare(ctx, item)
				if err != nil {
					return status, err
				}
				if deploymentplan.Digest(fresh.Issuer) != issuerSHA || fresh.Snapshot.Prior.Digest != prior.Digest {
					return status, errors.New("native preparation changed original authority or predecessor")
				}
				request, err := buildMaintenanceCRLRequest(o.Environment, fresh, now)
				if err != nil {
					return status, err
				}
				currentEntries := map[string]createRootCRLRevocation{}
				for _, entry := range request.Entries {
					currentEntries[entry.Serial] = entry
				}
				for _, original := range j.Request.Entries {
					current, exists := currentEntries[original.Serial]
					if !exists || !current.RevokedAt.Equal(original.RevokedAt) || current.Reason != original.Reason {
						return status, errors.New("native revocation export dropped or changed original candidate evidence")
					}
				}
				replace = replace || len(request.Entries) != len(j.Request.Entries)
				item, prepared = fresh, true
			}
			if replace {
				if err := archiveMaintenanceJournal(store, relative, j); err != nil {
					return status, err
				}
				resume = false
			}
		}
		if !resume {
			if !prepared && d.Prepare != nil {
				item, err = d.Prepare(ctx, item)
				if err != nil {
					return status, err
				}
			}
			if deploymentplan.Digest(item.Issuer) != issuerSHA || item.Snapshot.Prior.Digest != prior.Digest {
				return status, errors.New("native preparation changed original authority or predecessor")
			}
			request, err := buildMaintenanceCRLRequest(o.Environment, item, now)
			if err != nil {
				return status, err
			}
			j = crlMaintenanceJournal{Schema: "rtk-crl-maintenance/v1", Environment: o.Environment, ClusterSHA: o.ClusterSHA, Original: item, Request: request}
			if err := maintenanceWrite(store, relative, j); err != nil {
				return status, err
			}
		}
		candidate := crlMaintenanceBase + "/issuers/" + issuer.ID + "/" + deploymentplan.Digest(j.Request)
		if !j.Original.Snapshot.Prior.NextUpdate.After(now) {
			inventory.Restart = true
		}
		if j.Signed.Digest == "" {
			if d.Sign == nil {
				return status, errors.New("native signing capability unavailable")
			}
			j.Signed, err = d.Sign(ctx, j.Original, j.Request, candidate)
			if err != nil {
				return status, err
			}
			if err := validateMaintenanceSuccessor(o.Environment, j.Original, j.Request, j.Signed, now); err != nil {
				return status, err
			}
			if err := maintenanceWrite(store, relative, j); err != nil {
				return status, err
			}
		}
		if err := validateMaintenanceSuccessor(o.Environment, j.Original, j.Request, j.Signed, now); err != nil {
			return status, err
		}
		if prior.Digest != j.Signed.Digest {
			// A fresh native importer rechecks complete live revocations and predecessor
			// transactionally. A changed inventory cannot be silently dropped.
			if d.Import == nil {
				return status, errors.New("native import capability unavailable")
			}
			if err := d.Import(ctx, j.Original, j.Request, j.Signed); err != nil {
				return status, err
			}
		}
		records[issuer.ID] = j.Signed
		journals[relative] = j
	}
	if !o.Execute {
		return status, nil
	}
	if o.ResumePublished != "" && len(journals) == 0 {
		return status, errors.New("no incomplete published CRL journal for the selected environment [CRL_RESUME_NO_JOURNAL]")
	}
	if o.ResumePublished != "" {
		inventory.ResumeIssuers = make(map[string]bool, len(journals))
		for _, journal := range journals {
			inventory.ResumeIssuers[journal.Original.Issuer.ID] = true
		}
	}
	if d.Converge == nil {
		return status, errors.New("native consumer convergence unavailable")
	}
	if err := d.Converge(ctx, inventory, records); err != nil {
		return status, err
	}
	if err := ctx.Err(); err != nil {
		return status, err
	}
	for relative, j := range journals {
		j.Completed = true
		if err := maintenanceWrite(store, relative, j); err != nil {
			return status, err
		}
	}
	status.NextExpiry = time.Time{}
	for _, r := range records {
		if status.NextExpiry.IsZero() || r.NextUpdate.Before(status.NextExpiry) {
			status.NextExpiry = r.NextUpdate
		}
	}
	if len(initial) > 0 && o.ResumePublished == "" {
		status.InitialRoots = initial
	}
	status.Due = false
	status.Completed = true
	status.LastSuccess = o.Now().UTC()
	return status, nil
}

// Hard-link the original bytes before replacing current.json. Exclusive link
// creation and atomic current-file replacement keep historical evidence intact,
// including a retry after interruption between these two operations.
func archiveMaintenanceJournal(store secretStore, current string, journal crlMaintenanceJournal) error {
	source, err := maintenancePath(store, current)
	if err != nil {
		return err
	}
	history := filepath.ToSlash(filepath.Dir(current)) + "/history/" + deploymentplan.Digest(journal) + ".json"
	target, err := maintenancePath(store, history)
	if err != nil {
		return err
	}
	if err := ensurePrivateDirectory(filepath.Dir(target)); err != nil {
		return err
	}
	if err := os.Link(source, target); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		original, readErr := readBoundedEnvironmentFile(source, true)
		retained, retainedErr := readBoundedEnvironmentFile(target, true)
		if readErr != nil || retainedErr != nil || !bytes.Equal(original, retained) {
			return errors.New("expired journal history differs; preserve original evidence")
		}
	}
	return nil
}
