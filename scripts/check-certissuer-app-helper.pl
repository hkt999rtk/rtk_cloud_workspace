use strict;
use warnings;
use JSON::PP qw(decode_json);
use POSIX ();

sub fail {
    my ($code, $message) = @_;
    print STDERR "FAIL [$code]: $message\n";
    exit 1;
}

my $mode = shift @ARGV // '';
if ($mode eq 'bounded') {
    my $seconds = shift @ARGV;
    my $pid = fork();
    defined $pid or fail('PROBE_START_FAILED', 'cannot start probe');
    if ($pid == 0) {
        setpgrp(0, 0) or POSIX::_exit(127);
        exec @ARGV or POSIX::_exit(127);
    }
    my $stop = sub {
        kill 'KILL', -$pid;
        kill 'KILL', $pid;
        waitpid($pid, 0);
    };
    $SIG{ALRM} = sub { $stop->(); exit 124 };
    $SIG{INT} = sub { $stop->(); exit 130 };
    $SIG{TERM} = sub { $stop->(); exit 143 };
    alarm $seconds;
    waitpid($pid, 0);
    my $status = $?;
    alarm 0;
    exit(($status & 127) ? 128 + ($status & 127) : $status >> 8);
}
if ($mode eq 'private-temp') {
    require File::Spec;
    require File::Temp;
    my ($config_root, $environment) = @ARGV;
    @ARGV == 2 && defined($config_root) && length($config_root)
        && defined($environment) && $environment =~ /\A[a-zA-Z0-9][a-zA-Z0-9_.-]*\z/
        && $environment ne '.' && $environment ne '..'
        or fail('TEMP_PATH_INVALID', 'cannot resolve private environment probe directory');
    # Same explicit config-root/default environment selection as SecretStore.
    # Reject unsafe existing components; never repair permissions or fall back.
    my $root = File::Spec->canonpath(File::Spec->rel2abs($config_root));
    $root !~ m{/(?:\.|\.\.)(?:/|\z)}
        or fail('TEMP_PATH_INVALID', 'private environment probe directory must use a canonical path');
    my $path = $root;
    for my $part ('', $environment, 'deployment', 'tmp') {
        $path = File::Spec->catdir($path, $part) if length $part;
        my @info = lstat($path);
        if (!@info) {
            mkdir($path, 0700) or fail('TEMP_PATH_INVALID', 'cannot create private environment probe directory');
            @info = lstat($path);
        }
        @info && -d _ && !-l _ && ($info[2] & 0777) == 0700 && $info[4] == $>
            or fail('TEMP_PATH_INVALID', 'private environment probe directory must be owned, real and mode 0700');
    }
    my $temporary = eval { File::Temp::tempdir('certissuer-public-XXXXXXXX', DIR => $path, CLEANUP => 0) };
    defined($temporary) && !$@ or fail('TEMP_PATH_INVALID', 'cannot create private environment probe directory');
    print $temporary;
    exit 0;
}

local $/;
my $raw = <STDIN> // '';
if ($mode eq 'failure') {
    my ($stage, $status) = @ARGV;
    # Only emit allowlisted classifications, never command stderr or credentials.
    fail('PROBE_TIMEOUT', "$stage probe exceeded its time limit")
        if $status == 124 || $status == 142 || $raw =~ /timed out|deadline exceeded|CERTISSUER_SOCKET_TIMEOUT|CERTISSUER_MANAGED_PROBE_TIMEOUT/i;
    fail('PROBE_CANCELLED', "$stage probe was cancelled") if $raw =~ /CERTISSUER_MANAGED_PROBE_CANCELLED/;
    fail('ANONYMOUS_DENIAL_UNVERIFIED', 'anonymous request did not prove client-certificate rejection')
        if $raw =~ /CERTISSUER_ANONYMOUS_DENIAL_UNVERIFIED/;
    fail('K8S_FORBIDDEN', "$stage probe lacks Kubernetes permission") if $raw =~ /\bForbidden\b/i;
    fail('K8S_UNAUTHORIZED', "$stage probe requires Kubernetes authentication") if $raw =~ /\bUnauthorized\b/i;
    fail('TLS_HOSTNAME_INVALID', 'CertIssuer server certificate does not match its hostname')
        if $raw =~ /hostname mismatch|verify error:num=62\b|CERTISSUER_TLS_HOSTNAME_INVALID/i;
    fail('TLS_CERTIFICATE_INVALID', 'CertIssuer TLS certificate verification failed; check the CA chain and certificate validity')
        if $raw =~ /certificate verify failed|verify error:num=|self.signed certificate|unable to get.*issuer|CERTISSUER_TLS_CERTIFICATE_INVALID/i;
    fail('TLS_HANDSHAKE_FAILED', 'CertIssuer TLS handshake failed; check client identity and TLS settings')
        if $raw =~ /ssl.*alert|tls.*alert|handshake failure|CERTISSUER_TLS_HANDSHAKE_FAILED/i;
    fail('CONFIG_INVALID', 'CertIssuer HTTPS origin or client certificate settings are incomplete')
        if $raw =~ /CERTISSUER_CONFIG_INVALID|CertIssuer (?:origin|socket) is unset|origin must use HTTPS/;
    fail('TOOL_MISSING', "$stage probe requires a missing executable or runtime module")
        if $status == 127 || $raw =~ /command not found|: not found|Can.t locate .* in \@INC/;
    fail('SOCKET_UNAVAILABLE', 'managed CertIssuer socket is unavailable')
        if $raw =~ /CertIssuer socket is unavailable/;
    fail('RESPONSE_INVALID', 'managed CertIssuer socket returned an invalid HTTP response')
        if $raw =~ /CertIssuer socket returned an invalid response/;
    fail('MANAGED_IDENTITY_INVALID', 'the original managed Account Manager identity is unavailable or invalid')
        if $raw =~ /CERTISSUER_MANAGED_IDENTITY_INVALID/;
    fail('MANAGED_IDENTITY_CHANGED', 'the managed Account Manager identity changed during public qualification; retry with current state')
        if $raw =~ /CERTISSUER_MANAGED_STATE_CHANGED/;
    fail('RESPONSE_INVALID', 'managed public CertIssuer probe returned an invalid or oversized response')
        if $raw =~ /CERTISSUER_MANAGED_RESPONSE_INVALID/;
    fail('TRANSPORT_FAILED', "$stage probe could not complete; check Kubernetes connectivity and the selected workload");
}
if ($mode eq 'anonymous') {
    fail('ANONYMOUS_DENIAL_UNVERIFIED', 'anonymous request did not prove client-certificate rejection')
        unless $raw =~ /(?:tlsv1(?:\.3)?|ssl).*alert certificate required/i
            && $raw =~ /RTK_ANONYMOUS_EXIT=([1-9][0-9]*)\s*\z/
            && $raw !~ /HTTP\/1\.[01] [0-9]{3}|verify error:num=|certificate verify failed|hostname mismatch/i;
    exit 0;
}
if ($mode eq 'pod') {
    my $list = eval { decode_json($raw) };
    fail('POD_RESPONSE_INVALID', 'Account Manager Pod list is not valid JSON')
        if $@ || ref($list) ne 'HASH' || ref($list->{items}) ne 'ARRAY';
    my @ready = sort map { $_->{metadata}{name} } grep {
        ref($_) eq 'HASH' && ref($_->{metadata}) eq 'HASH' && ref($_->{status}) eq 'HASH'
        && !$_->{metadata}{deletionTimestamp} && ($_->{status}{phase} // '') eq 'Running'
        && ($_->{metadata}{name} // '') =~ /\A[a-z0-9][a-z0-9.-]*\z/
        && ref($_->{status}{conditions}) eq 'ARRAY'
        && grep { ref($_) eq 'HASH' && ($_->{type} // '') eq 'Ready' && ($_->{status} // '') eq 'True' } @{$_->{status}{conditions}}
    } @{$list->{items}};
    fail('POD_NOT_READY', 'no Ready, nonterminating Account Manager Pod is available') unless @ready;
    print $ready[0];
    exit 0;
}
if ($mode eq 'response') {
    my $transport = shift @ARGV // '';
    fail('RESPONSE_INVALID', 'CertIssuer returned an invalid HTTP response')
        unless $raw =~ /\AHTTP\/1\.[01] ([0-9]{3})[^\r\n]*\r?\n/;
    my $status = 0 + $1;
    my ($headers, $body) = split /\r?\n\r?\n/, $raw, 2;
    fail('RESPONSE_INVALID', "HTTP $status CertIssuer HTTP response has no complete header/body boundary") unless defined $body;
    # Go HTTP servers may stream a small JSON error using chunked encoding.
    if ($headers =~ /^Transfer-Encoding:\s*chunked\s*\r?$/im) {
        my $decoded = '';
        while (1) {
            fail('RESPONSE_INVALID', "HTTP $status CertIssuer returned invalid HTTP chunks")
                unless $body =~ s/\A([0-9a-fA-F]+)(?:;[^\r\n]*)?\r?\n//;
            my $size = hex $1;
            last if $size == 0;
            fail('RESPONSE_INVALID', "HTTP $status CertIssuer returned a truncated HTTP chunk") if length($body) < $size;
            $decoded .= substr($body, 0, $size, '');
            fail('RESPONSE_INVALID', "HTTP $status CertIssuer returned invalid HTTP chunks") unless $body =~ s/\A\r?\n//;
        }
        $body = $decoded;
    }
    # Never forward arbitrary response messages or command stderr.
    my $payload = eval { decode_json($body) };
    my $json = !$@ && ref($payload) eq 'HASH';
    my $code = $json && ref($payload->{error}) eq 'HASH' ? $payload->{error}{code} : undef;
    $code = undef unless defined($code) && !ref($code) && $code =~ /\A[A-Za-z][A-Za-z0-9_.-]{0,63}\z/;
    my $detail = "HTTP $status" . (defined($code) ? " code=$code" : "");
    fail('APP_ROUTE_DISABLED', "HTTP $status code=registry_only_issuance_route_denied")
        if $status == 403 && $body =~ /\Aregistry-only issuance route denied\r?\n?\z/;
    fail('MANAGEMENT_ROUTE_DENIED', "HTTP $status code=management_route_denied")
        if $status == 403 && $body =~ /\Amanagement route denied\r?\n?\z/;
    fail('AUTH_REJECTED', $detail) if $status == 401 || $status == 403;
    fail('UPSTREAM_UNAVAILABLE', $detail) if $status >= 500;
    fail('RESPONSE_JSON_INVALID', "$detail expected a JSON object") unless $json;
    fail('VALIDATION_CONTRACT_MISMATCH', "$detail expected HTTP 400 with user_id_required")
        unless $status == 400 && defined($code) && $code eq 'user_id_required';
    print $transport eq 'socket'
        ? "PASS: managed CertIssuer socket request reached authenticated request validation\n"
        : "PASS: CertIssuer verified TLS endpoint authorized the Account Manager mTLS identity and reached request validation\n";
    exit 0;
}
fail('CONFIG_INVALID', 'unknown CertIssuer helper operation');
