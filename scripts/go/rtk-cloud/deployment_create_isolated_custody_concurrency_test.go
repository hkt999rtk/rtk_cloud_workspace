package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedCustodyDeleteDoesNotBlockPeer(t *testing.T) {
	root := t.TempDir()
	ns := "video-cloud-dev-video-cloud"
	owner := "isolated-owner"
	h := &isolatedCustodyJobs{
		c:       &isolatedOpenBaoFirstController{objects: root, foundationOwner: owner},
		manager: &isolatedDeploymentRuntime{docker: filepath.Join(root, "docker")},
		jobs:    map[string]*isolatedCustodyJob{},
	}
	withJob := func(label string) (string, []byte) {
		name := "pki-custody-inspect-" + strings.Repeat(label, 32)
		uid := "original-" + label
		obj := deploymentplan.Object{"kind": "Job", "metadata": deploymentplan.Object{"name": name, "namespace": ns, "uid": uid}}
		raw, err := json.Marshal(obj)
		if err != nil || os.WriteFile(filepath.Join(root, "Job_"+ns+"_"+name+".json"), raw, 0600) != nil {
			t.Fatal("cannot set original Job", err)
		}
		h.jobs[ns+"/"+name] = &isolatedCustodyJob{Object: obj, Inputs: map[string]deploymentplan.Object{deploymentplan.ID(obj): obj}, Container: strings.Repeat(label, 64), PodName: name + "-native-0"}
		request, err := json.Marshal(deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": deploymentplan.Object{"uid": uid}, "gracePeriodSeconds": 0, "propagationPolicy": "Foreground"})
		if err != nil {
			t.Fatal(err)
		}
		return name, request
	}
	a, reqA := withJob("a")
	b, reqB := withJob("b")
	const docker = `#!/bin/sh
set -eu
dir=$(dirname "$0")
case "$1" in
 inspect) printf '%s|isolated-owner|original-%s\n' "$4" "${4%"${4#?}"}" ;;
 rm)
  if [ "${3%"${3#?}"}" = a ]; then
   touch "$dir/first-removing"
   while [ ! -f "$dir/release-first" ]; do sleep 0.01; done
  fi ;;
 ps) ;;
 *) exit 2 ;;
esac
`
	if err := os.WriteFile(h.manager.docker, []byte(docker), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	first := make(chan error, 1)
	var pendingPeer <-chan error
	go func() { first <- h.PrepareDelete(ctx, ns, a, reqA) }()
	defer func() {
		if err := os.WriteFile(filepath.Join(root, "release-first"), nil, 0600); err != nil {
			t.Error(err)
			cancel()
		}
		if err := <-first; err != nil {
			t.Errorf("original Job cleanup failed: %v", err)
		}
		if pendingPeer != nil {
			<-pendingPeer
		}
	}()
	for {
		if _, err := os.Stat(filepath.Join(root, "first-removing")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("first original Job did not start removal")
		case <-time.After(10 * time.Millisecond):
		}
	}
	second := make(chan error, 1)
	go func() { second <- h.PrepareDelete(ctx, ns, b, reqB) }()
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("peer cleanup failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		pendingPeer = second
		t.Error("the unrelated original Job could not clean up while its peer was stopping")
	}
}
