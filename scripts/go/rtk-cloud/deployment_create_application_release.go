package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Re-read the admitted release here. Qualification runs all six checks even
// after a target failure, so a failed target must not select an arbitrary ref.
func verifyApplicationRelease(ctx context.Context, cfg deploymentConfig, e *environmentCreateExecution, release environmentRelease) error {
	if e == nil || e.Store.Environment != cfg.Environment || !supportsPKIMaintenance(cfg.Environment) || !applicationRecoveryCheckpoint(e.Journal) {
		return environmentReleaseFailure(nil, "deployment.release.source", "workspace", "missing original application checkpoint", environmentReleaseSourceNext)
	}
	parent, err := authenticatedCreateOperatorPlan(e.Store, e)
	if err != nil || parent.ConfigurationSHA256 != deploymentplan.Digest(cfg) || deploymentplan.Digest(parent.Release) != deploymentplan.Digest(release) || release.Environment != cfg.Environment || release.Stack != cfg.Values["CLOUD_STACK_NAME"] {
		return environmentReleaseFailure(err, "deployment.release.source", "workspace", "release differs from the original admitted application plan", environmentReleaseSourceNext)
	}
	return withApplicationReleaseCheckout(ctx, cfg, e.Store, release.WorkspaceRevision, func(checkout string) error {
		return verifyReleaseFromCheckout(ctx, cfg, checkout, release, environmentCIImageCommand(cfg))
	})
}

// A recovery checker can be newer than the immutable Release. Do not switch
// the operator's branch, change its index or borrow a different worktree.
func withApplicationReleaseCheckout(ctx context.Context, cfg deploymentConfig, store secretStore, revision string, verify func(string) error) (result error) {
	bad := func(reason string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return environmentReleaseFailure(nil, "deployment.release.source", "workspace", reason, environmentReleaseSourceNext)
	}
	if !deploymentUpgradeSHA.MatchString(revision) || !filepath.IsAbs(cfg.Workspace) || cfg.Environment != store.Environment || !supportsPKIMaintenance(cfg.Environment) {
		return bad("invalid release source or environment")
	}
	// Only local Git objects. Do not inherit alternate indexes, repository
	// redirects, URL rewrites, templates, hooks, or lazy network fetches.
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", `umask 077; exec git --no-replace-objects -c core.hooksPath=/dev/null "$@"`, "release-git"}, args...)...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0"}
		raw, err := cmd.Output()
		return strings.TrimSpace(string(raw)), err
	}
	head, err := git(cfg.Workspace, "rev-parse", "--verify", "HEAD")
	if err != nil || !deploymentUpgradeSHA.MatchString(head) {
		return bad("cannot read original workspace HEAD")
	}
	if head == revision {
		return verify(cfg.Workspace)
	}
	if _, err = git(cfg.Workspace, "merge-base", "--is-ancestor", revision, head); err != nil {
		return bad("admitted release is unavailable or outside the original workspace history")
	}
	if _, err = git(cfg.Workspace, "diff", "--quiet", "--no-ext-diff", "--no-textconv", revision, "--", ".gitmodules", "cloud_deploy", "cloud_env/"+cfg.Environment); err != nil {
		return bad("release deployment inputs differ from the original workspace")
	}
	tmp := filepath.Join(store.Root, "deployment", "tmp")
	if validateEnvironmentPreflightDirectories(store, filepath.Dir(tmp)) != nil || ensurePrivateDirectory(tmp) != nil || validateEnvironmentPreflightDirectories(store, tmp) != nil {
		return bad("private release checkout directory unavailable")
	}
	dir, err := os.MkdirTemp(tmp, "release-source-")
	if err != nil {
		return bad("cannot isolate original release")
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			result = errors.Join(result, bad("private release checkout cleanup failed"))
		}
	}()
	// Only the root's submodule declaration needs a worktree. The referenced
	// commit tree is used for all gitlinks. No script or service is copied.
	for _, args := range [][]string{
		{"clone", "--local", "--shared", "--no-checkout", "--no-tags", "--template=", "--", cfg.Workspace, "."},
		{"sparse-checkout", "set", "--no-cone", "/.gitmodules"},
		{"checkout", "--detach", revision},
	} {
		if _, err = git(dir, args...); err != nil {
			return bad("cannot check out the original release from local objects")
		}
	}
	if actual, err := git(dir, "rev-parse", "--verify", "HEAD"); err != nil || actual != revision {
		return bad("isolated checkout differs from the original release")
	}
	return verify(dir)
}
