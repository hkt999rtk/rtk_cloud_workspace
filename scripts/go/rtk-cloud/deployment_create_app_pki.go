package main

import (
	"context"
	"os"
	"slices"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Shared by fresh qualification and the final renderer. The signing mount
// is bound separately once the original App intermediate is registered.
func createAppIssuerSettings() map[string]string {
	return map[string]string{
		"CERT_ISSUER_APP_PKI_ENABLED":       "true",
		"CERT_ISSUER_APP_SIGNER_PROVIDER":   "openbao",
		"CERT_ISSUER_APP_OPENBAO_PKI_ROLE":  "app",
		"CERT_ISSUER_APP_CLIENT_CN_PATTERN": "^service:account-manager$",
	}
}

// A fresh create has no registered App signer yet. Check the maintained
// intent without allocating one or probing the enrollment-only issuer.
func qualifyCreateAppPKI(cfg deploymentConfig, p environmentCreateBootstrapPlan) error {
	service := findEnvironmentCreateDomainPolicy(p, "service")
	if p.Environment != cfg.Environment || p.Stack != "video-cloud-"+cfg.Environment || p.Stack != cfg.Values["CLOUD_STACK_NAME"] ||
		p.AppRoutingMode != "internal-service" || cfg.Values["CERT_ISSUER_APP_PKI_ENABLED"] != "true" ||
		findEnvironmentCreateDomainPolicy(p, "app").Domain != "app" ||
		!slices.Contains(service.ServiceClientIDs, "service:account-manager") ||
		!slices.Contains(service.ServerDNSNames, "certissuer."+p.Stack+"-video-cloud.svc") {
		return environmentCreateBootstrapBlocker("Create requires enabled App PKI, the selected internal CertIssuer and the Account Manager Service identity")
	}
	return validateCreateAppPolicy(environmentCreateEnv(createAppIssuerSettings()), "")
}

// Inspect the final rendered Deployment after any session routing edits.
// The signer reference has already been bound to the active App intermediate.
func validateCreateAppIssuer(p environmentCreateBootstrapPlan, mount string, core []deploymentplan.Definition) error {
	var issuer deploymentplan.Object
	for _, d := range core {
		meta := deploymentplan.Map(d.Object["metadata"])
		if d.Object["kind"] != "Deployment" || meta["name"] != "certissuer" {
			continue
		}
		if issuer != nil || meta["namespace"] != p.Stack+"-video-cloud" {
			return environmentCreateBootstrapBlocker("ambiguous or foreign final App issuer")
		}
		issuer = d.Object
	}
	if issuer == nil || mount == "" {
		return environmentCreateBootstrapBlocker("missing final App issuer or registered signing reference")
	}
	return validateCreateAppPolicy(mqttFoundationPrimary(issuer)["env"], mount)
}

func validateCreateAppPolicy(env any, mount string) error {
	fields, err := environmentPKINamedFields(env)
	if err != nil {
		return environmentCreateBootstrapBlocker("ambiguous final App issuer settings")
	}
	required := [][2]string{
		{"CERT_ISSUER_APP_PKI_ENABLED", "true"},
		{"CERT_ISSUER_APP_SIGNER_PROVIDER", "openbao"},
		{"CERT_ISSUER_APP_OPENBAO_PKI_ROLE", "app"},
		{"CERT_ISSUER_APP_CLIENT_CN_PATTERN", "^service:account-manager$"},
	}
	if mount != "" {
		required = append(required,
			[2]string{"CERT_ISSUER_APP_OPENBAO_PKI_MOUNT", mount},
			[2]string{"CERT_ISSUER_REGISTRY_ONLY_ENABLED", "true"},
			[2]string{"CERT_ISSUER_CREATE_SERVICE_ENROLLMENT_ONLY", "false"},
			[2]string{"CERT_ISSUER_SERVICE_CLIENT_PKI_ENABLED", "true"},
		)
	}
	for _, pair := range required {
		f := fields[pair[0]]
		if f["value"] != pair[1] || f["valueFrom"] != nil {
			return environmentCreateBootstrapBlocker("invalid final CertIssuer setting " + pair[0])
		}
	}
	if f := fields["CERT_ISSUER_TRUSTED_HEADER_ENABLED"]; f != nil && (f["value"] != "false" || f["valueFrom"] != nil) {
		return environmentCreateBootstrapBlocker("final App issuer requires direct client certificate authentication")
	}
	return nil
}

func verifyCreateAppMTLS(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime) error {
	e, b := runtime.Execution, runtime.Backend
	if err := e.Check(ctx); err != nil {
		return err
	}
	if e.Store != b.Store || b.Store.Environment != cfg.Environment || e.Journal.Stack != "video-cloud-"+cfg.Environment || cfg.Values["CLOUD_STACK_NAME"] != e.Journal.Stack {
		return environmentCreateBootstrapBlocker("managed App probe requires the original create owner and selected cluster")
	}
	stage := createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/managed-complete-issuer")
	if stage == nil || stage.Phase != "managed-complete-issuer" || stage.State != "completed" || len(stage.Receipt) == 0 || stage.CompletedAt.IsZero() {
		return environmentCreateBootstrapBlocker("managed App probe requires the completed managed-complete-issuer receipt")
	}
	kube, cleanup, err := b.privateKubeconfig()
	if err != nil {
		return environmentCreateBootstrapBlocker("original Kubernetes identity unavailable for managed App probe")
	}
	defer cleanup()
	workspace := firstNonEmpty(os.Getenv("RTK_CLOUD_DEPLOY_CHECKER_ROOT"), cfg.Workspace)
	if status, err := runDeploymentCertIssuerProbe(ctx, workspace, cfg.Environment, b.Store.ConfigRoot, kube, ""); err != nil {
		return &deploymentplan.Blocker{
			ID: "deployment.create.bootstrap.app-mtls", Resource: "account-manager/certissuer",
			Code: err.CheckCode(), HTTPStatus: status, Cause: err.Error(),
			Next: "inspect the final issuer and original Account Manager identity before continuing the same create journal",
		}
	}
	return e.Check(ctx)
}
