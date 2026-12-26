package deploymentplan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ExportRetirement is a review of one interrupted temporary reader, never a
// general permission to clear in-flight writes. A change requires a new review.
type ExportRetirement struct {
	PlanSHA, JournalSHA, ID, UID, State, ResourceVersion string
}

var exportReaderName = regexp.MustCompile(`^pki-export-video-cloud-api-(app-)?pki-[0-9a-f]{12}$`)

func (p *Plan) isExportRetirement() bool {
	if p == nil || p.Version != Version || p.Operation != "scoped" || p.Stack != "video-cloud-"+p.Environment || len(p.Resources) != 1 {
		return false
	}
	return p.Resources[0].IsExportRetirement(p.Environment)
}

func (r Resource) IsExportRetirement(environment string) bool {
	if environment != "dev" && environment != "staging" {
		return false
	}
	name, ok := strings.CutPrefix(r.ID, "Deployment/video-cloud-"+environment+"-video-cloud/")
	return ok && exportReaderName.MatchString(name) && r.Action == "retire" && r.Phase == "retirement" && r.UID != "" && r.ID == ID(r.Baseline) && r.ID == ID(r.Desired)
}

func (p *Plan) exportFailure(root string) (*retainedExecutionEvidence, error) {
	bad := existingExecutionEvidenceBlocker()
	if !p.isExportRetirement() || !filepath.IsAbs(root) {
		return nil, bad
	}
	r := p.Resources[0]
	dir := filepath.Join(root, "deployment", "rollback", p.SHA256())
	for d := dir; ; d = filepath.Dir(d) {
		info, err := os.Lstat(d)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			return nil, bad
		}
		if d == filepath.Clean(root) {
			break
		}
	}
	plan, err := readPrivateExecutionEvidence(filepath.Join(dir, "plan.json"))
	expected, marshalErr := json.Marshal(p)
	if err != nil || marshalErr != nil || !bytes.Equal(plan, expected) {
		return nil, bad
	}
	raw, err := readPrivateExecutionEvidence(filepath.Join(dir, "journal.json"))
	var j Journal
	if err != nil || json.Unmarshal(raw, &j) != nil || j.Owners == nil || len(j.Owners) != 0 || j.InFlight != r.ID || j.Failed != r.ID || len(j.Completed) != 0 || j.AcceptanceStarted || j.Accepted || len(j.RejectedCreates) != 0 || j.PlanSHA256 != p.SHA256() {
		return nil, bad
	}
	canonical, err := json.Marshal(j)
	if err != nil || !bytes.Equal(raw, canonical) {
		return nil, bad
	}
	return &retainedExecutionEvidence{planRaw: plan, journalRaw: raw, journal: j}, nil
}

func (p *Plan) ReviewExportRetirement(ctx context.Context, b Backend, root string) (ExportRetirement, error) {
	var review ExportRetirement
	parent, ok := b.(ParentExecutionBackend)
	if !ok || ctx.Err() != nil || parent.CheckParentExecution(ctx, p, root) != nil {
		return review, existingExecutionEvidenceBlocker()
	}
	failure, err := p.exportFailure(root)
	if err != nil {
		return review, err
	}
	r := p.Resources[0]
	live, err := b.Read(ctx, r.ID)
	if err != nil {
		return review, err
	}
	review = ExportRetirement{PlanSHA: p.SHA256(), JournalSHA: rejectedCreateDigest(failure.journalRaw), ID: r.ID, UID: r.UID, State: "absent"}
	if live == nil {
		return review, ctx.Err()
	}
	if Map(live["metadata"])["deletionTimestamp"] != nil {
		review.State = "terminating"
		return review, recordedRetirementResponseMatches(r, r.UID, live)
	}
	if _, err := r.Body(live); err != nil {
		return review, err
	}
	review.ResourceVersion = String(Map(live["metadata"])["resourceVersion"])
	review.State = "present"
	if review.ResourceVersion == "" {
		return review, existingExecutionEvidenceBlocker()
	}
	if _, err := os.Lstat(review.attempt(root)); !errors.Is(err, os.ErrNotExist) {
		return review, blocked("deployment.retirement", r.ID, "an earlier conditional cleanup request remains uncertain", "observe the original owner and reconcile before any further write")
	}
	return review, ctx.Err()
}

func (v ExportRetirement) attempt(root string) string {
	return filepath.Join(root, "deployment", "rollback", v.PlanSHA, "export-retirement-attempt.json")
}

// Bind both reads of the failed child to the independent review. The second
// occurs under the original process lock, child lock and live cluster Lease.
func (v *ExportRetirement) evidence(ctx context.Context, p *Plan, b Backend, root string, locked bool) (*retainedExecutionEvidence, error) {
	if v == nil {
		return p.resumableEvidence(root)
	}
	current, err := p.ReviewExportRetirement(ctx, b, root)
	if err != nil {
		return nil, err
	}
	if current != *v && !(v.State == "terminating" && current.State == "absent" && current.JournalSHA == v.JournalSHA && current.PlanSHA == v.PlanSHA) {
		return nil, existingExecutionEvidenceBlocker()
	}
	e, err := p.exportFailure(root)
	if err != nil || rejectedCreateDigest(e.journalRaw) != v.JournalSHA {
		return nil, existingExecutionEvidenceBlocker()
	}
	if locked {
		dir := filepath.Dir(v.attempt(root))
		if err := writeExclusiveJSON(filepath.Join(dir, "export-retirement-failed.json"), e.journal); err != nil {
			return nil, err
		}
	}
	if current.State != "present" {
		// A successful deletion observation permits only waiting and acceptance.
		e.journal.InFlight = ""
		e.journal.Owners[v.ID] = v.UID
	}
	return e, nil
}

func (v ExportRetirement) recordAttempt(root string, body Object) error {
	meta := Map(body["metadata"])
	if v.State != "present" || ID(body) != v.ID || meta["uid"] != v.UID || meta["resourceVersion"] != v.ResourceVersion {
		return existingExecutionEvidenceBlocker()
	}
	path := v.attempt(root)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return existingExecutionEvidenceBlocker()
	}
	if err := errors.Join(json.NewEncoder(f).Encode(v), f.Sync(), f.Close()); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (p *Plan) ResumeExportRetirement(ctx context.Context, b Backend, root string, v ExportRetirement, qualify, fence, accept func(context.Context, *Plan) error) error {
	if _, ok := b.(ParentExecutionBackend); !ok {
		return existingExecutionEvidenceBlocker()
	}
	return p.execute(ctx, b, v.PlanSHA, root, qualify, fence, accept, true, RetainedFailure{}, nil, &v)
}

// A missing response does not imply failure or permission to send another
// DELETE. Accept only an absent resource or its exact terminating owner.
func observeInterruptedDelete(ctx context.Context, b Backend, r Resource, writeErr error) error {
	var code interface{ CheckCode() string }
	if ctx.Err() != nil || !errors.As(writeErr, &code) {
		return writeErr
	}
	switch code.CheckCode() {
	case "KUBE_TIMEOUT", "KUBE_RATE_LIMITED", "KUBE_UNAVAILABLE":
	default:
		return writeErr
	}
	live, err := b.Read(ctx, r.ID)
	if err == nil {
		err = recordedRetirementResponseMatches(r, r.UID, live)
	}
	if err != nil {
		return fmt.Errorf("DELETE response uncertain, readback did not prove retirement: %w", errors.Join(writeErr, err))
	}
	return ctx.Err()
}
