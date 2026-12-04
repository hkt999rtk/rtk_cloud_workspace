package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A slow local Docker daemon must not consume an unrelated eight-second
// deadline: the native socket still has its own one-second connect timeout,
// and the real rollout context bounds the complete operation.
func TestIsolatedNativeTCPProbeUsesRolloutDeadline(t *testing.T) {
	id := strings.Repeat("a", 64)
	owner := "isolated-probe-owner"
	short, _ := json.Marshal([]any{id, true, owner})
	full, _ := json.Marshal([]any{id, isolatedPKINativeConfig, isolatedPKINativeImage, true, owner, "true", true, []any{"ALL"}, []any{"no-new-privileges"}})
	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
 image) printf '%%s|linux/amd64\n' '%s' ;;
 inspect) case "$3" in *rtk.test.infrastructure*) printf '%%s\n' '%s' ;; *) printf '%%s\n' '%s' ;; esac ;;
 exec) exec perl -e 'sleep 9; print qq(native-tcp-connected\n)' ;;
 *) exit 1 ;;
esac
`, shellQuote(isolatedPKINativeConfig), shellQuote(string(full)), shellQuote(string(short)))
	docker := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := probeIsolatedNativeTCP(ctx, docker, owner, id, 18443, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("slow Docker operation rejected before the rollout deadline: %v", err)
	}
	cancelled, stop := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer stop()
	start := time.Now()
	if err := probeIsolatedNativeTCP(cancelled, docker, owner, id, 18443, func(context.Context) error { return nil }); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("rollout deadline was not preserved: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("rollout cancellation took too long: %s", elapsed)
	}
}

// Docker exec failures cannot be mistaken for failed socket connections, and
// an exec that never ran the fixed probe cannot satisfy readiness.
func TestIsolatedNativeTCPProbeDistinguishesTransportFromSocket(t *testing.T) {
	id := strings.Repeat("a", 64)
	owner := "isolated-probe-owner"
	short, _ := json.Marshal([]any{id, true, owner})
	full, _ := json.Marshal([]any{id, isolatedPKINativeConfig, isolatedPKINativeImage, true, owner, "true", true, []any{"ALL"}, []any{"no-new-privileges"}})
	for _, tc := range []struct{ name, action, want string }{
		{"socket refused", "printf 'native-tcp-refused\\n'; exit 1", "original isolated native TCP port unavailable"},
		{"docker exec failed", "exit 125", "original isolated native TCP transport unavailable"},
		{"probe did not run", "exit 0", "original isolated native TCP transport unavailable"},
		{"connected", "printf 'native-tcp-connected\\n'; exit 0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := fmt.Sprintf(`#!/bin/sh
case "$1" in
 image) printf '%%s|linux/amd64\n' '%s' ;;
 inspect) case "$3" in *rtk.test.infrastructure*) printf '%%s\n' '%s' ;; *) printf '%%s\n' '%s' ;; esac ;;
 exec) %s ;;
 *) exit 1 ;;
esac
`, shellQuote(isolatedPKINativeConfig), shellQuote(string(full)), shellQuote(string(short)), tc.action)
			docker := filepath.Join(t.TempDir(), "docker")
			if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			err := probeIsolatedNativeTCP(t.Context(), docker, owner, id, 18443, func(context.Context) error { return nil })
			if tc.want == "" && err != nil {
				t.Fatalf("unexpected failure: %v", err)
			}
			if tc.want != "" && (err == nil || err.Error() != tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}
