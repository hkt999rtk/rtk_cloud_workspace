package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"time"
)

// The pinned native listener and management handler emit this rejection before
// dispatching any operation. Other403s and incomplete bodies carry no such proof.
type environmentCreatePKIBeforeDispatchFailure struct {
	*environmentCreatePKIHTTPFailure
}

func (e *environmentCreatePKIBeforeDispatchFailure) Unwrap() error {
	return e.environmentCreatePKIHTTPFailure
}

func (c *environmentCreatePKIClient) waitForOriginalTrust(ctx context.Context) error {
	if c.Execution != nil {
		if err := c.Execution.Check(ctx); err != nil {
			return err
		}
	}
	// Native Service listeners refresh trust every10s. This wait shares the
	// caller's original cancellation/deadline and never starts a new execution.
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	if c.Execution != nil {
		return c.Execution.Check(ctx)
	}
	return ctx.Err()
}

type environmentCreateFinalizationCRL struct {
	Issuer string    `json:"issuer_id"`
	Digest string    `json:"crl_sha256"`
	Number string    `json:"crl_number"`
	PEM    string    `json:"crl_pem"`
	This   time.Time `json:"this_update"`
	Next   time.Time `json:"next_update"`
}

func environmentCreateFinalizationLeafMatches(s environmentCreateServiceCeremony, fingerprint, certificate string) bool {
	leaf, tail := pem.Decode([]byte(certificate))
	authority, _ := pem.Decode([]byte(s.Intermediate.Certificate))
	if leaf == nil || leaf.Type != "CERTIFICATE" || len(strings.TrimSpace(string(tail))) != 0 || authority == nil || authority.Type != "CERTIFICATE" || !environmentPreflightDigest.MatchString(fingerprint) || environmentPreflightBytesSHA256(leaf.Bytes) != fingerprint {
		return false
	}
	parsed, err := x509.ParseCertificate(leaf.Bytes)
	issuer, issuerErr := x509.ParseCertificate(authority.Bytes)
	return err == nil && issuerErr == nil && !parsed.IsCA && parsed.CheckSignatureFrom(issuer) == nil
}

func environmentCreateFinalizationCRLCovers(s environmentCreateServiceCeremony, fingerprint, certificate string, crl environmentCreateFinalizationCRL) bool {
	if !environmentCreateFinalizationLeafMatches(s, fingerprint, certificate) || crl.Issuer != s.Intermediate.ID {
		return false
	}
	leafBlock, _ := pem.Decode([]byte(certificate))
	issuerBlock, _ := pem.Decode([]byte(s.Intermediate.Certificate))
	block, tail := pem.Decode([]byte(crl.PEM))
	if block == nil || block.Type != "X509 CRL" || strings.TrimSpace(string(tail)) != "" || environmentPreflightBytesSHA256(block.Bytes) != crl.Digest {
		return false
	}
	leaf, _ := x509.ParseCertificate(leafBlock.Bytes)
	issuer, _ := x509.ParseCertificate(issuerBlock.Bytes)
	signed, err := x509.ParseRevocationList(block.Bytes)
	now := time.Now().UTC()
	if err != nil || signed.CheckSignatureFrom(issuer) != nil || signed.Number == nil || signed.Number.String() != crl.Number || !signed.ThisUpdate.Equal(crl.This) || !signed.NextUpdate.Equal(crl.Next) || signed.ThisUpdate.After(now) || !signed.NextUpdate.After(now) {
		return false
	}
	for _, entry := range signed.RevokedCertificateEntries {
		if entry.SerialNumber.Cmp(leaf.SerialNumber) == 0 && !entry.RevocationTime.After(now) {
			return true
		}
	}
	return false
}
