package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Docker's internal networks need not publish host ports. These helpers carry
// only native TCP bytes through an immutable utility container sharing the
// retained target's network namespace. They create no application response,
// certificate, ACK, receipt, registry row or readiness observation.
const isolatedNativeTCPRelay = `use strict;
use warnings;
use IO::Socket::INET;
use IO::Select;
my $port=shift;
die "invalid native TCP port\n" unless defined($port) && $port =~ /^[0-9]+$/ && $port>0 && $port<65536;
$SIG{PIPE}='IGNORE';
alarm(40);
binmode(STDIN); binmode(STDOUT);
my $server=IO::Socket::INET->new(PeerAddr=>'127.0.0.1',PeerPort=>$port,Proto=>'tcp',Timeout=>2) or exit(1);
my $input=\*STDIN;
my $readable=IO::Select->new($input,$server);
while ($readable->count()) {
 for my $source ($readable->can_read(5)) {
  my $count=sysread($source,my $bytes,65536);
  if (!defined($count)) { exit(1); }
  if ($count==0) {
   if (fileno($source)==fileno($server)) { exit(0); }
   $readable->remove($input); shutdown($server,1); next;
  }
  my $destination=fileno($source)==fileno($server) ? \*STDOUT : $server;
  my $offset=0;
  while ($offset<$count) {
   my $written=syswrite($destination,$bytes,$count-$offset,$offset);
   exit(1) unless defined($written) && $written>0;
   $offset+=$written;
  }
 }
}
`

const isolatedNativeTCPProbe = `use strict;
use warnings;
use IO::Socket::INET;
my $port=shift;
exit(1) unless defined($port) && $port =~ /^[0-9]+$/ && $port>0 && $port<65536;
my $socket=IO::Socket::INET->new(PeerAddr=>'127.0.0.1',PeerPort=>$port,Proto=>'tcp',Timeout=>1);
if (!$socket) { print qq(native-tcp-refused\n); exit(1); }
print qq(native-tcp-connected\n); exit(0);
`

// verify must inspect the original target's exact image, network and runtime
// owner on every invocation. The shared check also verifies its exact CID,
// running state and owner label, plus the immutable utility image configuration.
func verifyIsolatedNativeTCPTarget(ctx context.Context, docker, owner, targetCID string, port int, verify func(context.Context) error) error {
	bad := errors.New("original isolated native TCP target unavailable")
	if !filepath.IsAbs(docker) || owner == "" || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(targetCID) || port < 1 || port > 65535 || verify == nil {
		return bad
	}
	if verify(ctx) != nil {
		return bad
	}
	raw, err := exec.CommandContext(ctx, docker, "inspect", "--format", `[{{json .Id}},{{json .State.Running}},{{json (index .Config.Labels "rtk.test.owner")}}]`, targetCID).Output()
	var actual []any
	if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 3 || actual[0] != targetCID || actual[1] != true || actual[2] != owner {
		return bad
	}
	raw, err = exec.CommandContext(ctx, docker, "image", "inspect", "--format", "{{.Id}}|{{.Os}}/{{.Architecture}}", isolatedPKINativeImage).Output()
	if err != nil || strings.TrimSpace(string(raw)) != isolatedPKINativeConfig+"|linux/amd64" {
		return bad
	}
	return nil
}

func isolatedNativeTCPCommand(ctx context.Context, docker, owner, targetCID string, port int, program string) (*exec.Cmd, func(), error) {
	// The original isolated Pod sandbox already runs the exact read-only utility
	// image in the desired network namespace. Execute the fixed relay there
	// rather than creating a new container for every TCP connection.
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json (index .Config.Labels "rtk.test.owner")}},{{json (index .Config.Labels "rtk.test.infrastructure")}},{{json .HostConfig.ReadonlyRootfs}},{{json .HostConfig.CapDrop}},{{json .HostConfig.SecurityOpt}}]`
	raw, err := exec.CommandContext(ctx, docker, "inspect", "--format", format, targetCID).Output()
	var target []any
	if err != nil || json.Unmarshal(raw, &target) != nil || len(target) != 9 || target[0] != targetCID || target[3] != true || target[4] != owner {
		return nil, nil, errors.New("original isolated native TCP target unavailable")
	}
	if target[5] == "true" {
		var dropped, hardened bool
		for _, v := range certIssuerObjectList(target[7]) {
			if v == "ALL" {
				dropped = true
			}
		}
		for _, v := range certIssuerObjectList(target[8]) {
			if v == "no-new-privileges" || v == "no-new-privileges:true" {
				hardened = true
			}
		}
		if target[1] != isolatedPKINativeConfig || target[2] != isolatedPKINativeImage || target[6] != true || !dropped || !hardened {
			return nil, nil, errors.New("original isolated native TCP sandbox changed")
		}
		cmd := exec.CommandContext(ctx, docker, "exec", "--interactive", "--user", "10001:10001", targetCID, "/usr/bin/perl", "-e", program, strconv.Itoa(port))
		cmd.Stderr = io.Discard
		return cmd, func() {}, nil
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, nil, errors.New("isolated native TCP utility identity unavailable")
	}
	name := "rtk-native-tcp-" + hex.EncodeToString(nonce[:])
	args := []string{"run", "--rm", "--interactive", "--platform", "linux/amd64", "--pull=never", "--name", name, "--label", "rtk.test.owner=" + owner, "--label", "rtk.test.transport=native-tcp", "--network", "container:" + targetCID, "--read-only", "--user", "10001:10001", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--entrypoint", "/usr/bin/perl", isolatedPKINativeImage, "-e", program, strconv.Itoa(port)}
	cmd := exec.CommandContext(ctx, docker, args...)
	cmd.Stderr = io.Discard
	cleanup := func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		raw, err := exec.CommandContext(cleanCtx, docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.transport"}}`, name).Output()
		if err == nil && strings.TrimSpace(string(raw)) == owner+"|native-tcp" {
			_ = exec.CommandContext(cleanCtx, docker, "rm", "--force", name).Run()
		}
	}
	return cmd, cleanup, nil
}

// probe performs an actual socket connect inside the retained native network
// namespace. Accepting a connection on the Go forwarding listener alone cannot
// satisfy native readiness.
func probeIsolatedNativeTCP(ctx context.Context, docker, owner, targetCID string, port int, verify func(context.Context) error) error {
	// The native connect itself has a one-second socket timeout. Docker
	// inspection and exec startup share the caller's rollout deadline rather
	// than consuming a second, unrelated fixture-local deadline.
	if err := verifyIsolatedNativeTCPTarget(ctx, docker, owner, targetCID, port, verify); err != nil {
		return err
	}
	cmd, cleanup, err := isolatedNativeTCPCommand(ctx, docker, owner, targetCID, port, isolatedNativeTCPProbe)
	if err != nil {
		return err
	}
	defer cleanup()
	output, runErr := cmd.Output()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("original isolated native TCP probe cancelled: %w", err)
	}
	if runErr == nil && string(output) == "native-tcp-connected\n" {
		return nil
	}
	if runErr != nil && string(output) == "native-tcp-refused\n" {
		return errors.New("original isolated native TCP port unavailable")
	}
	return errors.New("original isolated native TCP transport unavailable")
}

// Run in a goroutine. Closing listener or cancelling ctx also cancels accepted
// streams. Each stream rechecks the supplied original owner before forwarding;
// no target is discovered from names, host mappings or another environment.
func serveIsolatedNativeTCP(ctx context.Context, listener net.Listener, docker, owner, targetCID string, port int, verify func(context.Context) error) error {
	if listener == nil || !filepath.IsAbs(docker) || owner == "" || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(targetCID) || port < 1 || port > 65535 || verify == nil {
		return errors.New("original isolated native TCP listener unavailable")
	}
	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(serveCtx, func() { _ = listener.Close() })
	defer stop()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if serveCtx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return errors.New("isolated native TCP listener interrupted")
		}
		go forwardIsolatedNativeTCP(serveCtx, conn, docker, owner, targetCID, port, verify)
	}
}

func forwardIsolatedNativeTCP(ctx context.Context, conn net.Conn, docker, owner, targetCID string, port int, verify func(context.Context) error) {
	defer conn.Close()
	streamCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	_ = conn.SetDeadline(time.Now().Add(40 * time.Second))
	stop := context.AfterFunc(streamCtx, func() { _ = conn.Close() })
	defer stop()
	if verifyIsolatedNativeTCPTarget(streamCtx, docker, owner, targetCID, port, verify) != nil {
		return
	}
	cmd, cleanup, err := isolatedNativeTCPCommand(streamCtx, docker, owner, targetCID, port, isolatedNativeTCPRelay)
	if err != nil {
		return
	}
	defer cleanup()
	input, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	defer input.Close()
	cmd.Stdout = conn
	if cmd.Start() != nil {
		return
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(input, conn)
		_ = input.Close()
		close(copied)
	}()
	_ = cmd.Wait()
	_ = conn.Close()
	<-copied
}

// This fixture's HTTP response is produced only by its actual native Perl
// listener. The transport helpers above have no HTTP implementation.
func TestIsolatedNativeTCPForwardsOnlyOriginalLiveContainer(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_TCP") != "1" {
		t.Skip("explicit isolated native TCP process test required")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("Docker unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-native-tcp-test-" + hex.EncodeToString(nonce[:])
	t.Logf("isolated native TCP test owner: %s", owner)
	raw, err := exec.CommandContext(ctx, docker, "network", "create", "--internal", "--label", "rtk.test.owner="+owner, owner).Output()
	network := strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(network) {
		t.Fatal("owned isolated TCP network unavailable")
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		if raw, err := exec.CommandContext(cleanCtx, docker, "network", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}|{{.Internal}}`, network).Output(); err == nil && strings.TrimSpace(string(raw)) == owner+"|true" {
			_ = exec.CommandContext(cleanCtx, docker, "network", "rm", network).Run()
		}
	})
	const port = 18881
	const body = "original-native-only\x00\xff\r\n"
	const server = `use IO::Socket::INET; my $listener=IO::Socket::INET->new(LocalAddr=>'127.0.0.1',LocalPort=>18881,Proto=>'tcp',Listen=>16,ReuseAddr=>1) or die; $SIG{PIPE}='IGNORE'; while(my $client=$listener->accept()){ my $line=<$client>; next unless defined($line); while(my $header=<$client>){ last if $header eq "\r\n"; } my $body="original-native-only\x00\xff\r\n"; print $client "HTTP/1.1 200 OK\r\nContent-Length: ".length($body)."\r\nConnection: close\r\n\r\n".$body; close($client); }`
	start := func(containerOwner string, infrastructure bool) string {
		t.Helper()
		args := []string{"run", "--detach", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + containerOwner, "--label", "rtk.test.infrastructure=" + strconv.FormatBool(infrastructure), "--network", network, "--read-only", "--user", "10001:10001", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--entrypoint", "/usr/bin/perl", isolatedPKINativeImage, "-e", server}
		raw, err := exec.CommandContext(ctx, docker, args...).Output()
		id := strings.TrimSpace(string(raw))
		if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
			t.Fatal("native TCP fixture process unavailable")
		}
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cleanCancel()
			if raw, err := exec.CommandContext(cleanCtx, docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}`, id).Output(); err == nil && strings.TrimSpace(string(raw)) == containerOwner {
				_ = exec.CommandContext(cleanCtx, docker, "rm", "--force", id).Run()
			}
		})
		return id
	}
	target := start(owner, true)
	// Record Docker subcommands while keeping the actual native process and
	// network. A probe/forward must not create a throwaway utility container.
	trace := filepath.Join(t.TempDir(), "docker-calls")
	wrapper := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> " + shellQuote(trace) + "\nexec " + shellQuote(docker) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	verify := func(checkCtx context.Context) error {
		raw, err := exec.CommandContext(checkCtx, docker, "inspect", "--format", `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .HostConfig.NetworkMode}},{{json (index .Config.Labels "rtk.test.owner")}}]`, target).Output()
		var actual []any
		if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 6 || actual[0] != target || actual[1] != isolatedPKINativeConfig || actual[2] != isolatedPKINativeImage || actual[3] != true || actual[4] != network || actual[5] != owner {
			return errors.New("native fixture owner changed")
		}
		raw, err = exec.CommandContext(checkCtx, docker, "network", "inspect", "--format", `{{.Id}}|{{.Internal}}|{{index .Labels "rtk.test.owner"}}`, network).Output()
		if err != nil || strings.TrimSpace(string(raw)) != network+"|true|"+owner {
			return errors.New("native fixture network changed")
		}
		return nil
	}
	ready := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		if probeIsolatedNativeTCP(ctx, wrapper, owner, target, port, verify) == nil {
			ready = true
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("native TCP fixture interrupted")
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !ready {
		t.Fatal("actual native TCP port did not become available")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- serveIsolatedNativeTCP(ctx, listener, wrapper, owner, target, port, verify) }()
	t.Cleanup(func() {
		_ = listener.Close()
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Error("native TCP transport did not stop")
		}
	})
	request := func() ([]byte, error) {
		conn, err := net.DialTimeout("tcp", listener.Addr().String(), 3*time.Second)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
		if _, err := fmt.Fprint(conn, "GET /native HTTP/1.1\r\nHost: isolated.invalid\r\nConnection: close\r\n\r\n"); err != nil {
			return nil, err
		}
		response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet})
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		return io.ReadAll(response.Body)
	}
	if got, err := request(); err != nil || string(got) != body {
		t.Fatal("raw transport did not return the actual native binary response")
	}
	calls, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range strings.Fields(string(calls)) {
		if call == "run" {
			t.Fatal("native TCP probe or forwarding created a new utility container")
		}
	}
	if probeIsolatedNativeTCP(ctx, wrapper, owner, target, port+1, verify) == nil {
		t.Fatal("Go listener or running container was accepted as native port readiness")
	}
	foreign := start(owner+"-foreign", true)
	if probeIsolatedNativeTCP(ctx, wrapper, owner, foreign, port, verify) == nil {
		t.Fatal("foreign actual target accepted through original-owner callback")
	}
	// Original application containers are not necessarily the utility image;
	// the previous separate-container transport remains available for them.
	fallback := start(owner+"-fallback", false)
	verifyFallback := func(checkCtx context.Context) error {
		raw, err := exec.CommandContext(checkCtx, docker, "inspect", "--format", `[{{json .Id}},{{json .State.Running}},{{json (index .Config.Labels "rtk.test.owner")}},{{json .HostConfig.NetworkMode}}]`, fallback).Output()
		var actual []any
		if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 4 || actual[0] != fallback || actual[1] != true || actual[2] != owner+"-fallback" || actual[3] != network {
			return errors.New("native fallback target changed")
		}
		return nil
	}
	fallbackReady := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		if probeIsolatedNativeTCP(ctx, wrapper, owner+"-fallback", fallback, port, verifyFallback) == nil {
			fallbackReady = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !fallbackReady {
		t.Fatal("original non-sandbox target lost native TCP transport")
	}
	if exec.CommandContext(ctx, docker, "stop", "--time", "1", target).Run() != nil {
		t.Fatal("native fixture process could not stop")
	}
	if probeIsolatedNativeTCP(ctx, wrapper, owner, target, port, verify) == nil {
		t.Fatal("stopped native target retained readiness")
	}
	if _, err := request(); err == nil {
		t.Fatal("stopped native target produced a response")
	}
}
