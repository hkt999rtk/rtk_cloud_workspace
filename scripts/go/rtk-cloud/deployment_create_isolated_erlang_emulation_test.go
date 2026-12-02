package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const isolatedMQTTNativeConfig = "sha256:61798dfafcad8c760664b3376573ff80a179c968e673ef10a2fcb5d6a6c03da7"
const isolatedErlangVMArgumentsPath = "/opt/emqx/etc/vm.args"

func isolatedNativeErlangNeedsSingleMapping(ctx context.Context, docker, image, imageID string) (bool, error) {
	if image != isolatedMQTTNativeImage {
		return false, nil
	}
	bad := func(reason string) (bool, error) {
		return false, errors.New("isolated amd64 Erlang emulation: " + reason)
	}
	if imageID != isolatedMQTTNativeConfig {
		return bad("selected MQTT image config changed")
	}
	raw, err := exec.CommandContext(ctx, docker, "image", "inspect", "--format", `[{{json .Id}},{{json .Os}},{{json .Architecture}},{{json .RepoDigests}}]`, image).Output()
	var fields []json.RawMessage
	var id, system, architecture string
	var digests []string
	if err != nil || json.Unmarshal(raw, &fields) != nil || len(fields) != 4 || json.Unmarshal(fields[0], &id) != nil || json.Unmarshal(fields[1], &system) != nil || json.Unmarshal(fields[2], &architecture) != nil || json.Unmarshal(fields[3], &digests) != nil || id != imageID || system != "linux" || architecture != "amd64" {
		return bad("selected original linux/amd64 MQTT config unavailable")
	}
	bound := false
	for _, digest := range digests {
		bound = bound || digest == image
	}
	if !bound {
		return bad("selected MQTT digest binding unavailable")
	}
	raw, err = exec.CommandContext(ctx, docker, "info", "--format", `{{json .Architecture}}`).Output()
	var engine string
	if err != nil || json.Unmarshal(raw, &engine) != nil || engine == "" {
		return bad("actual Docker engine architecture unavailable")
	}
	return engine == "aarch64" || engine == "arm64", nil
}

// Preserve the selected image's argument file byte-for-byte and append only the
// local emulator mapping. Comments are not active VM options.
func isolatedErlangSingleMappingArguments(original []byte) ([]byte, error) {
	explicit := false
	for _, line := range strings.Split(string(original), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		for i, field := range fields {
			if !strings.Contains(field, "+JMsingle") {
				continue
			}
			if explicit || field != "+JMsingle" || i+1 >= len(fields) || fields[i+1] != "true" {
				return nil, errors.New("isolated amd64 Erlang emulation: original vm.args contradict +JMsingle true or declare an ambiguous mapping")
			}
			explicit = true
		}
	}
	copied := append([]byte(nil), original...)
	if explicit {
		return copied, nil
	}
	return append(copied, []byte("\n+JMsingle true\n")...), nil
}

// The selected supervisor deliberately filters ERL_FLAGS from its child. Mount
// the exact pinned image's public VM argument file instead, retaining its mode
// so the stock startup script can copy and append to its generated arguments.
// Caller owns the original projector and stops native processes before cleanup.
func isolatedNativeErlangExecutionMounts(ctx context.Context, docker, image, imageID string, projector *isolatedAccountRuntime) ([]string, error) {
	needed, err := isolatedNativeErlangNeedsSingleMapping(ctx, docker, image, imageID)
	if err != nil || !needed {
		return nil, err
	}
	bad := errors.New("isolated amd64 Erlang original argument projection unavailable")
	if projector == nil || projector.docker != docker || projector.owner == "" || projector.image != isolatedPKINativeImage {
		return nil, bad
	}
	raw, err := exec.CommandContext(ctx, docker, "run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+projector.owner, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--entrypoint", "/bin/sh", image, "-ec", `stat -c '%u:%g:%a' /opt/emqx/etc/vm.args; cat /opt/emqx/etc/vm.args`).Output()
	metadata, original, ok := bytes.Cut(raw, []byte("\n"))
	if err != nil || !ok || string(metadata) != "1000:1000:664" || len(original) == 0 || len(original) > 64<<10 {
		return nil, bad
	}
	payload, err := isolatedErlangSingleMappingArguments(original)
	if err != nil {
		return nil, err
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	if tw.WriteHeader(&tar.Header{Name: "vm.args", Mode: 0664, Uid: 1000, Gid: 1000, Size: int64(len(payload)), Typeflag: tar.TypeReg}) != nil {
		return nil, bad
	}
	if _, err = tw.Write(payload); err != nil || tw.Close() != nil {
		return nil, bad
	}
	nonce := make([]byte, 12)
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	volume := "rtk-erlang-vmargs-" + hex.EncodeToString(nonce)
	if _, err = exec.CommandContext(ctx, docker, "volume", "create", "--label", "rtk.test.owner="+projector.owner, volume).Output(); err != nil {
		return nil, bad
	}
	projector.volumes = append(projector.volumes, volume)
	owner, err := exec.CommandContext(ctx, docker, "volume", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, volume).Output()
	if err != nil || strings.TrimSpace(string(owner)) != projector.owner {
		return nil, bad
	}
	cmd := exec.CommandContext(ctx, docker, "run", "--rm", "--interactive", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+projector.owner, "--network", "none", "--user", "0:0", "--read-only", "--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--mount", "type=volume,src="+volume+",dst=/volume,volume-nocopy", "--entrypoint", "/bin/tar", projector.image, "--extract", "--file", "-", "--directory", "/volume", "--same-owner", "--same-permissions")
	cmd.Stdin = &archive
	if cmd.Run() != nil {
		return nil, bad
	}
	return []string{"--mount", "type=volume,src=" + volume + ",dst=" + isolatedErlangVMArgumentsPath + ",volume-subpath=vm.args,readonly,volume-nocopy"}, nil
}

// Full stock broker boot through the unchanged selected supervisor's child-env
// allowlist. No PKI/data credentials or deployment state are involved. A healthy
// short start_clean VM alone does not qualify this embedded production boot.
func verifyIsolatedNativeErlangRuntime(ctx context.Context, docker string) (result error) {
	// Emulated stock broker startup shares this budget with image setup; keep
	// the full stable-readiness and QUIC checks even on a busy Docker host.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	root, err := os.MkdirTemp("/private/tmp", "rtk-erlang-stock-precondition-")
	if err != nil {
		return err
	}
	if os.Chmod(root, 0700) != nil {
		return errors.New("private native broker evidence unavailable")
	}
	defer func() {
		if result != nil {
			result = fmt.Errorf("%w; private native broker evidence: %s", result, root)
		}
	}()
	save := func(name string, raw []byte) error { return os.WriteFile(filepath.Join(root, name), raw, 0600) }
	nonce := make([]byte, 12)
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	owner := "rtk-erlang-stock-" + hex.EncodeToString(nonce)
	projector := &isolatedAccountRuntime{docker: docker, owner: owner, image: isolatedPKINativeImage, root: root}
	defer projector.close()
	mounts, err := isolatedNativeErlangExecutionMounts(ctx, docker, isolatedMQTTNativeImage, isolatedMQTTNativeConfig, projector)
	if err != nil {
		return err
	}
	cid, started := "", ""
	inspect := func(check context.Context) (bool, bool) {
		raw, err := exec.CommandContext(check, docker, "inspect", "--format", `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json (index .Config.Labels "rtk.test.owner")}},{{json .HostConfig.NetworkMode}},{{json .State.Running}},{{json .State.StartedAt}}]`, owner).Output()
		var a []any
		if err != nil || json.Unmarshal(raw, &a) != nil || len(a) != 7 || len(fmt.Sprint(a[0])) != 64 || cid != "" && a[0] != cid || a[1] != isolatedMQTTNativeConfig || a[2] != isolatedMQTTNativeImage || a[3] != owner || a[4] != "none" || started != "" && a[6] != started {
			return false, false
		}
		if cid == "" {
			cid = fmt.Sprint(a[0])
		}
		if started == "" {
			started = fmt.Sprint(a[6])
		}
		running, ok := a[5].(bool)
		return ok, running
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if owned, _ := inspect(cleanup); owned {
			raw, _ := exec.CommandContext(cleanup, docker, "logs", cid).CombinedOutput()
			_ = save("broker.log", raw)
			_ = exec.CommandContext(cleanup, docker, "rm", "--force", "--volumes", cid).Run()
		}
	}()
	args := []string{"run", "--detach", "--name", owner, "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", "none", "--user", "1000:1000", "--group-add", "1000", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
	args = append(args, mounts...)
	// Apply the pinned supervisor allowlist to these stock/no-PKI inputs. A
	// parent ERL_FLAGS value is absent from the actual broker environment.
	parent := map[string]string{"ERL_FLAGS": "+JMsingle true", "EMQX_NODE__NAME": "emqx@127.0.0.1"}
	for _, name := range sortedMapKeys(parent) {
		if strings.HasPrefix(name, "EMQX_") && !strings.HasPrefix(name, "EMQX_PKI_") || name == "PATH" || name == "HOME" || name == "LANG" {
			args = append(args, "--env", name+"="+parent[name])
		}
	}
	args = append(args, "--entrypoint", "/usr/local/bin/emqx", isolatedMQTTNativeImage, "foreground")
	raw, err := exec.CommandContext(ctx, docker, args...).Output()
	cid = strings.TrimSpace(string(raw))
	if err != nil || len(cid) != 64 {
		return errors.New("native stock broker launch unavailable")
	}
	var readySince time.Time
	var stable time.Duration
	for {
		owned, running := inspect(ctx)
		if !owned || !running {
			return errors.New("original native stock broker stopped before stable readiness")
		}
		probe, stop := context.WithTimeout(ctx, 15*time.Second)
		raw, err = exec.CommandContext(probe, docker, "exec", cid, "/usr/local/bin/emqx", "ctl", "status").CombinedOutput()
		stop()
		if save("status.log", raw) != nil {
			return errors.New("native status evidence unavailable")
		}
		if err == nil && strings.Contains(string(raw), "is started") {
			if readySince.IsZero() {
				readySince = time.Now()
			}
			stable = time.Since(readySince)
			if stable >= 25*time.Second {
				break
			}
		} else {
			readySince = time.Time{}
		}
		select {
		case <-ctx.Done():
			return errors.New("native stock broker did not sustain readiness")
		case <-time.After(2 * time.Second):
		}
	}
	raw, err = exec.CommandContext(ctx, docker, "exec", cid, "/usr/local/bin/emqx", "eval", `{lists:keymember(quicer,1,application:which_applications()),quicer_nif:open_lib()}.`).CombinedOutput()
	if save("quicer.log", raw) != nil || err != nil || !strings.Contains(strings.ReplaceAll(strings.ReplaceAll(string(raw), " ", ""), "\n", ""), "{true,{ok,false}}") {
		return errors.New("running stock broker lacks its actual QUIC application/native library")
	}
	raw, err = exec.CommandContext(ctx, docker, "exec", cid, "/bin/sh", "-ec", `for p in /proc/[0-9]*/comm; do if [ "$(cat "$p")" = beam.smp ]; then d=${p%/comm}; printf '%s\n' "${d##*/}"; fi; done`).Output()
	if err != nil {
		return errors.New("actual broker VM process unavailable")
	}
	actualMapping := false
	for _, pid := range strings.Fields(string(raw)) {
		if strings.Trim(pid, "0123456789") != "" {
			return errors.New("actual VM PID malformed")
		}
		command, err := exec.CommandContext(ctx, docker, "exec", cid, "/bin/cat", "/proc/"+pid+"/cmdline").Output()
		if err != nil {
			return err
		}
		if save("beam-"+pid+"-cmdline.bin", command) != nil {
			return errors.New("actual VM argument evidence unavailable")
		}
		fields := strings.Split(string(command), "\x00")
		single, config := false, ""
		for i, v := range fields {
			if i+1 < len(fields) {
				if (v == "-JMsingle" || v == "+JMsingle") && fields[i+1] == "true" {
					single = true
				}
				if v == "-config" {
					config = fields[i+1]
				}
			}
		}
		const prefix = "/opt/emqx/data/configs/app."
		if !strings.HasPrefix(config, prefix) || !strings.HasSuffix(config, ".config") {
			continue
		}
		stamp := strings.TrimSuffix(strings.TrimPrefix(config, prefix), ".config")
		if stamp == "" || strings.ContainsAny(stamp, "/\\\r\n\x00") {
			return errors.New("actual generated VM argument path malformed")
		}
		path := "/opt/emqx/data/configs/vm." + stamp + ".args"
		generated, err := exec.CommandContext(ctx, docker, "exec", cid, "/bin/cat", path).Output()
		if err != nil {
			return err
		}
		if save("generated-vm.args", generated) != nil {
			return errors.New("generated VM argument evidence unavailable")
		}
		lines := 0
		for _, line := range strings.Split(string(generated), "\n") {
			if strings.TrimSpace(line) == "+JMsingle true" {
				lines++
			}
		}
		needed, err := isolatedNativeErlangNeedsSingleMapping(ctx, docker, isolatedMQTTNativeImage, isolatedMQTTNativeConfig)
		if err != nil {
			return err
		}
		if !needed || single && lines == 1 {
			actualMapping = true
		}
	}
	if !actualMapping {
		return errors.New("running stock broker lacks its actual generated single-mapping arguments")
	}
	if owned, running := inspect(ctx); !owned || !running {
		return errors.New("original stock broker changed after native checks")
	}
	fmt.Printf("native stock MQTT boot, QUIC application and actual VM arguments passed after %s stable readiness; private evidence: %s\n", stable.Round(time.Millisecond), root)
	return nil
}

func TestIsolatedNativeErlangRuntimePrecondition(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_MQTT_LAUNCHER") != "1" {
		t.Skip("explicit owned native Erlang precondition required")
	}
	if path := os.Getenv("RTK_TEST_VIDEO_RELEASE_MANIFEST"); path != "" {
		raw, err := os.ReadFile(path)
		var manifest struct {
			Images map[string]struct{ Image, Digest string }
		}
		if err != nil || json.Unmarshal(raw, &manifest) != nil || manifest.Images["emqx_pki"].Image+"@"+manifest.Images["emqx_pki"].Digest != isolatedMQTTNativeImage {
			t.Fatal("native broker precondition requires the selected original MQTT release image")
		}
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyIsolatedNativeErlangRuntime(t.Context(), docker); err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedNativeErlangExecutionPlatform(t *testing.T) {
	for _, tc := range []struct {
		name, engine, imageArch, imageID string
		want, reject                     bool
	}{
		{name: "ARM-engine", engine: "aarch64", imageArch: "amd64", imageID: isolatedMQTTNativeConfig, want: true},
		{name: "ARM-alias", engine: "arm64", imageArch: "amd64", imageID: isolatedMQTTNativeConfig, want: true},
		{name: "native-amd64", engine: "x86_64", imageArch: "amd64", imageID: isolatedMQTTNativeConfig},
		{name: "foreign-image-platform", engine: "aarch64", imageArch: "arm64", imageID: isolatedMQTTNativeConfig, reject: true},
		{name: "changed-image-config", engine: "aarch64", imageArch: "amd64", imageID: "sha256:" + strings.Repeat("a", 64), reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, _ := json.Marshal(tc.engine)
			metadata, _ := json.Marshal([]any{tc.imageID, "linux", tc.imageArch, []string{isolatedMQTTNativeImage}})
			docker := filepath.Join(t.TempDir(), "docker")
			script := "#!/bin/sh\nset -eu\ncase \"$1\" in\ninfo) cat <<'JSON'\n" + string(info) + "\nJSON\n;;\nimage) cat <<'JSON'\n" + string(metadata) + "\nJSON\n;;\n*) exit 99;;\nesac\n"
			if os.WriteFile(docker, []byte(script), 0700) != nil {
				t.Fatal("isolated Docker observation fixture unavailable")
			}
			actual, err := isolatedNativeErlangNeedsSingleMapping(t.Context(), docker, isolatedMQTTNativeImage, isolatedMQTTNativeConfig)
			if (err != nil) != tc.reject || !tc.reject && actual != tc.want {
				t.Fatal("selected engine/image adaptation differs", actual, err)
			}
		})
	}
	if needed, err := isolatedNativeErlangNeedsSingleMapping(t.Context(), "must-not-execute", isolatedPKINativeImage, isolatedPKINativeConfig); needed || err != nil {
		t.Fatal("non-Erlang native process changed", err)
	}
}

func TestIsolatedNativeErlangArgumentsPreserveOriginal(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		reject       bool
	}{
		{name: "append", source: "# pinned image arguments\n+A 4\n"},
		{name: "comment-is-not-mapping", source: "#+JMsingle false\n+A 4\n"},
		{name: "existing-single", source: "+JMsingle true\n+A 4\n"},
		{name: "conflicting", source: "+JMsingle false\n", reject: true},
		{name: "ambiguous", source: "+JMsingle true\n+JMsingle true\n", reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := []byte(tc.source)
			before := append([]byte(nil), original...)
			actual, err := isolatedErlangSingleMappingArguments(original)
			if (err != nil) != tc.reject {
				t.Fatal("original mapping conflict result differs", err)
			}
			if !bytes.Equal(original, before) {
				t.Fatal("original pinned arguments changed")
			}
			if tc.reject {
				return
			}
			expected := tc.source + "\n+JMsingle true\n"
			if tc.name == "existing-single" {
				expected = tc.source
			}
			if string(actual) != expected {
				t.Fatal("platform overlay changed original arguments beyond the required append")
			}
		})
	}
}
