package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Only synthetic public metadata is selected: no certificates, private keys,
// tokens, CSRs, passwords, or arbitrary SQL output are retained.
const isolatedAccountRegistryDiagnosticSQL = `SELECT json_build_object(
 'observed_at', now(),
 'issuers', COALESCE((SELECT json_agg(json_build_object('id',id,'domain',domain,'kind',kind,'status',status,'parent_id',parent_id,'service_client_ids',document->'service_client_ids')) FROM pki_issuers WHERE environment='dev' AND domain IN ('service','openbao_tls')), '[]'::json),
 'crls', COALESCE((SELECT json_agg(json_build_object('issuer_id',c.issuer_id,'number',c.number,'digest',c.digest,'this_update',c.this_update,'next_update',c.next_update)) FROM pki_crls c JOIN pki_issuers i ON i.id=c.issuer_id WHERE i.environment='dev' AND i.domain IN ('service','openbao_tls')), '[]'::json),
 'server_issuances', COALESCE((SELECT json_agg(json_build_object('domain',domain,'issuer_id',issuer_id,'caller',caller,'status',status,'revoked',revoked_at IS NOT NULL,'created_at',created_at,'issued_at',issued_at,'ttl_days',ttl_days,'fingerprint',fingerprint)) FROM pki_server_issuances WHERE environment='dev' AND domain IN ('service','openbao_tls')), '[]'::json),
 'service_issuances', COALESCE((SELECT json_agg(json_build_object('issuer_id',issuer_id,'subject',subject,'status',status,'revoked',revoked_at IS NOT NULL,'created_at',created_at,'issued_at',issued_at,'ttl_days',ttl_days,'fingerprint',fingerprint,'bootstrap',context_digest='deployment-bootstrap')) FROM pki_service_client_issuances WHERE environment='dev' AND subject IN ('service:pki-controller','service:account-manager')), '[]'::json),
 'account_issuances', COALESCE((SELECT json_agg(json_build_object('issuer_id',issuer_id,'subject',subject,'status',status,'revoked',revoked_at IS NOT NULL,'created_at',created_at,'issued_at',issued_at,'ttl_days',ttl_days,'fingerprint',fingerprint,'bootstrap',context_digest='deployment-bootstrap')) FROM pki_service_client_issuances WHERE environment='dev' AND subject='service:account-manager'), '[]'::json),
 'sessions', COALESCE((SELECT json_agg(json_build_object('session_id',session_id,'status',status,'expires_at',expires_at,'finalized_at',finalized_at,'account_installed','service:account-manager'=ANY(installed_subjects))) FROM pki_deployment_bootstrap_sessions WHERE environment='dev'), '[]'::json)
);`

func retainIsolatedAccountRegistryDiagnostic(c *isolatedOpenBaoFirstController, destination string) error {
	if c == nil || c.cfg.Environment != "dev" || !isolatedScriptTempPath(destination) {
		return os.ErrPermission
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	namespace := c.cfg.Values["CLOUD_STACK_NAME"] + "-platform"
	argv := []string{"psql", "-X", "-v", "ON_ERROR_STOP=1", "-A", "-t", "-U", "postgres", "-d", "video_cloud", "-c", isolatedAccountRegistryDiagnosticSQL}
	raw, code, err := executeIsolatedNativeExec(ctx, c, namespace, "postgresql-0", "postgres", argv, nil)
	if err != nil || code != 0 || len(raw) > 1<<20 || !json.Valid(raw) {
		return os.ErrInvalid
	}
	return os.WriteFile(filepath.Join(destination, "native-account-registry-summary.json"), raw, 0600)
}
