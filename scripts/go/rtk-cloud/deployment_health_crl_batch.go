package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"sync"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Use the installed, single-record native reader. The program is constant.
// Only validated positional arguments cross the shell boundary. A failure
// anywhere rejects the entire output, including a successful prefix.
const inspectPublicCRLsScript = `while [ "$#" -gt 0 ]; do
 /app/serviceidentity-bootstrap inspect-public-crl "$1" "$2" "$3" || exit 1
 printf '\n'
 shift 3
done`
const maxCRLBatch = 8

func validPublicCRLBatch(args []string) bool {
	if len(args) < 7 || len(args) > 1+3*maxCRLBatch || (len(args)-1)%3 != 0 || args[0] != "inspect-public-crls" {
		return false
	}
	for i := 1; i < len(args); i += 3 {
		if !path.IsAbs(args[i]) || path.Clean(args[i]) != args[i] || !environmentBootstrapOwnerUUID.MatchString(args[i+1]) || !environmentPreflightDigest.MatchString(args[i+2]) {
			return false
		}
	}
	return true
}

type mountedCRLCheck struct {
	container string
	entry     livePKICRLManifestEntry
	check     func() error
}
type mountedCRLKey struct {
	namespace, target, container string
	entry                        livePKICRLManifestEntry
}
type mountedCRLReader func(context.Context) (environmentCustodyCRLState, string, error)

func (h *devHealthChecks) crlReader(ns, target, container string, entry livePKICRLManifestEntry) mountedCRLReader {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// The registration listener selects OpenBao via its container, not
	// the manifest (Backend is deliberately excluded from JSON).
	entry.Backend = "openbao"
	return h.readers[mountedCRLKey{ns, target, container, entry}]
}

// Keep every original obligation (including different expiry cutoffs), but
// share one committed observation per exact path and issuer.
func (r *deploymentCheckRuntime) scheduleMountedCRLs(ns, target string, pending []mountedCRLCheck) {
	h := r.devHealth
	groups := map[string][]livePKICRLManifestEntry{}
	seen := map[mountedCRLKey]bool{}
	for _, c := range pending {
		key := mountedCRLKey{ns, target, c.container, c.entry}
		if !seen[key] {
			groups[c.container] = append(groups[c.container], c.entry)
			seen[key] = true
		}
	}
	for container, entries := range groups {
		for len(entries) > 1 {
			n := min(len(entries), maxCRLBatch)
			group := entries[:n]
			entries = entries[n:]
			var once sync.Once
			var results []environmentCustodyCRLState
			var consumers []string
			var err error
			h.mu.Lock()
			if h.readers == nil {
				h.readers = map[mountedCRLKey]mountedCRLReader{}
			}
			for i, entry := range group {
				h.readers[mountedCRLKey{ns, target, container, entry}] = func(ctx context.Context) (environmentCustodyCRLState, string, error) {
					once.Do(func() { results, consumers, err = r.readMountedCRLs(ctx, ns, target, container, group) })
					if err != nil {
						return environmentCustodyCRLState{}, "", err
					}
					return results[i], consumers[i], nil
				}
			}
			h.mu.Unlock()
		}
	}
	// Finish the issuer checks as soon as this consumer returns. Waiting for
	// the secret admission barrier before dispatching its remaining paths
	// would inflate the reader span and delay signature and window checks.
	h.submitCRL(r.ctx, target, func() error {
		var failures []error
		for _, c := range pending {
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			if err := c.check(); err != nil {
				failures = append(failures, err)
			}
		}
		return errors.Join(failures...)
	})
}

func (r *deploymentCheckRuntime) readMountedCRLs(ctx context.Context, ns, target, container string, entries []livePKICRLManifestEntry) ([]environmentCustodyCRLState, []string, error) {
	discovery, reader := r.healthDiscoveryReader(), r.custodyReader
	var consumers []crlMaintenanceConsumer
	var ids []string
	var uid string
	for _, entry := range entries {
		c, owner, err := discovery.discoverCRLConsumer(ctx, ns, target, container, entry)
		if err != nil {
			return nil, nil, err
		}
		if len(consumers) > 0 && (c.PodUID != consumers[0].PodUID || c.Pod != consumers[0].Pod || owner != uid) {
			return nil, nil, custodyConsumerDiscoveryFailure("deployment-owner", errors.New("mixed public CRL consumers"))
		}
		uid = owner
		consumers = append(consumers, *c)
		ids = append(ids, c.ConsumerID)
	}
	// A container can hold more than one independent enrollment purpose.
	// Never send different ACK subjects through the same native request.
	results := make([]environmentCustodyCRLState, len(consumers))
	for start := 0; start < len(consumers); {
		end := start + 1
		for end < len(consumers) && ids[end] == ids[start] {
			end++
		}
		var err error
		if end-start == 1 {
			results[start], err = reader.installedCRL(ctx, consumers[start], manifestCRLIssuer(entries[start]))
		} else {
			var states []environmentCustodyCRLState
			states, err = reader.readPublicCRLBatch(ctx, target, uid, consumers[start:end], entries[start:end])
			copy(results[start:end], states)
		}
		if err != nil {
			var staged *custodyCRLStageError
			if !errors.As(err, &staged) {
				err = &custodyCRLStageError{stage: "committed-readback", cause: err}
			}
			return nil, nil, err
		}
		start = end
	}
	return results, ids, nil
}

func (r *maintenanceRuntime) publicCRLSource(ctx context.Context, c crlMaintenanceConsumer, parentID, ownerUID string) (deploymentplan.Object, error) {
	pod, err := r.read(ctx, "Pod/"+c.Namespace+"/"+c.Pod)
	if err != nil {
		return nil, err
	}
	meta := deploymentplan.Map(pod["metadata"])
	if c.PodUID == "" || meta["uid"] != c.PodUID || meta["name"] != c.Pod || meta["namespace"] != c.Namespace || meta["deletionTimestamp"] != nil {
		return nil, errors.New("original public CRL Pod changed")
	}
	id, parent, err := r.consumerDeploymentFromPod(ctx, c, pod)
	if err != nil {
		return nil, err
	}
	owner := deploymentplan.Map(parent["metadata"])
	if ownerUID == "" || id != parentID || owner["uid"] != ownerUID || owner["deletionTimestamp"] != nil {
		return nil, errors.New("original public CRL owner changed")
	}
	return pod, nil
}

func (r *maintenanceRuntime) readPublicCRLBatch(ctx context.Context, target, uid string, consumers []crlMaintenanceConsumer, entries []livePKICRLManifestEntry) ([]environmentCustodyCRLState, error) {
	if len(entries) < 2 || len(entries) > maxCRLBatch || len(consumers) != len(entries) || r.cfg.Environment != "dev" || r.image == "" || r.lease != nil || r.backend.custodyJobs == nil || !r.backend.custodyJobs.readOnly {
		return nil, errors.New("independent dev CRL read scope required")
	}
	first := consumers[0]
	parentID := "Deployment/" + first.Namespace + "/" + target
	pod, err := r.publicCRLSource(ctx, first, parentID, uid)
	if err != nil {
		return nil, err
	}
	var ops []preparedCustodyCRL
	args := []string{"inspect-public-crls"}
	for i, c := range consumers {
		if c.ConsumerID == "" || c.ConsumerID != first.ConsumerID || c.Namespace != first.Namespace || c.Pod != first.Pod || c.PodUID != first.PodUID || c.Container != first.Container || !c.Custody || c.StatePath != entries[i].StatePath || c.IssuerID != entries[i].Issuer.ID {
			return nil, errors.New("mixed public CRL read scope")
		}
		op, err := r.prepareCustodyCRL(ctx, pod, c, manifestCRLIssuer(entries[i]), nil, "", parentID)
		if err != nil {
			return nil, err
		}
		if i > 0 && !samePublicCRLReader(ops[0], op) {
			return nil, errors.New("public CRL helper identity changed")
		}
		ops = append(ops, op)
		args = append(args, op.ref.StatePath, op.ref.IssuerID, op.ref.IssuerSHA256)
	}
	raw, err := runEnvironmentCustodyJob(ctx, ops[0].backend, ops[0].job, first.Namespace, args, nil)
	if err != nil {
		return nil, err
	}
	results, err := decodePublicCRLBatch(raw, entries, ops)
	if err != nil {
		return nil, err
	}
	after, err := r.publicCRLSource(ctx, first, parentID, uid)
	if err != nil {
		return nil, err
	}
	if deploymentplan.Digest(after["spec"]) != deploymentplan.Digest(pod["spec"]) || deploymentplan.Digest(deploymentplan.Map(after["metadata"])["ownerReferences"]) != deploymentplan.Digest(deploymentplan.Map(pod["metadata"])["ownerReferences"]) {
		return nil, errors.New("public CRL consumer changed during read")
	}
	if maintenanceConsumerRunning(after, first.Container) {
		if err := r.verifyCRLProjections(ctx, consumers, after, results); err != nil {
			return nil, err
		}
		if _, err := r.publicCRLSource(ctx, first, parentID, uid); err != nil {
			return nil, err
		}
	}
	return results, ctx.Err()
}

func samePublicCRLReader(a, b preparedCustodyCRL) bool {
	x, y := a.ref, b.ref
	return x.Generation == y.Generation && x.Namespace == y.Namespace && x.Owner == y.Owner && x.ServiceAccount == y.ServiceAccount && x.Mount == y.Mount && x.Backend == y.Backend && deploymentplan.Digest(a.job) == deploymentplan.Digest(b.job)
}

func decodePublicCRLBatch(raw []byte, entries []livePKICRLManifestEntry, ops []preparedCustodyCRL) ([]environmentCustodyCRLState, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	results := make([]environmentCustodyCRLState, len(entries))
	for i, entry := range entries {
		var record json.RawMessage
		if dec.Decode(&record) != nil || len(record) > 1<<20 {
			return nil, errors.New("missing or oversized native public CRL proof")
		}
		state, err := validateNativePublicCRL(ops[i].backend.Store.Environment, ops[i].ref, manifestCRLIssuer(entry), nil, record)
		if err != nil {
			return nil, err
		}
		results[i] = state
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errors.New("unexpected native public CRL proof")
	}
	return results, nil
}

// Frame every file, including empty ones. Concatenating JSON alone could
// allow two records from one file to mask a missing projection in another.
// The program is constant and receives only validated absolute paths.
const readCRLProjectionsScript = `for file do
 cat "$file" || exit 1
 printf '\000'
done`

func (r *maintenanceRuntime) verifyCRLProjections(ctx context.Context, consumers []crlMaintenanceConsumer, pod deploymentplan.Object, want []environmentCustodyCRLState) error {
	if len(consumers) == 0 || len(consumers) > maxCRLBatch || len(consumers) != len(want) {
		return crlProjectionFailure()
	}
	first := consumers[0]
	if len(consumers) == 1 {
		return r.verifyCRLProjection(ctx, first, pod, want[0])
	}
	args := []string{"/bin/sh", "-ec", readCRLProjectionsScript, "read-projections"}
	for _, c := range consumers {
		if c.PodUID == "" || c.PodUID != first.PodUID || c.Namespace != first.Namespace || c.Pod != first.Pod || c.Container != first.Container || c.ConsumerID == "" || c.ConsumerID != first.ConsumerID || !path.IsAbs(c.StatePath) || path.Clean(c.StatePath) != c.StatePath {
			return crlProjectionFailure()
		}
		args = append(args, c.StatePath)
	}
	raw, err := r.localConsumerCommand(ctx, first, pod, nil, args...)
	if err != nil {
		return crlProjectionFailure()
	}
	for _, expected := range want {
		record, rest, ok := bytes.Cut(raw, []byte{0})
		if !ok || len(record) > 1<<20 || !matchesCRLProjection(record, expected) {
			return crlProjectionFailure()
		}
		raw = rest
	}
	if len(raw) != 0 {
		return crlProjectionFailure()
	}
	return ctx.Err()
}
