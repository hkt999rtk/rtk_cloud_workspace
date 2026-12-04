package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This models only the external ingress TCP transport. It neither terminates
// TLS nor writes an HTTP response. All certificates, client authentication,
// authorization and ACK behavior belong to the real native CertIssuer backend.
const isolatedCertIssuerTCPForwarder = `use strict;
use warnings;
use IO::Socket::INET;
use IO::Select;
my ($host,$port)=@ARGV;
die "invalid transport scope\n" unless defined($host) && defined($port) && $port eq '18445';
my $listener=IO::Socket::INET->new(LocalAddr=>'0.0.0.0',LocalPort=>443,Proto=>'tcp',Listen=>64,ReuseAddr=>1) or die "transport listener unavailable\n";
$SIG{CHLD}='IGNORE';
$SIG{PIPE}='IGNORE';
while (my $client=$listener->accept()) {
 my $pid=fork();
 if (!defined($pid)) { close($client); next; }
 if ($pid) { close($client); next; }
 close($listener);
 alarm(120);
 my $server=IO::Socket::INET->new(PeerAddr=>$host,PeerPort=>$port,Proto=>'tcp',Timeout=>5);
 unless ($server) { close($client); exit(1); }
 my $readable=IO::Select->new($client,$server);
 my %other=(fileno($client)=>$server,fileno($server)=>$client);
 while ($readable->count()) {
  for my $source ($readable->can_read(15)) {
   my $destination=$other{fileno($source)};
   my $count=sysread($source,my $bytes,65536);
   if (!defined($count) || $count==0) { $readable->remove($source); shutdown($destination,1); next; }
   my $offset=0;
   while ($offset<$count) {
    my $written=syswrite($destination,$bytes,$count-$offset,$offset);
    unless (defined($written) && $written>0) { close($client); close($server); exit(1); }
    $offset+=$written;
   }
  }
 }
 close($client); close($server); exit(0);
}
`

type isolatedPublicCertIssuerTransport struct {
	c                                                                            *isolatedOpenBaoFirstController
	docker, image, container, pendingName, host, namespace, namespaceUID, target string
}

func isolatedPublicCertIssuerHost(host string) bool {
	if host == "" || len(host) > 253 || host != strings.ToLower(host) || net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return false
	}
	label := regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	for _, part := range strings.Split(host, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

// Start after the original GO, on the one already-owned internal network.
// The public hostname is a Docker DNS alias only; real DNS, ingress settings,
// external certificates and environment stores remain untouched.
func installIsolatedPublicCertIssuerTransport(t *testing.T, c *isolatedOpenBaoFirstController, selectedImage string) (*isolatedPublicCertIssuerTransport, error) {
	t.Helper()
	if c == nil || c.cfg.Environment != "dev" || !isolatedScriptTempPath(c.store.Root) || !isolatedMigrationControllerRootValid(c.objects) || !validIsolatedOpenBaoVolumeParent(c.volumeParent) || selectedImage != isolatedPKINativeImage || c.foundationNetwork == "" || c.foundationOwner == "" {
		return nil, errors.New("original private native public transport inputs required")
	}
	host := isolatedPublicCertIssuerConfiguredHost(c.cfg)
	if !isolatedPublicCertIssuerHost(host) {
		return nil, errors.New("exact maintained public CertIssuer hostname required")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return nil, err
	}
	namespace := c.cfg.Values["CLOUD_STACK_NAME"] + "-video-cloud"
	var owner deploymentplan.Object
	if readExecutionJSON(filepath.Join(c.objects, "Namespace__"+namespace+".json"), &owner) != nil || deploymentplan.ID(owner) != "Namespace//"+namespace || deploymentplan.String(deploymentplan.Map(owner["metadata"])["uid"]) == "" {
		return nil, errors.New("original native public transport namespace unavailable")
	}
	f := &isolatedPublicCertIssuerTransport{c: c, docker: docker, image: selectedImage, host: host, namespace: namespace, namespaceUID: deploymentplan.String(deploymentplan.Map(owner["metadata"])["uid"]), target: "certissuer." + namespace + ".svc"}
	t.Cleanup(f.close)
	success := false
	defer func() {
		if !success {
			f.close()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	projector := &isolatedAccountRuntime{docker: docker, network: c.foundationNetwork, owner: c.foundationOwner}
	if !projector.networkOwned(ctx) {
		return nil, errors.New("native public transport network owner unavailable")
	}
	raw, err := exec.CommandContext(ctx, docker, "image", "inspect", "--format", "{{.Id}}|{{.Os}}/{{.Architecture}}", selectedImage).Output()
	if err != nil || strings.TrimSpace(string(raw)) != isolatedPKINativeConfig+"|linux/amd64" {
		return nil, errors.New("exact native public transport image unavailable")
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	f.pendingName = "rtk-certissuer-public-" + hex.EncodeToString(nonce[:])
	args := []string{"run", "--detach", "--platform", "linux/amd64", "--pull=never", "--name", f.pendingName, "--label", "rtk.test.owner=" + c.foundationOwner, "--label", "rtk.test.transport=certissuer-public", "--label", "rtk.test.namespace=" + f.namespaceUID, "--label", "rtk.test.public-host=" + host, "--network", c.foundationNetwork, "--network-alias", host, "--read-only", "--user", "0:0", "--cap-drop", "ALL", "--cap-add", "NET_BIND_SERVICE", "--security-opt", "no-new-privileges", "--entrypoint", "/usr/bin/perl", selectedImage, "-e", isolatedCertIssuerTCPForwarder, f.target, "18445"}
	raw, err = exec.CommandContext(ctx, docker, args...).Output()
	f.container = strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(f.container) {
		return nil, errors.New("native public TCP transport launch unavailable")
	}
	ready := false
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		if f.verify(ctx) == nil {
			probe := `use IO::Socket::INET; my $s=IO::Socket::INET->new(PeerAddr=>'127.0.0.1',PeerPort=>443,Proto=>'tcp',Timeout=>1); exit($s?0:1);`
			if exec.CommandContext(ctx, docker, "exec", f.container, "/usr/bin/perl", "-e", probe).Run() == nil {
				ready = true
				break
			}
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("native public TCP transport interrupted")
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !ready {
		f.retainLogs()
		return nil, errors.New("native public TCP listener did not become available")
	}
	success = true
	return f, nil
}

func (f *isolatedPublicCertIssuerTransport) verify(ctx context.Context) error {
	bad := errors.New("original native public TCP transport owner unavailable")
	if f == nil || f.c == nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(f.container) {
		return bad
	}
	var owner deploymentplan.Object
	if readExecutionJSON(filepath.Join(f.c.objects, "Namespace__"+f.namespace+".json"), &owner) != nil || deploymentplan.Map(owner["metadata"])["uid"] != f.namespaceUID {
		return errors.New("original native public TCP namespace owner unavailable")
	}
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .HostConfig.NetworkMode}},{{json (index .Config.Labels "rtk.test.owner")}},{{json (index .Config.Labels "rtk.test.namespace")}},{{json (index .Config.Labels "rtk.test.public-host")}},{{json .Path}},{{json .Args}}]`
	raw, err := exec.CommandContext(ctx, f.docker, "inspect", "--format", format, f.container).Output()
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("native public TCP inspection: %w", ctx.Err())
		}
		return fmt.Errorf("native public TCP inspection: %w", err)
	}
	var actual []any
	if json.Unmarshal(raw, &actual) != nil || len(actual) != 10 {
		return errors.New("native public TCP inspection response unavailable")
	}
	if actual[3] != true {
		return errors.New("original native public TCP process is not running")
	}
	if actual[0] != f.container || actual[1] != isolatedPKINativeConfig || actual[2] != f.image || actual[4] != f.c.foundationNetwork || actual[5] != f.c.foundationOwner || actual[6] != f.namespaceUID || actual[7] != f.host || actual[8] != "/usr/bin/perl" || deploymentplan.Digest(actual[9]) != deploymentplan.Digest([]string{"-e", isolatedCertIssuerTCPForwarder, f.target, "18445"}) {
		return bad
	}
	return nil
}
func (f *isolatedPublicCertIssuerTransport) retainLogs() {
	if f.container == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	file, err := os.OpenFile(filepath.Join(f.c.volumeParent, "certissuer-public-transport.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	cmd := exec.CommandContext(ctx, f.docker, "logs", f.container)
	cmd.Stdout, cmd.Stderr = file, file
	_ = cmd.Run()
}
func (f *isolatedPublicCertIssuerTransport) close() {
	if f == nil || f.c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id := f.container
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
		id = f.pendingName
	}
	if id == "" {
		return
	}
	raw, err := exec.CommandContext(ctx, f.docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.transport"}}|{{index .Config.Labels "rtk.test.namespace"}}`, id).Output()
	if err == nil && strings.TrimSpace(string(raw)) == f.c.foundationOwner+"|certissuer-public|"+f.namespaceUID {
		_ = exec.CommandContext(ctx, f.docker, "rm", "--force", id).Run()
	}
}

func TestIsolatedPublicCertIssuerTransportRejectsForeignScope(t *testing.T) {
	for _, host := range []string{"", "127.0.0.1", "host:443", "a/b.example.test", "UPPER.example.test", "a..example.test", "-a.example.test"} {
		if isolatedPublicCertIssuerHost(host) {
			t.Fatal("foreign public transport hostname accepted")
		}
	}
	if !isolatedPublicCertIssuerHost("certissuer.video-cloud-dev.example.test") {
		t.Fatal("maintained public hostname rejected")
	}
	var f *isolatedPublicCertIssuerTransport
	if f.verify(t.Context()) == nil {
		t.Fatal("missing native transport accepted")
	}
}

func isolatedPublicCertIssuerConfiguredHost(cfg deploymentConfig) string {
	return lkeResolveCertIssuerTLSConfig(deploymentEndpointValues(cfg)).PublicHost
}

func TestIsolatedPublicCertIssuerUsesResolvedEnvironmentEndpoint(t *testing.T) {
	cfg, _, _, _, plan := createDependencyContractFixture(t)
	if plan.PublicCertIssuerHost == "" {
		t.Fatal("maintained bootstrap has no public CertIssuer hostname")
	}
	delete(cfg.Values, "VIDEO_CLOUD_CERTISSUER_DOMAIN")
	delete(cfg.AdapterResolved, "VIDEO_CLOUD_CERTISSUER_DOMAIN")
	if got := isolatedPublicCertIssuerConfiguredHost(cfg); got != plan.PublicCertIssuerHost {
		t.Fatalf("isolated public transport lost maintained environment endpoint: got %q want %q", got, plan.PublicCertIssuerHost)
	}
}
