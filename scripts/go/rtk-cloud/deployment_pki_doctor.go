package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The standalone check never enters the qualification/proof lifecycle.
func runPKIDoctorCLI(args []string) error {
	fs := flag.NewFlagSet("deployment pki-doctor", flag.ContinueOnError)
	env := fs.String("environment", "", "dev or staging")
	workspace := fs.String("workspace", "", "workspace checkout")
	timeout := fs.Duration("timeout", defaultCompleteDeploymentTimeout, "overall inspection timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || !supportsPKIMaintenance(*env) || *timeout <= 0 {
		return errors.New("pki-doctor requires --environment dev or staging and a positive timeout")
	}
	cfg, err := resolveDeploymentConfig(*workspace, *env, "")
	if err != nil {
		return err
	}
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(parent, *timeout)
	defer cancel()
	if err = checkEnvironmentExecutionAvailable(ctx, cfg, "upgrade"); err != nil {
		return err
	}
	return checkEnvironmentPKI(ctx, cfg, os.Stdout, nil)
}

type devCRLPreparation func(context.Context, deploymentConfig, io.Writer) error

// No static workload inventory, new identities, or release compilation here.
// An absent maintenance callback means observation only.
func checkEnvironmentPKI(ctx context.Context, cfg deploymentConfig, out io.Writer, prepare devCRLPreparation) error {
	if !supportsPKIMaintenance(cfg.Environment) || cfg.Environment == "staging" && prepare != nil || cfg.Values["CLOUD_STACK_NAME"] != "video-cloud-"+cfg.Environment || cfg.Values["PKI_STATE_BACKEND"] != "openbao" {
		return errors.New("PKI Doctor requires the selected OpenBao generation and observation-only staging checks")
	}
	seconds, err := environmentPKIValidityWindow(cfg.Values)
	if err != nil {
		return err
	}
	timeout, err := environmentRolloutTimeout(cfg.Values)
	if err != nil {
		return err
	}
	r, err := openCRLMaintenanceRuntime(cfg, timeout)
	if err != nil {
		return errors.New("openbao step=environment [PKI_RUNTIME_UNAVAILABLE]")
	}
	return r.runPKIDoctor(ctx, time.Duration(seconds)*time.Second, out, prepare)
}

func (r *maintenanceRuntime) runPKIDoctor(ctx context.Context, window time.Duration, out io.Writer, prepare devCRLPreparation) error {
	fmt.Fprintln(out, "PKI Doctor: checking OpenBao and audit storage")
	if err := r.doctorOpenBao(ctx, prepare != nil); err != nil {
		return err
	}
	var issues []error
	if prepare != nil {
		if err := prepare(ctx, r.cfg, out); err != nil {
			return fmt.Errorf("deployment.crl.preflight: %w", err)
		}
	} else {
		due, err := r.crlsNeedingMaintenance(ctx, time.Now().UTC().Add(window))
		if err != nil {
			return fmt.Errorf("registry step=crl [CRL_INVENTORY_FAILED]: %w", err)
		}
		if len(due) > 0 {
			for _, d := range due {
				code := "CRL_WINDOW_SHORT"
				if d.Pending {
					code = "CRL_JOURNAL_INCOMPLETE"
				}
				issues = append(issues, fmt.Errorf("issuer=%s step=crl [%s]", d.Issuer, code))
			}
		}
	}
	fmt.Fprintln(out, "PKI Doctor: checking original workload identities, leases and renewal routes")
	if err := r.doctorOwners(ctx, time.Now().UTC().Add(window), out, prepare != nil); err != nil {
		issues = append(issues, err)
	}
	if len(issues) > 0 {
		return errors.Join(issues...)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintln(out, "PKI Doctor: READY (diagnostic only)")
	return nil
}

func (r *maintenanceRuntime) doctorOpenBao(ctx context.Context, repair bool) error {
	ns := r.cfg.Values["CLOUD_STACK_NAME"] + "-secrets"
	sts, err := r.read(ctx, "StatefulSet/"+ns+"/openbao")
	if err != nil || sts == nil {
		return errors.New("openbao step=owner [OPENBAO_OWNER_UNKNOWN]")
	}
	pod, err := r.read(ctx, "Pod/"+ns+"/openbao-0")
	if err != nil || pod == nil || validateOpenBaoPodOwner(sts, pod) != nil {
		return errors.New("openbao step=owner [OPENBAO_POD_MISMATCH]")
	}
	exec := func(input []byte, cmd ...string) ([]byte, error) {
		args := []string{"--namespace", ns, "exec", "openbao-0", "--container", "openbao"}
		if input != nil {
			args = append(args, "-i")
		}
		return r.command(ctx, input, append(append(args, "--"), cmd...)...)
	}
	status, err := exec(nil, "env", "BAO_ADDR=https://127.0.0.1:8200", "BAO_TLS_SERVER_NAME=openbao."+ns+".svc", "bao", "status", "-format=json")
	var s struct {
		Initialized bool
		Sealed      *bool
	}
	if json.Unmarshal(status, &s) != nil || !s.Initialized || s.Sealed == nil {
		return errors.New("openbao step=status [OPENBAO_STATUS_UNKNOWN]")
	}
	if *s.Sealed {
		return errors.New("openbao step=status [OPENBAO_SEALED]")
	}
	if err != nil {
		return errors.New("openbao step=status [OPENBAO_STATUS_FAILED]")
	}
	// Share the rotation worker's own pressure and archive policy.
	if repair {
		if _, err := exec([]byte(devOpenBaoAudit), "/bin/sh", "-s", "once"); err != nil {
			return errors.New("openbao step=audit [AUDIT_MAINTENANCE_FAILED]")
		}
	}
	if _, err := exec([]byte(devOpenBaoAudit), "/bin/sh", "-s", "check"); err != nil {
		return errors.New("openbao step=audit [AUDIT_VOLUME_OR_WRITER_UNHEALTHY]")
	}
	return nil
}

func (r *maintenanceRuntime) doctorInventory(ctx context.Context, kind string) ([]deploymentplan.Object, error) {
	raw, err := r.command(ctx, nil, "get", kind, "--all-namespaces", "-o", "json")
	var list struct{ Items []deploymentplan.Object }
	if err != nil || json.Unmarshal(raw, &list) != nil || len(list.Items) == 0 {
		return nil, fmt.Errorf("kubernetes step=%s [PKI_INVENTORY_UNAVAILABLE]", kind)
	}
	return list.Items, nil
}

func (r *maintenanceRuntime) doctorOwners(ctx context.Context, until time.Time, out io.Writer, maintain bool) error {
	deployments, err := r.doctorInventory(ctx, "deployments")
	if err != nil {
		return err
	}
	generation, sources, err := environmentCustodyAdmissionWorkloads(r.cfg, deployments)
	if err != nil {
		return err
	}
	binding, err := readEnvironmentCustodyBootstrapBinding(r.cfg, r.store, generation)
	if err != nil || binding == nil || len(binding.Owners) == 0 {
		return errors.New("custody step=binding [ORIGINAL_BINDING_UNAVAILABLE]")
	}
	mqtt, err := environmentCustodyAdmissionMQTTRoot(r.cfg, r.store, generation)
	if err != nil {
		return err
	}
	inventory, err := r.doctorSnapshot(ctx, generation, maintain)
	if err != nil {
		return err
	}
	err = r.inspectDoctorOwners(ctx, inventory, binding, sources, mqtt, until, out)
	if !maintain || err == nil {
		return err
	}
	// A normal owner already renews at two-thirds of leaf lifetime. Never
	// issue from this process. Allow exactly one timer tick plus its request
	// deadline, only if every finding is an otherwise-admitted short leaf.
	return awaitDoctorRenewal(ctx, err, out, func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}, func(names []string) error {
		// Refresh the live Pod/Lease snapshot. Only inspect the affected owners.
		inv, err := r.doctorSnapshot(ctx, generation, false)
		if err != nil {
			return err
		}
		seconds, err := environmentPKIValidityWindow(r.cfg.Values)
		if err != nil {
			return err
		}
		var failures []error
		for _, o := range binding.Owners {
			if slices.Contains(names, o.ID) {
				failures = append(failures, r.doctorOwner(ctx, inv, binding, o, sources[o.Namespace+"/"+o.ID], mqtt, inv.now.Add(time.Duration(seconds)*time.Second), true))
			}
		}
		return errors.Join(failures...)
	})
}

// Allow a small lead on the writer clock only. Never extend the expiry.
const doctorLeaseFutureTolerance = 10 * time.Second

type doctorInventory struct {
	maintain   bool
	pods       []deploymentplan.Object
	leases     map[string]deploymentplan.Object
	generation string
	now        time.Time
	leaseDate  time.Time
}

func (r *maintenanceRuntime) doctorSnapshot(ctx context.Context, generation string, maintain bool) (doctorInventory, error) {
	pods, err := r.doctorInventory(ctx, "pods")
	if err != nil {
		return doctorInventory{}, err
	}
	leases, err := r.doctorInventory(ctx, "leases.coordination.k8s.io")
	if err != nil {
		return doctorInventory{}, err
	}
	leaseDate, err := r.backend.doctorLeaseClock(ctx)
	if err != nil {
		return doctorInventory{}, err
	}
	inventory := doctorInventory{leaseDate: leaseDate, maintain: maintain, pods: pods, leases: map[string]deploymentplan.Object{}, generation: generation, now: time.Now().UTC()}
	for _, lease := range leases {
		inventory.leases[deploymentplan.ID(lease)] = lease
	}
	return inventory, nil
}

func (r *maintenanceRuntime) inspectDoctorOwners(ctx context.Context, inv doctorInventory, binding *environmentCustodyBinding, sources map[string]deploymentplan.Object, mqtt string, until time.Time, out io.Writer) error {
	workers := registrationRenewalWorkloads(r.cfg.Values)
	var problems []error
	seen := map[string]bool{}
	for _, o := range binding.Owners {
		seen[o.Namespace+"/"+o.ID] = true
	}
	for key := range sources {
		if !seen[key] {
			problems = append(problems, fmt.Errorf("%s step=owner [UNBOUND_WORKLOAD]", key))
		}
	}
	for _, name := range workers {
		if !seen[r.cfg.Values["CLOUD_STACK_NAME"]+"-video-cloud/"+name] {
			problems = append(problems, fmt.Errorf("%s step=owner [REGISTRATION_OWNER_MISSING]", name))
		}
	}
	// Keep the formal check's concurrency limit, but collect every independent
	// failure. Only cancellation of the whole operation stops dispatch.
	rows := make([]error, len(binding.Owners))
	err := runCustodyAdmissionInspections(ctx, len(rows), func(ctx context.Context, i int) error {
		o := binding.Owners[i]
		rows[i] = r.doctorOwner(ctx, inv, binding, o, sources[o.Namespace+"/"+o.ID], mqtt, until, slices.Contains(workers, o.ID))
		return nil
	})
	if err != nil {
		return err
	}
	for i, issue := range rows {
		if issue != nil {
			problems = append(problems, issue)
		} else {
			fmt.Fprintf(out, "PKI Doctor: %s verified\n", binding.Owners[i].ID)
		}
	}
	return errors.Join(problems...)
}

func (r *maintenanceRuntime) doctorOwner(ctx context.Context, inv doctorInventory, binding *environmentCustodyBinding, o environmentCustodyOwnerBinding, source deploymentplan.Object, mqtt string, until time.Time, probe bool) error {
	problem := func(step, code string) error { return fmt.Errorf("%s/%s step=%s [%s]", o.Namespace, o.ID, step, code) }
	if source == nil || source["serviceAccountName"] != o.ServiceAccount {
		return problem("binding", "OWNER_MISMATCH")
	}
	records, err := environmentCustodyAdmissionRecords(binding, o, mqtt)
	if err != nil || len(records) == 0 {
		return problem("binding", "CREDENTIAL_PURPOSE_INVALID")
	}
	prefix := r.cfg.Environment + "/" + inv.generation + "/" + o.ID
	var pod, c deploymentplan.Object
	for _, p := range inv.pods {
		m := deploymentplan.Map(p["metadata"])
		spec := deploymentplan.Map(p["spec"])
		if m["namespace"] != o.Namespace || m["deletionTimestamp"] != nil || spec["serviceAccountName"] != o.ServiceAccount || deploymentplan.Map(p["status"])["phase"] != "Running" {
			continue
		}
		for _, v := range certIssuerObjectList(spec["containers"]) {
			container := deploymentplan.Map(v)
			if mqttFoundationEnv(container, "PKI_STATE_RECORD_PREFIX") != prefix || !maintenanceConsumerRunning(p, deploymentplan.String(container["name"])) {
				continue
			}
			if mqttFoundationEnv(container, "PKI_STATE_OPENBAO_ROLE") != environmentCustodyRoleName(prefix) {
				return problem("binding", "POD_SCOPE_MISMATCH")
			}
			// The EMQX host and broker inspect one owner scope in one Pod.
			// The broker image contains the admission reader. Each credential
			// still needs its own Lease with this exact Pod UID.
			if pod != nil {
				if o.ID != "mqtt-pki" || deploymentplan.String(m["uid"]) != deploymentplan.String(deploymentplan.Map(pod["metadata"])["uid"]) ||
					!((c["name"] == "mqtt" && container["name"] == "pkibroker") || (c["name"] == "pkibroker" && container["name"] == "mqtt")) {
					return problem("owner", "AMBIGUOUS_RUNNING_OWNER")
				}
				if c["name"] == "pkibroker" {
					continue
				}
			}
			pod, c = p, container
		}
	}
	if pod == nil {
		return problem("owner", "NO_RUNNING_OWNER")
	}
	meta := deploymentplan.Map(pod["metadata"])
	uid := deploymentplan.String(meta["uid"])
	if uid == "" {
		return problem("binding", "POD_SCOPE_MISMATCH")
	}
	var issues []error
	if (o.ID == "certissuer" || o.ID == "pki-controller") && !staleIdentityPodReady(pod, true) {
		issues = append(issues, problem("service", "PKI_SERVICE_NOT_READY"))
	}
	duration, err := time.ParseDuration(r.cfg.Values["PKI_STATE_LEASE_DURATION"])
	if err != nil || duration <= 0 {
		return problem("lease", "LEASE_CONFIG_INVALID")
	}
	// HTTP Date has whole-second precision. An active lease must cover
	// the whole sampled second, regardless of the local clock.
	expiresNoEarlierThan := inv.leaseDate.Add(time.Second)
	latestRenewal := inv.leaseDate.Add(doctorLeaseFutureTolerance)
	exported := -1
	for index, rec := range records {
		key := "Lease/" + o.Namespace + "/" + environmentCustodyLeaseName(prefix, rec.Path)
		lease := inv.leases[key]
		spec := deploymentplan.Map(lease["spec"])
		holder := deploymentplan.String(spec["holderIdentity"])
		renewed, parseErr := time.Parse(time.RFC3339Nano, deploymentplan.String(spec["renewTime"]))
		invalid := parseErr != nil || inv.leaseDate.IsZero() || spec["leaseDurationSeconds"] != duration.Seconds() || renewed.After(latestRenewal)
		switch {
		case lease == nil:
			issues = append(issues, problem("lease/"+rec.Subject, "LEASE_MISSING"))
		case doctorExportedAPIServer(r.cfg.Environment, o, rec, pod, c):
			// The export writer releases this Lease. A running API serves
			// the published Secret and must prove the admitted leaf below.
			if exported >= 0 || holder != "" || invalid {
				issues = append(issues, problem("lease/"+rec.Subject, "EXPORT_LEASE_NOT_RELEASED"))
			}
			exported = index
		case !strings.HasPrefix(holder, uid+":") || len(holder) <= len(uid)+1:
			issues = append(issues, problem("lease/"+rec.Subject, "LEASE_HOLDER_MISMATCH"))
		case invalid || renewed.Add(duration).Before(expiresNoEarlierThan):
			issues = append(issues, problem("lease/"+rec.Subject, "LEASE_STALE_OR_INVALID"))
		}
	}
	exec := func(script string, args ...string) ([]byte, error) {
		cmd := []string{"--namespace", o.Namespace, "exec", deploymentplan.String(meta["name"]), "--container", deploymentplan.String(c["name"]), "--", "/bin/sh", "-ec", script, "doctor", uid, prefix}
		return r.command(ctx, nil, append(cmd, args...)...)
	}
	if probe {
		if _, err := exec(doctorRenewalProbe, "certissuer."+o.Namespace+".svc"); err != nil {
			issues = append(issues, problem("certissuer:18445", "RENEWAL_TLS_UNREACHABLE"))
		}
	}
	batch := environmentCustodyAdmissionBatch{ValidUntil: until, Records: records}
	raw, _ := json.Marshal(batch)
	var admitted []environmentCustodyPublicState
	args := []string{string(raw)}
	if exported >= 0 {
		args = append(args, "fingerprints")
	}
	data, err := exec(doctorAdmissionProbe, args...)
	if err == nil && strings.TrimSpace(string(data)) == "NO_NATIVE_HELPER" {
		// Some images do not package the inspector. Use the existing isolated
		// reader with the workload's original read-only scope in that case only.
		image, e := environmentHealthControllerImage(ctx, r.cfg, r.read)
		if e == nil {
			job, e := environmentCustodyAdmissionJob(r.cfg, binding, o, source, image, "", batch)
			if e == nil {
				admitted, e = runEnvironmentCustodyAdmission(ctx, r.backend, job, o.Namespace, batch)
			}
			err = e
		} else {
			err = e
		}
	} else if err == nil && bytes.HasPrefix(data, []byte(doctorV1)) {
		diagnosis, short := decodeDoctorDiagnosis(data, batch, o.ID)
		if short && inv.maintain && len(issues) == 0 && probe {
			return &doctorShortWindow{owner: o.ID, issue: diagnosis}
		}
		issues = append(issues, diagnosis)
	} else if err == nil {
		admitted, err = decodeCustodyAdmission(data, batch)
	}
	if err == nil && exported >= 0 {
		rec := records[exported]
		if exported >= len(admitted) || admitted[exported].Pending {
			issues = append(issues, problem("server/"+rec.Subject, "SERVER_EXPORT_UNVERIFIED"))
		} else if _, e := exec(doctorServingProbe, rec.Subject, admitted[exported].Fingerprint); e != nil {
			issues = append(issues, problem("server/"+rec.Subject, "SERVER_EXPORT_MISMATCH"))
		}
	}
	if err != nil {
		code := "CREDENTIAL_ADMISSION_FAILED"
		if errors.Is(err, context.DeadlineExceeded) {
			code = "CREDENTIAL_INSPECTION_TIMEOUT"
		}
		if errors.Is(err, context.Canceled) {
			code = "CREDENTIAL_INSPECTION_CANCELLED"
		}
		issues = append(issues, problem("openbao/registry/window", code))
	}
	return errors.Join(issues...)
}

func doctorExportedAPIServer(environment string, o environmentCustodyOwnerBinding, rec environmentCustodyAdmissionRecord, pod, c deploymentplan.Object) bool {
	if (o.ID != "video-cloud-api-pki" && o.ID != "video-cloud-api-app-pki") || o.Namespace != "video-cloud-"+environment+"-video-cloud" ||
		rec.Domain != "service" || rec.Subject != o.ID+"."+o.Namespace+".svc" ||
		mqttFoundationEnv(c, "VIDEO_CLOUD_API_TLS_CERT_PATH") != "/run/pki-server/tls.crt" || mqttFoundationEnv(c, "VIDEO_CLOUD_API_TLS_KEY_PATH") != "/run/pki-server/tls.key" {
		return false
	}
	mount := managedNamedField(c["volumeMounts"], "pki-server")
	volume := managedNamedField(deploymentplan.Map(pod["spec"])["volumes"], "pki-server")
	return mount["mountPath"] == "/run/pki-server" && mount["readOnly"] == true &&
		deploymentplan.Map(volume["secret"])["secretName"] == o.ID+"-tls"
}

const doctorServingProbe = doctorOwnerGuard + `fingerprint() {
  openssl x509 -noout -fingerprint -sha256 | cut -d= -f2 | tr -d ':' | tr A-F a-f
}
test -n "$4"
test "$(fingerprint < "$VIDEO_CLOUD_API_TLS_CERT_PATH")" = "$4"
rc=0
peer=$(timeout 5 openssl s_client -connect 127.0.0.1:8443 -servername "$3" </dev/null 2>/dev/null) || rc=$?
test "$rc" -le 1
test "$(printf '%s\n' "$peer" | fingerprint)" = "$4"`

const doctorOwnerGuard = `test "$PKI_STATE_POD_UID" = "$1"
test "$PKI_STATE_RECORD_PREFIX" = "$2"
`
const doctorAdmissionProbe = doctorOwnerGuard + `if ! test -x /app/serviceidentity-bootstrap || test -z "${PKI_DATABASE_URL:-$VIDEO_CLOUD_DB_DSN}"; then
 echo NO_NATIVE_HELPER
 exit 0
fi
export PKI_DATABASE_URL="${PKI_DATABASE_URL:-$VIDEO_CLOUD_DB_DSN}"
export PGOPTIONS="-c default_transaction_read_only=on"
if test "${4:-}" != fingerprints && /app/serviceidentity-bootstrap --deployment-capabilities | grep -q '"dev-pki-diagnostics-v1"'; then
 printf 'PKI_DOCTOR_V1\n'
 exec /app/serviceidentity-bootstrap diagnose-admitted-batch "$3"
fi
exec /app/serviceidentity-bootstrap inspect-admitted-batch "$3"`

// Verify the server chain and hostname without submitting a certificate
// request. Mutual authentication and actual issuance remain owner operations.
const doctorRenewalProbe = doctorOwnerGuard + `test "$PKI_REGISTRATION_RENEWAL_URL" = "https://$3:18445"
test -s "$PKI_REGISTRATION_RENEWAL_TLS_CA"
rc=0
reply=$(timeout 5 openssl s_client -connect "$3:18445" -servername "$3" -verify_hostname "$3" -verify_return_error -CAfile "$PKI_REGISTRATION_RENEWAL_TLS_CA" </dev/null 2>&1) || rc=$?
# CertIssuer can request its client certificate after the server handshake.
# Reject timeouts and all other failures, even with a verified peer.
if [ "$rc" -ne 0 ]; then
 test "$rc" -eq 1
 printf '%s\n' "$reply" | grep -qi 'alert certificate required'
fi
printf '%s\n' "$reply" | grep -q 'BEGIN CERTIFICATE'
printf '%s\n' "$reply" | grep -q 'Verify return code: 0 (ok)'`

const doctorV1 = "PKI_DOCTOR_V1\n"

type doctorShortWindow struct {
	owner string
	issue error
}

func (e *doctorShortWindow) Error() string { return e.issue.Error() }

func awaitDoctorRenewal(ctx context.Context, err error, out io.Writer, wait func(context.Context, time.Duration) error, recheck func([]string) error) error {
	group, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return err
	}
	var names []string
	for _, problem := range group.Unwrap() {
		short, ok := problem.(*doctorShortWindow)
		if !ok {
			return err
		}
		names = append(names, short.owner)
	}
	if len(names) == 0 {
		return err
	}
	fmt.Fprintf(out, "PKI Doctor: waiting one native renewal cycle for %s\n", strings.Join(names, ", "))
	if e := wait(ctx, time.Minute+20*time.Second); e != nil {
		return errors.Join(err, e)
	}
	if e := ctx.Err(); e != nil {
		return errors.Join(err, e)
	}
	return recheck(names)
}

func decodeDoctorDiagnosis(raw []byte, batch environmentCustodyAdmissionBatch, owner string) (error, bool) {
	var rows []struct {
		Subject string `json:"subject"`
		Code    string `json:"code"`
		Issuer  string `json:"issuer,omitempty"`
	}
	invalid := fmt.Errorf("%s step=diagnosis [INVALID_DIAGNOSTIC_RESULT]", owner)
	if len(raw) > 64<<10 || !bytes.HasPrefix(raw, []byte(doctorV1)) || decodeEnvironmentJSON(raw[len(doctorV1):], &rows) != nil || len(rows) == 0 || len(rows) != len(batch.Records) {
		return invalid, false
	}
	var errs []error
	short := true
	for i, row := range rows {
		record := batch.Records[i]
		if row.Subject != record.Subject || row.Issuer != "" && !environmentPreflightDigest.MatchString(row.Issuer) {
			return invalid, false
		}
		switch row.Code {
		case "OK", "CERT_WINDOW_SHORT", "REGISTRY_ADMISSION_DENIED", "TRUST_WINDOW_DENIED":
			if row.Issuer == "" {
				return invalid, false
			}
			if row.Code == "OK" {
				continue
			}
		case "CERT_EXPIRED", "CERT_INVALID", "CUSTODY_READ_FAILED":
		default:
			return invalid, false
		}
		if row.Code != "CERT_WINDOW_SHORT" || record.Domain != "" {
			short = false
		}
		errs = append(errs, fmt.Errorf("%s subject=%s issuer_sha256=%s step=admission [%s]", owner, record.Subject, firstNonEmpty(row.Issuer, "unknown"), row.Code))
	}
	return errors.Join(errs...), short && len(errs) > 0
}
