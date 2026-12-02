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

// A native command may depend on the simulated API. It must not block other
// observations, and a generation replaced during execution cannot succeed.
func TestIsolatedNativeExecAllowsConcurrentObservation(t *testing.T) {
	for _, mode := range []string{"observation", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			m, g, records := isolatedNativeCurrentObservationFixture(t, false)
			raw, err := json.Marshal(records)
			if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
				t.Fatal("fixture records unavailable", err)
			}
			script := `#!/usr/bin/env python3
import json,os,sys,time
root=os.path.dirname(__file__)
a=sys.argv[1:]
if len(a)==4 and a[:2]==['inspect','--format']:
 with open(os.path.join(root,'inspected.json')) as f: r=json.load(f)[a[3]]
 if a[2].startswith('{{index'): print(str(r[6])+'|'+str(r[3]).lower()+'|'+str(r[9]))
 else: print(json.dumps(r))
 sys.exit(0)
if len(a)>=3 and a[:2]==['exec','-i']:
 open(os.path.join(root,'exec-started'),'w').close()
 while not os.path.exists(os.path.join(root,'exec-release')): time.sleep(0.01)
 sys.exit(0)
sys.exit(19)
`
			if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			release := filepath.Join(m.root, "exec-release")
			defer os.WriteFile(release, nil, 0600)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			parts := strings.Split(g.ID, "/")
			done := make(chan error, 1)
			go func() {
				_, _, err := m.execute(ctx, parts[1], "deployment/"+parts[2], "app", []string{"fixture-command"}, nil)
				done <- err
			}()
			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(m.root, "exec-started")); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("exec ended before observation: %v", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("exec did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			observed := make(chan error, 1)
			go func() {
				if mode == "replacement" {
					m.mu.Lock()
					delete(m.active, g.ID)
					m.mu.Unlock()
					observed <- nil
				} else {
					observed <- m.VerifyInventory(ctx, parts[0], parts[1], parts[2])
				}
			}()
			select {
			case err := <-observed:
				if err != nil {
					t.Fatalf("original observation failed during exec: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("running container command blocked unrelated native observation")
			}
			if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			err = <-done
			if mode == "replacement" && err == nil {
				t.Fatal("replaced generation produced a successful command result")
			}
			if mode == "observation" && err != nil {
				t.Fatal("original exec failed", err)
			}
		})
	}
}
