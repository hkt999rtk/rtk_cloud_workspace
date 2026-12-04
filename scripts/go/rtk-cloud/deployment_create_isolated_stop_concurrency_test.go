package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsolatedNativeStopAllowsOtherObservations(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	parts := strings.Split(g.ID, "/")
	if err := os.Remove(filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("fixture records unavailable", err)
	}
	script := `#!/usr/bin/env python3
import json,os,sys,time
root=os.path.dirname(__file__); p=os.path.join(root,'inspected.json'); a=sys.argv[1:]
with open(p) as f:r=json.load(f)
if len(a)==4 and a[:2]==['inspect','--format'] and a[3] in r:
 print(json.dumps(r[a[3]]));sys.exit(0)
if len(a)==4 and a[:2]==['stop','--time'] and a[3] in r:
 marker=os.path.join(root,'stop-started')
 if not os.path.exists(marker):
  open(marker,'w').close()
  while not os.path.exists(os.path.join(root,'stop-release')):time.sleep(0.01)
 r[a[3]][3]=False
 with open(p,'w') as f:json.dump(r,f)
 sys.exit(0)
sys.exit(19)
`
	if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		done <- m.stopIsolatedNativeGenerationWithoutObservationLock(ctx, g, true)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(m.root, "stop-started")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("owned stop did not start: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("owned stop did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	acquired := make(chan struct{})
	go func() { m.mu.Lock(); m.mu.Unlock(); close(acquired) }()
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Error("stopping an owned container blocked unrelated observation")
	}
	if err := os.WriteFile(filepath.Join(m.root, "stop-release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-acquired
}
