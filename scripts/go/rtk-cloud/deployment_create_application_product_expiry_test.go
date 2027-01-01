package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestApplicationProductExpiry(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, r, s, b := applicationProductsFixture(t, env)
			a := r.renewal
			before := deploymentplan.Digest([]any{e.Journal, b.writes, a.recovery})
			now := time.Now().UTC()
			intent := a.recovery.RenewedIntent
			saved := managedSessionState{Session: intent.SessionID, Issuer: intent.IssuerID, Root: intent.RootSHA, Subjects: slices.Clone(a.pending), Fingerprint: deploymentplan.Digest("product"), Status: "active", Expires: now.Add(-12 * time.Hour)}
			for _, status := range []string{"active", "expired"} {
				current := saved
				current.Status = status
				expired, err := a.productExpired(s, saved, current, 0, now)
				if !expired || err != nil {
					t.Fatal(status, err)
				}
				for _, f := range []func(*managedSessionState){
					func(v *managedSessionState) { v.Session = a.source.Session },
					func(v *managedSessionState) { v.Fingerprint = a.prior.State.Fingerprint },
					func(v *managedSessionState) { v.Root = deploymentplan.Digest("another") },
					func(v *managedSessionState) { v.Issuer = "other" },
					func(v *managedSessionState) { v.Subjects = v.Subjects[:4] },
					func(v *managedSessionState) { v.Expires = v.Expires.Add(-time.Second) },
					func(v *managedSessionState) { v.Status = "sealed" },
					func(v *managedSessionState) { v.OtherActive = 1 },
				} {
					bad := current
					f(&bad)
					if ok, err := a.productExpired(s, saved, bad, 0, now); ok || err == nil || !strings.Contains(err.Error(), "renewal.identity") {
						t.Fatal("expected identity error", err)
					}
				}
				current.Installed = []string{a.pending[0]}
				if ok, err := a.productExpired(s, saved, current, 0, now); ok || err == nil || !strings.Contains(err.Error(), "renewal.acks") {
					t.Fatal("ACK replay", err)
				}
			}
			if ok, err := a.productExpired(s, saved, saved, 1, now); ok || err == nil || !strings.Contains(err.Error(), "renewal.expired") {
				t.Fatal("expiry during observation", err)
			}
			if err := a.checkSuccessor(s, saved, now, false); err == nil || !strings.Contains(err.Error(), "renewal.expired") {
				t.Fatal("expired authorization reused", err)
			}
			foreign := intent
			foreign.RootSHA = deploymentplan.Digest("foreign root")
			if err := a.inheritProductSession(e.Journal.PlanSHA256, r.products, foreign); err == nil || !strings.Contains(err.Error(), "renewal.identity") {
				t.Fatal("foreign intent", err)
			}
			saved.Expires = now.Add(time.Hour)
			if ok, err := a.productExpired(s, saved, saved, 1, now); ok || err != nil {
				t.Fatal("active", err)
			}
			if ok, err := a.productExpired(s, saved, saved, 0, now); ok || err == nil {
				t.Fatal("inconsistent count")
			}
			if len(e.Journal.Entries) != 217 || before != deploymentplan.Digest([]any{e.Journal, b.writes, a.recovery}) {
				t.Fatal("history changed")
			}
		})
	}
}

func TestApplicationProductExpiry217(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, r, s, b := applicationProductsFixture(t, env)
			a := r.renewal
			birth, err := bindApplicationProductReader(e, s, a)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			before := deploymentplan.Digest([]any{e.Journal, b.writes})
			cfg, _, _, _, now := applicationRenewalFixture(t, env)
			p := &expiredProductSession{Birth: *birth, Intent: a.recovery.RenewedIntent}
			p.State = managedSessionState{Session: p.Intent.SessionID, Issuer: p.Intent.IssuerID, Root: p.Intent.RootSHA, Fingerprint: deploymentplan.Digest("third"), Status: "active", Expires: now.Add(-time.Hour), Subjects: slices.Clone(a.pending)}
			p.Observed.Cleanup.SessionID = p.Intent.SessionID
			a.expiredProduct = p
			r.allClients = deploymentplan.Digest("full-inventory")
			r.clients = deploymentplan.Digest("core-inventory")
			r.productCRLSHA = deploymentplan.Digest("qualified-product-crls")
			r.routingSHA, r.publicCRLReview = deploymentplan.Digest("routing"), deploymentplan.Digest("crl")
			r.crls = &applicationCRLs{digests: map[string]string{"issuer": deploymentplan.Digest("root")}}
			installed := &environmentProductIdentitySession{Ceremony: s}
			for _, subject := range a.pending {
				installed.Outputs = append(installed.Outputs, environmentProductIdentityReceipt{Subject: subject, CertificateSHA256: deploymentplan.Digest(subject)})
			}
			r.records = &applicationProductRecords{installed: installed, readerSHA: birth.PlanSHA256}
			frozen := deploymentplan.Digest(installed)
			rec := &a.recovery
			rec.Review = a.prior.Review
			rec.RenewedIntent = rec.Intent
			if err := a.selectSuccessor(e, r.allClients); err != nil {
				t.Fatal(err)
			}
			if rec.Review == birth.Review || rec.RenewedIntent.SessionID == birth.SessionID || len(rec.StaleSeeds) != 2 || !slices.Equal(rec.RenewedIntent.Subjects, []string{"service:mqtt", "service:ota", "service:shadow", "service:video-storage", "service:webrtc"}) {
				t.Fatal("wrong scope")
			}
			a.mount = applicationMount{ReaderUID: birth.ReaderUID, Node: "original-node", NodeUID: "original-node-uid", ClaimUID: "original-claim"}
			def := applicationSessionDefinitionFixture(t, env, a)
			if err = a.mount.pin(def.Object); err != nil {
				t.Fatal(err)
			}
			defs := []deploymentplan.Definition{def}
			plan := &environmentCreatePlan{Environment: env, Stack: e.Journal.Stack, ConfigurationSHA256: deploymentplan.Digest(cfg)}
			plan.Release.WorkspaceRevision = strings.Repeat("a", 40)
			input := deploymentplan.Inputs{Environment: env, Stack: e.Journal.Stack, Operation: "scoped", ConfigurationSHA256: plan.ConfigurationSHA256, ReleaseSHA256: deploymentplan.Digest(plan.Release), BindingsSHA256: environmentCreateStageBindingsSHA(a.stage(), defs)}
			rec.Candidate, err = deploymentplan.Compile(input, defs, nil)
			if err != nil {
				t.Fatal(err)
			}
			rt := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, applicationResume: r, ServiceCeremony: &s}
			bindings := environmentIdentityBindings{ProductIdentities: &environmentFreshProductBinding{ParentSHA256: e.Journal.PlanSHA256, ScopeSHA256: r.products.scope, SessionID: birth.SessionID, IssuerID: rec.RenewedIntent.IssuerID}}
			admit := func(proof string) error { return r.authorizeProductWorkload(ctx, rt, plan, bindings, proof) }
			if err = admit(""); err != nil {
				t.Fatal(err)
			}
			proof := r.proof
			if a.authorized != "" || !environmentPreflightDigest.MatchString(proof) {
				t.Fatal("qualification granted execution")
			}
			blocked := func(context.Context, string, []deploymentplan.Definition) error {
				t.Fatal("unexpected write")
				return nil
			}
			if _, err = resumeApplicationProducts(ctx, cfg, plan, e, &rt, blocked); err == nil {
				t.Fatal("execution without GO")
			}
			if err = admit(proof); err != nil {
				t.Fatal(err)
			}
			for _, field := range []*string{&r.allClients, &p.Birth.ReaderUID, &rec.OriginalKeySHA, &rec.OriginalCSRSHA, &plan.Release.WorkspaceRevision, &installed.Outputs[0].CertificateSHA256, &a.mount.NodeUID} {
				old := *field
				*field = deploymentplan.Digest("drift")
				if err = admit(proof); err == nil || a.authorized != "" {
					t.Fatal("stale proof")
				}
				*field = old
			}
			if err = admit(proof); err != nil {
				t.Fatal(err)
			}
			if ok, err := consumeApplicationProducts(ctx, e, rt); ok || err == nil {
				t.Fatal("skipped required renewal")
			}
			if len(e.Journal.Entries) != 217 || before != deploymentplan.Digest([]any{e.Journal, b.writes}) || frozen != deploymentplan.Digest(installed) || len(a.source.Installed) != 8 || !slices.Equal(a.prior.State.Installed, []string{factoryACKSubject}) {
				t.Fatal("changed original history")
			}
			// An uncertain Job response cannot be submitted a second time.
			rt.ServiceSessionRecovery = rec
			starts := 0
			r.execute = func(_ context.Context, stage string, child *deploymentplan.Plan) error {
				starts++
				if stage != a.stage() || child.SHA256() != rec.Candidate.SHA256() {
					t.Fatal("unexpected child")
				}
				return sessionBlock("unknown", "lost reply")
			}
			writer := a.sessionStages(rt, blocked)
			send := func() error {
				return writer(ctx, a.stage(), []deploymentplan.Definition{{Object: rec.Candidate.Resources[0].Desired}})
			}
			if send() == nil || send() == nil || starts != 1 {
				t.Fatal("duplicate renewal")
			}
		})
	}
}
