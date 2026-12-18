package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// An ACK belongs to the enrolled consumer, not just the issuer or the
// Deployment. Keep the expected digest and signed number together.
type crlACKKey struct{ Issuer, Consumer string }
type crlACKVersion struct{ Digest, Number string }
type crlACKBatch map[crlACKKey]crlACKVersion

func (h *devHealthChecks) expectACK(key crlACKKey, version crlACKVersion) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.acks == nil {
		h.acks = crlACKBatch{}
	}
	if old, ok := h.acks[key]; ok && old != version {
		return fmt.Errorf("conflicting CRL observations for %s issuer %s", key.Consumer, key.Issuer)
	}
	h.acks[key] = version
	return nil
}

func (a crlACKBatch) query() (string, error) {
	if len(a) == 0 {
		return "", errors.New("empty CRL receipt batch")
	}
	values := make([]string, 0, len(a))
	for key := range a {
		if !livePKIIssuerIDPattern.MatchString(key.Issuer) || !environmentCreateConsumerID.MatchString(key.Consumer) {
			return "", errors.New("invalid CRL receipt scope")
		}
		values = append(values, fmt.Sprintf("('%s'::uuid,'%s'::text)", key.Issuer, key.Consumer))
	}
	sort.Strings(values)
	// Select the latest row before checking the ACK. An older acknowledged
	// version must never hide a newer, unacknowledged publication.
	return "WITH wanted(issuer,consumer) AS (VALUES " + strings.Join(values, ",") + `), latest AS (
 SELECT DISTINCT ON (issuer_id) issuer_id,digest,number FROM pki_crls
 WHERE issuer_id IN (SELECT issuer FROM wanted) ORDER BY issuer_id,number DESC
 )
 SELECT COALESCE(json_agg(json_build_object('issuer',w.issuer,'consumer',w.consumer,
 'digest',c.digest,'number',c.number::text,'ack',EXISTS(
 SELECT 1 FROM pki_crl_acknowledgments a WHERE a.issuer_id=w.issuer
 AND a.digest=c.digest AND a.consumer_id=w.consumer))), '[]'::json)
 FROM wanted w JOIN latest c ON c.issuer_id=w.issuer`, nil
}

func (a crlACKBatch) verify(raw []byte) error {
	var rows []struct {
		crlACKKey
		crlACKVersion
		Ack bool
	}
	if len(a) == 0 || json.Unmarshal(bytes.TrimSpace(raw), &rows) != nil || len(rows) != len(a) {
		return errors.New("incomplete or malformed CRL registry receipt batch")
	}
	seen := make(map[crlACKKey]bool, len(rows))
	for _, row := range rows {
		v, ok := a[row.crlACKKey]
		if !ok || seen[row.crlACKKey] {
			return errors.New("unexpected or duplicate CRL registry receipt")
		}
		if v != row.crlACKVersion || !row.Ack {
			return fmt.Errorf("installed CRL is not the latest acknowledged registry record for %s issuer %s", row.Consumer, row.Issuer)
		}
		seen[row.crlACKKey] = true
	}
	return nil
}

// Run once after all signed observations and local projections have settled.
func (h *devHealthChecks) verifyACKs(rt *deploymentCheckRuntime, kubeconfig string) error {
	if len(h.acks) == 0 {
		return nil
	}
	query, err := h.acks.query()
	if err != nil {
		return err
	}
	ctx, end := h.stage(rt.ctx, "registry-ack")
	defer end()
	if rt.frozenBackend == nil || rt.environment != "dev" {
		return errors.New("selected dev CRL registry reader unavailable")
	}
	reader := newFrozenDeploymentCheckRuntime(ctx, rt.environment, *rt.frozenBackend)
	raw, err := readCRLRegistry(kubeconfig, rt.environment, query, reader)
	if err != nil {
		return err
	}
	return h.acks.verify(raw)
}
