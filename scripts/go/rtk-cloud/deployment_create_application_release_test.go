package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestApplicationReleaseCheckout(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			store := makeIsolatedTestSecretStore(t, env)
			if err := ensurePrivateDirectory(filepath.Join(store.Root, "deployment")); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			git := func(args ...string) string { return migrationSourceGit(t, root, args...) }
			git("init", "-q")
			writeTestFile(t, filepath.Join(root, ".gitmodules"), "[submodule \"service\"]\n path = repos/rtk_video_cloud\n url = https://example.invalid/service\n")
			input := filepath.Join(root, "cloud_env", env, "deployment.env")
			writeTestFile(t, input, "original")
			git("add", ".")
			repo := t.TempDir()
			migrationSourceGit(t, repo, "init", "-q")
			migrationSourceGit(t, repo, "commit", "--allow-empty", "-qm", "original service")
			service := migrationSourceGit(t, repo, "rev-parse", "HEAD")
			git("update-index", "--add", "--cacheinfo", "160000,"+service+",repos/rtk_video_cloud")
			git("commit", "-qm", "admitted")
			revision := git("rev-parse", "HEAD")
			cfg := deploymentConfig{Environment: env, Workspace: root}
			check := func(dir string) error {
				t.Helper()
				if got := migrationSourceGit(t, dir, "rev-parse", "HEAD"); got != revision {
					t.Fatal("wrong release HEAD", got)
				}
				if !strings.Contains(migrationSourceGit(t, dir, "ls-tree", "HEAD", "--", "repos/rtk_video_cloud"), service) {
					t.Fatal("service pin changed")
				}
				return nil
			}
			ctx := t.Context()
			if err := withApplicationReleaseCheckout(ctx, cfg, store, revision, func(dir string) error {
				if dir != root {
					t.Fatal("matching workspace replaced")
				}
				return check(dir)
			}); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(root, "checker.go"), "newer checker")
			git("add", "checker.go")
			git("commit", "-qm", "new checker")
			head := git("rev-parse", "HEAD")
			// The original deployment configuration may itself be in a linked worktree.
			linked := filepath.Join(t.TempDir(), "linked")
			git("worktree", "add", "--detach", linked, head)
			root = linked
			cfg.Workspace = root
			input = filepath.Join(root, "cloud_env", env, "deployment.env")
			writeTestFile(t, filepath.Join(root, "checker.go"), "uncommitted work")
			serviceDir := filepath.Join(root, "repos/rtk_video_cloud")
			migrationSourceGit(t, repo, "worktree", "add", "--detach", serviceDir, service)
			status := git("status", "--porcelain")
			sentinel := errors.New("publication rejected")
			for _, verdict := range []error{nil, sentinel} {
				var isolated string
				err := withApplicationReleaseCheckout(ctx, cfg, store, revision, func(dir string) error {
					isolated = dir
					if filepath.Dir(dir) != filepath.Join(store.Root, "deployment", "tmp") || migrationSourceGit(t, dir, "rev-parse", "--abbrev-ref", "HEAD") != "HEAD" {
						t.Fatal("not private detached checkout")
					}
					if err := check(dir); err != nil {
						return err
					}
					return verdict
				})
				if isolated == "" || err != verdict {
					t.Fatal("release verification skipped or changed", err)
				}
				if _, err = os.Stat(isolated); !os.IsNotExist(err) {
					t.Fatal("left checkout behind")
				}
			}
			if raw, err := os.ReadFile(filepath.Join(root, "checker.go")); err != nil || string(raw) != "uncommitted work" || git("status", "--porcelain") != status || git("rev-parse", "HEAD") != head {
				t.Fatal("modified original checkout")
			}
			// Exercise the actual source checks against the detached workspace
			// and the original service checkout. Stop before external OCI or CI I/O.
			release := environmentRelease{Environment: env, WorkspaceRevision: revision, Images: map[string]environmentReleaseImage{
				"LKE_VIDEO_CLOUD_IMAGE": {Reference: "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("c", 64), SourceRevision: service},
			}}
			for _, drift := range []bool{false, true} {
				if drift {
					migrationSourceGit(t, serviceDir, "commit", "--allow-empty", "-qm", "unexpected service")
				}
				inspected := false
				err := withApplicationReleaseCheckout(ctx, cfg, store, revision, func(dir string) error {
					run := func(ctx context.Context, command string, args ...string) ([]byte, error) {
						if command == "git" {
							return deploymentUpgradeCommand(ctx, command, args...)
						}
						if command == "docker" && args[0] == "pull" {
							return nil, nil
						}
						if command == "docker" && args[0] == "image" {
							inspected = true
							return nil, sentinel
						}
						t.Fatal("unexpected external command", command)
						return nil, sentinel
					}
					return verifyReleaseFromCheckout(ctx, cfg, dir, release, run, environmentImageSelection{Environment: env})
				})
				if err == nil || inspected == drift || drift && !strings.Contains(err.Error(), "source checkout differs") {
					t.Fatal("service source verification", drift, err)
				}
			}
			reject := func(ctx context.Context, cfg deploymentConfig, rev string) {
				t.Helper()
				if err := withApplicationReleaseCheckout(ctx, cfg, store, rev, func(string) error { t.Fatal("accepted unexpected input"); return nil }); err == nil {
					t.Fatal("expected blocker")
				}
			}
			reject(ctx, cfg, "HEAD")
			reject(ctx, cfg, strings.Repeat("9", 40))
			other := cfg
			other.Environment = "prod"
			reject(ctx, other, revision)
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			reject(canceled, cfg, revision)
			writeTestFile(t, input, "changed")
			reject(ctx, cfg, revision)
		})
	}
}

func TestApplicationReleaseRejectsSubstitution(t *testing.T) {
	e, _, _, _ := applicationProductsFixture(t, "staging")
	parent, err := authenticatedCreateOperatorPlan(e.Store, e)
	if err != nil {
		t.Fatal(err)
	}
	cfg := deploymentConfig{Environment: "staging", Adapter: "lke", Values: map[string]string{"CLOUD_STACK_NAME": e.Journal.Stack, "DEPLOYMENT_PREFLIGHT_VALIDITY_SECONDS": "600"}}
	if parent.ConfigurationSHA256 != deploymentplan.Digest(cfg) {
		t.Fatal("stale test configuration")
	}
	before := deploymentplan.Digest(e.Journal)
	replacement := parent.Release
	replacement.WorkspaceRevision = strings.Repeat("b", 40)
	if err = verifyApplicationRelease(t.Context(), cfg, e, replacement); err == nil || !strings.Contains(err.Error(), "differs from the original admitted") {
		t.Fatal("substitution", err)
	}
	cfg.Environment = "dev"
	if err = verifyApplicationRelease(t.Context(), cfg, e, parent.Release); err == nil || deploymentplan.Digest(e.Journal) != before {
		t.Fatal("cross environment or changed history")
	}
}
