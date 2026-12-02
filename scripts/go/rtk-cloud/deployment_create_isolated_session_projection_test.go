package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Only the declared public bootstrap-session request needs this native
// kubelet layout. Other static ConfigMap files remain regular files, preserving
// their existing readonly file-subPath contract. These bytes are not an ACK.
func writeIsolatedBootstrapSessionProjection(tw *tar.Writer, value string, mode, group int64) error {
	if !environmentBootstrapOwnerUUID.MatchString(value) || mode < 0 || mode > 0777 || mode&0022 != 0 || group < 0 {
		return errors.New("native bootstrap-session projection invalid")
	}
	version := "..rtk_" + environmentPreflightBytesSHA256([]byte(value))[:24]
	for _, header := range []*tar.Header{
		{Name: version + "/", Mode: 0750, Uid: 0, Gid: int(group), Typeflag: tar.TypeDir},
		{Name: version + "/" + serviceSessionReferenceKey, Mode: mode, Uid: 0, Gid: int(group), Size: int64(len(value)), Typeflag: tar.TypeReg},
	} {
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(tw, value); err != nil {
				return err
			}
		}
	}
	for _, header := range []*tar.Header{
		{Name: "..data", Linkname: version, Mode: 0777, Uid: 0, Gid: int(group), Typeflag: tar.TypeSymlink},
		{Name: serviceSessionReferenceKey, Linkname: "..data/" + serviceSessionReferenceKey, Mode: 0777, Uid: 0, Gid: int(group), Typeflag: tar.TypeSymlink},
	} {
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
	}
	return nil
}

func isolatedBootstrapSessionOnlyDelta(before, after deploymentplan.Object) (string, error) {
	bad := errors.New("projection refresh is outside the original public session reference")
	if before["kind"] != "ConfigMap" || after["kind"] != "ConfigMap" || deploymentplan.ID(before) != deploymentplan.ID(after) || deploymentplan.String(deploymentplan.Map(before["metadata"])["uid"]) == "" || deploymentplan.Map(before["metadata"])["uid"] != deploymentplan.Map(after["metadata"])["uid"] {
		return "", bad
	}
	a, b := deploymentplan.Projection(before), deploymentplan.Projection(after)
	previous, next := deploymentplan.Map(a["data"]), deploymentplan.Map(b["data"])
	value, ok := next[serviceSessionReferenceKey].(string)
	if previous == nil || next == nil || !ok || !environmentBootstrapOwnerUUID.MatchString(value) {
		return "", bad
	}
	delete(previous, serviceSessionReferenceKey)
	delete(next, serviceSessionReferenceKey)
	if deploymentplan.Digest(a) != deploymentplan.Digest(b) {
		return "", bad
	}
	return value, nil
}

func (m *isolatedDeploymentRuntime) admittedSessionProjection(g *isolatedDeploymentGeneration, before, current deploymentplan.Object, value string) error {
	bad := errors.New("native session projection lacks its original admitted single-key child")
	checkpoint, err := inspectCreateRecoveryCheckpoint(m.c.cfg, m.c.store)
	if err != nil {
		return bad
	}
	original, config, err := loadEnvironmentCreateAdmittedGeneration(m.c.store, checkpoint.Journal.PlanSHA256, checkpoint.Journal.ArtifactSHA256)
	if err != nil || config != deploymentplan.Digest(m.c.cfg) || original.Stack != m.c.cfg.Values["CLOUD_STACK_NAME"] || original.ConfigurationSHA256 != config {
		return bad
	}
	execution := &environmentCreateExecution{Store: m.c.store, owner: checkpoint.Owner, Journal: checkpoint.Journal}
	key := "kubernetes/service-session-reference-" + deploymentplan.Digest(value)[:16]
	for _, entry := range checkpoint.Journal.Entries {
		if entry.Key != key {
			continue
		}
		var plan *deploymentplan.Plan
		var journal deploymentplan.Journal
		if entry.State == "completed" {
			plan, journal, err = acceptedCreateStage(m.c.store, execution, key)
		} else if (entry.State == "pending" || entry.State == "allocated") && len(entry.Receipt) == 0 {
			plan, journal, err = originalCreateChildAtIntent(m.c.store, execution, entry)
		} else {
			return bad
		}
		if err != nil || plan == nil || len(plan.Resources) != 1 || plan.Environment != original.Environment || plan.Stack != original.Stack || plan.ConfigurationSHA256 != original.ConfigurationSHA256 || plan.ReleaseSHA256 != deploymentplan.Digest(original.Release) || journal.PlanSHA256 != plan.SHA256() || journal.InFlight != "" || journal.Failed != "" {
			return bad
		}
		resource := plan.Resources[0]
		uid := deploymentplan.String(deploymentplan.Map(before["metadata"])["uid"])
		if resource.ID != deploymentplan.ID(current) || resource.Action != "update" || resource.UID != uid || resource.Baseline == nil || journal.Owners[resource.ID] != uid || !deploymentplan.Matches(resource.Baseline, before) || !deploymentplan.Matches(before, resource.Baseline) || !deploymentplan.Matches(resource.Desired, current) || !deploymentplan.Matches(current, resource.Desired) {
			return bad
		}
		if _, err := isolatedBootstrapSessionOnlyDelta(resource.Baseline, current); err != nil {
			return bad
		}
		// The actual running host still belongs to its original recorded child.
		var hostPlan deploymentplan.Plan
		var hostJournal deploymentplan.Journal
		if readExecutionJSON(filepath.Join(m.c.store.Root, "deployment/rollback", g.Child, "plan.json"), &hostPlan) != nil || hostPlan.SHA256() != g.Child || readExecutionJSON(filepath.Join(m.c.store.Root, "deployment/rollback", g.Child, "journal.json"), &hostJournal) != nil || hostJournal.PlanSHA256 != g.Child || hostJournal.Owners[g.ID] != g.UID {
			return bad
		}
		bound := false
		for _, r := range hostPlan.Resources {
			if r.ID == g.ID && deploymentplan.Matches(r.Desired, g.Object) {
				bound = true
			}
		}
		if !bound {
			return bad
		}
		return nil
	}
	return bad
}

// This utility publishes only an already-admitted public ConfigMap value.
// It never invokes a PKI endpoint or writes identity/receipt/ACK state. The
// running native OpenBao host independently validates and acknowledges it.
const isolatedBootstrapSessionAtomicWriter = `use strict;
use warnings;
use Fcntl qw(:DEFAULT :mode);
my ($version,$group,$mode)=@ARGV;
die "projection arguments invalid\n" unless $version =~ /^\.\.rtk_[0-9a-f]{24}$/ && $group =~ /^[0-9]+$/ && $mode =~ /^[0-9]+$/;
$group=0+$group; $mode=0+$mode;
die "projection mode invalid\n" if $mode>0777 || ($mode & 0022);
my $value='';
while (length($value)<65) { my $n=sysread(STDIN,my $part,65-length($value)); die "projection input unavailable\n" unless defined($n); last unless $n; $value.=$part; }
die "projection value invalid\n" unless $value =~ /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
my $directory='/volume/'.$version;
my @d=lstat($directory);
if (@d) {die "projection version invalid\n" unless S_ISDIR($d[2]) && !S_ISLNK($d[2]);}
else {mkdir($directory,0750) or die "projection directory unavailable\n"; chown(0,$group,$directory)==1 or die "projection directory owner unavailable\n"; chmod(0750,$directory)==1 or die "projection directory mode unavailable\n";}
my $file=$directory.'/bootstrap-session';
my @f=lstat($file);
if (@f) {
 die "projection file invalid\n" unless S_ISREG($f[2]) && !S_ISLNK($f[2]) && (($f[2]&0777)==$mode) && $f[4]==0 && $f[5]==$group;
 sysopen(my $old,$file,O_RDONLY|O_NOFOLLOW) or die "projection read unavailable\n";
 my $prior=''; my $count=sysread($old,$prior,65); close($old);
 die "projection version content changed\n" unless defined($count) && $prior eq $value;
} else {
 sysopen(my $out,$file,O_CREAT|O_EXCL|O_WRONLY|O_NOFOLLOW,$mode) or die "projection file unavailable\n";
 print {$out} $value or die "projection write unavailable\n";
 close($out) or die "projection close unavailable\n";
 chown(0,$group,$file)==1 or die "projection file owner unavailable\n";
 chmod($mode,$file)==1 or die "projection file mode unavailable\n";
}
my $data='/volume/..data';
my @data=lstat($data);
if (@data) {my $link=readlink($data);die "projection pointer invalid\n" unless defined($link) && $link =~ /^\.\.rtk_[0-9a-f]{24}$/;}
my $key='/volume/bootstrap-session';
my @key=lstat($key);
if (@key) {my $link=readlink($key);die "projection key invalid\n" unless defined($link) && $link eq '..data/bootstrap-session';}
my $temp='/volume/..data_next_'.$$;
if (lstat($temp)) {my $link=readlink($temp);die "projection pending pointer invalid\n" unless defined($link) && $link eq $version;unlink($temp) or die "projection pending cleanup unavailable\n";}
symlink($version,$temp) or die "projection pointer preparation unavailable\n";
rename($temp,$data) or die "projection atomic publication unavailable\n";
symlink('..data/bootstrap-session',$key) or die "projection key publication unavailable\n" unless @key;
die "projection publication invalid\n" unless readlink($data) eq $version && readlink($key) eq '..data/bootstrap-session';
print "ok\n";
`

// The caller holds m.mu. This narrowly models kubelet's atomic ConfigMap
// update; no Pod restart or native identity recreation is involved.
// Report only object identities, never ConfigMap or Secret data. All inputs
// here belong to the isolated Kubernetes fixture.
func isolatedRuntimeInputDifference(before, after map[string]deploymentplan.Object) string {
	var changes []string
	for id, old := range before {
		current, ok := after[id]
		if !ok {
			changes = append(changes, "missing "+id)
		} else if deploymentplan.Digest(isolatedNativeRuntimeObject(old)) != deploymentplan.Digest(isolatedNativeRuntimeObject(current)) {
			changes = append(changes, "changed "+id)
		}
	}
	for id := range after {
		if _, ok := before[id]; !ok {
			changes = append(changes, "added "+id)
		}
	}
	if len(changes) == 0 {
		return "no changed input identities"
	}
	sort.Strings(changes)
	return strings.Join(changes, "; ")
}

func (m *isolatedDeploymentRuntime) refreshOpenBaoSessionProjection(ctx context.Context, g *isolatedDeploymentGeneration) error {
	bad := errors.New("native OpenBao session projection refresh rejected")
	reject := func(reason string) error { return fmt.Errorf("%w: %s", bad, reason) }
	if m == nil || g == nil || g.Projector == nil || g.Object["kind"] != "StatefulSet" || deploymentplan.Map(g.Object["metadata"])["name"] != "openbao" {
		return reject("generation or projector unavailable")
	}
	id, err := serviceSessionTrustMapID(g.Object)
	if err != nil {
		return err
	}
	old := g.Inputs[id]
	if old == nil {
		return reject("original session ConfigMap missing")
	}
	parts := strings.Split(g.ID, "/")
	if len(parts) != 3 {
		return reject("invalid generation identity")
	}
	object, inputs, snapshot, err := m.load(parts[0], parts[1], parts[2])
	if err != nil {
		return err
	}
	current := inputs[id]
	if current == nil {
		return reject("current session ConfigMap missing")
	}
	if deploymentplan.Digest(deploymentplan.Projection(old)) == deploymentplan.Digest(deploymentplan.Projection(current)) {
		if snapshot != g.Snapshot {
			return fmt.Errorf("%w: session unchanged; %s", bad, isolatedRuntimeInputDifference(g.Inputs, inputs))
		}
		return nil
	}
	value, err := isolatedBootstrapSessionOnlyDelta(old, current)
	if err != nil {
		return err
	}
	// Refuse any second changed input, source UID, template or permission change.
	count := 0
	for key, previous := range g.Inputs {
		if deploymentplan.String(deploymentplan.Map(previous["metadata"])["uid"]) == "" {
			continue
		}
		count++
		next := inputs[key]
		if next == nil {
			return reject("original runtime input missing")
		}
		if key != id && deploymentplan.Digest(isolatedNativeRuntimeObject(previous)) != deploymentplan.Digest(isolatedNativeRuntimeObject(next)) {
			return fmt.Errorf("%w: %s", bad, isolatedRuntimeInputDifference(g.Inputs, inputs))
		}
	}
	if len(inputs) != count || deploymentplan.Digest(deploymentplan.Projection(object)) != deploymentplan.Digest(deploymentplan.Projection(g.Object)) {
		return fmt.Errorf("%w: %s", bad, isolatedRuntimeInputDifference(g.Inputs, inputs))
	}
	if err := m.admittedSessionProjection(g, old, current, value); err != nil {
		return err
	}
	actual, ok := g.Containers["openbao-pki"]
	if !ok || m.inspectContainer(ctx, g, actual, true) != nil {
		return reject("original PKI container unavailable")
	}
	host := managedNamedField(environmentPKIPod(g.Object)["containers"], "openbao-pki")
	env, err := environmentPKINamedFields(host["env"])
	if err != nil {
		return reject("container environment invalid")
	}
	ca := deploymentplan.String(env["OPENBAO_PKI_HOST_RENEWAL_TLS_CA"]["value"])
	directory := filepath.Dir(ca)
	mountName := ""
	for _, raw := range certIssuerObjectList(host["volumeMounts"]) {
		mount := deploymentplan.Map(raw)
		if mount["mountPath"] == directory && mount["readOnly"] == true && mount["subPath"] == nil {
			if mountName != "" {
				return reject("multiple projection mounts")
			}
			mountName = deploymentplan.String(mount["name"])
		}
	}
	if mountName == "" {
		return reject("projection mount missing")
	}
	volume := managedNamedField(environmentPKIPod(g.Object)["volumes"], mountName)
	ref := deploymentplan.Map(volume["configMap"])
	if "ConfigMap/"+parts[1]+"/"+deploymentplan.String(ref["name"]) != id {
		return reject("projection source changed")
	}
	mode := int64(0644)
	if raw := ref["defaultMode"]; raw != nil {
		number, ok := raw.(float64)
		if !ok || number < 0 || number > 0777 || number != float64(int64(number)) {
			return reject("invalid projection file mode")
		}
		mode = int64(number)
	}
	mode |= 0040
	if mode&0022 != 0 {
		return reject("insecure projection file mode")
	}
	group, ok := deploymentplan.Map(environmentPKIPod(g.Object)["securityContext"])["fsGroup"].(float64)
	if !ok || group < 0 || group != float64(int64(group)) {
		return reject("invalid projection group")
	}
	raw, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", "{{json .Mounts}}", actual.ID).Output()
	var mounts []struct {
		Type, Name, Destination string
		RW                      bool
	}
	if err != nil || json.Unmarshal(raw, &mounts) != nil {
		return reject("cannot inspect native mounts")
	}
	target := ""
	for _, mount := range mounts {
		if mount.Destination == directory && mount.Type == "volume" && !mount.RW {
			if target != "" {
				return reject("multiple native projection volumes")
			}
			target = mount.Name
		}
	}
	owned := false
	for _, volume := range g.Projector.volumes {
		if volume == target {
			owned = true
		}
	}
	if !owned || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`).MatchString(target) {
		return reject("projection volume not owned by generation")
	}
	raw, err = exec.CommandContext(ctx, m.docker, "volume", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, target).Output()
	if err != nil || strings.TrimSpace(string(raw)) != m.c.foundationOwner {
		return reject("projection volume owner mismatch")
	}
	version := "..rtk_" + environmentPreflightBytesSHA256([]byte(value))[:24]
	args := []string{"run", "--rm", "--interactive", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + m.c.foundationOwner, "--network", "none", "--user", "0:0", "--read-only", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--security-opt", "no-new-privileges", "--mount", "type=volume,src=" + target + ",dst=/volume", "--entrypoint", "/usr/bin/perl", isolatedPKINativeImage, "-e", isolatedBootstrapSessionAtomicWriter, version, strconv.FormatInt(int64(group), 10), strconv.FormatInt(mode, 10)}
	command := exec.CommandContext(ctx, m.docker, args...)
	command.Stdin = strings.NewReader(value)
	command.Stderr = g.Log
	output, err := command.Output()
	if err != nil || strings.TrimSpace(string(output)) != "ok" {
		return reject("atomic projection writer failed")
	}
	_, _, after, err := m.load(parts[0], parts[1], parts[2])
	if err != nil || after != snapshot {
		return reject("runtime changed during projection publication")
	}
	// Advance only the independently admitted input; leave credentials, other
	// source snapshots, actual container IDs and its original child proof intact.
	g.Inputs[id] = current
	g.Snapshot = snapshot
	return nil
}

func TestIsolatedBootstrapSessionProjectionHasNativeKubeletShape(t *testing.T) {
	value := "11111111-1111-4111-8111-111111111111"
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	if err := writeIsolatedBootstrapSessionProjection(writer, value, 0644, 1000); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(&buffer)
	headers := map[string]*tar.Header{}
	content := ""
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		copy := *header
		headers[header.Name] = &copy
		if header.Typeflag == tar.TypeReg {
			raw, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			content = string(raw)
		}
	}
	data, key := headers["..data"], headers[serviceSessionReferenceKey]
	if data == nil || key == nil || data.Typeflag != tar.TypeSymlink || key.Linkname != "..data/bootstrap-session" || !strings.HasPrefix(data.Linkname, "..rtk_") {
		t.Fatal("native kubelet projection links missing")
	}
	file := headers[data.Linkname+"/bootstrap-session"]
	if file == nil || file.Typeflag != tar.TypeReg || file.Mode&0022 != 0 || file.Uid != 0 || file.Gid != 1000 || content != value {
		t.Fatal("native projected request file changed")
	}
}
func TestIsolatedBootstrapSessionProjectionRejectsForeignChanges(t *testing.T) {
	before := deploymentplan.Object{"kind": "ConfigMap", "metadata": deploymentplan.Object{"name": "trust", "namespace": "video-cloud-dev-secrets", "uid": "original"}, "data": deploymentplan.Object{"root.pem": "original-root"}}
	after := deploymentplan.Clone(before)
	deploymentplan.Map(after["data"])[serviceSessionReferenceKey] = "11111111-1111-4111-8111-111111111111"
	if _, err := isolatedBootstrapSessionOnlyDelta(before, after); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"root", "owner", "invalid-session"} {
		foreign := deploymentplan.Clone(after)
		switch change {
		case "root":
			deploymentplan.Map(foreign["data"])["root.pem"] = "replacement"
		case "owner":
			deploymentplan.Map(foreign["metadata"])["uid"] = "foreign"
		case "invalid-session":
			deploymentplan.Map(foreign["data"])[serviceSessionReferenceKey] = "foreign"
		}
		if _, err := isolatedBootstrapSessionOnlyDelta(before, foreign); err == nil {
			t.Fatal("foreign projection update accepted", change)
		}
	}
}
