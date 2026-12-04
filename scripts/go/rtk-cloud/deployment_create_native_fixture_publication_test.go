package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type isolatedNativePublication struct {
	Revision, API, MQTT, OpenBao string
	RunID                        int64
	Attempt                      int
	Manifest                     []byte
}

func readIsolatedNativePublication(path string) (isolatedNativePublication, error) {
	var p isolatedNativePublication
	raw, err := readBoundedEnvironmentFile(path, true)
	if err != nil {
		return p, err
	}
	var manifest struct {
		Schema     string `json:"schema"`
		Run        string `json:"run_id"`
		Attempt    string `json:"run_attempt"`
		Repository string `json:"repository"`
		Source     string `json:"source_commit"`
		Images     map[string]struct {
			Image  string `json:"image"`
			Digest string `json:"digest"`
		} `json:"images"`
	}
	if err = json.Unmarshal(raw, &manifest); err != nil {
		return p, err
	}
	if manifest.Schema != "rtk-service-image/v1" || manifest.Repository != "hkt999rtk/rtk_video_cloud" || !deploymentUpgradeSHA.MatchString(manifest.Source) {
		return p, errInvalidIsolatedPublication()
	}
	p.Revision = manifest.Source
	p.RunID, err = strconv.ParseInt(manifest.Run, 10, 64)
	if err != nil || p.RunID <= 0 {
		return p, errInvalidIsolatedPublication()
	}
	p.Attempt, err = strconv.Atoi(manifest.Attempt)
	if err != nil || p.Attempt <= 0 {
		return p, errInvalidIsolatedPublication()
	}
	p.Manifest = append([]byte(nil), raw...)
	refs := map[string]*string{"video_cloud_api": &p.API, "emqx_pki": &p.MQTT, "openbao_pki": &p.OpenBao}
	repos := map[string]string{"video_cloud_api": "video-cloud-api", "emqx_pki": "video-cloud-emqx-pki", "openbao_pki": "video-cloud-openbao-pki"}
	for role, dest := range refs {
		image := manifest.Images[role]
		if image.Image != "ghcr.io/hkt999rtk/rtk_video_cloud/"+repos[role] || !immutableEnvironmentImage.MatchString(image.Image+"@"+image.Digest) {
			return p, errInvalidIsolatedPublication()
		}
		*dest = image.Image + "@" + image.Digest
	}
	return p, nil
}

func errInvalidIsolatedPublication() error {
	return environmentCreateBootstrapBlocker("native test fixture must declare one exact Video Cloud publication")
}

func TestIsolatedNativePublicationRequiresExactSuppliedImages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	raw := `{"schema":"rtk-service-image/v1","run_id":"123456","run_attempt":"2","primary_tag":"sha-selected","service_registration_manifests":{},"repository":"hkt999rtk/rtk_video_cloud","source_commit":"` + strings.Repeat("a", 40) + `","images":{`
	for i, role := range []string{"video_cloud_api", "emqx_pki", "openbao_pki"} {
		if i > 0 {
			raw += ","
		}
		name := map[string]string{"video_cloud_api": "video-cloud-api", "emqx_pki": "video-cloud-emqx-pki", "openbao_pki": "video-cloud-openbao-pki"}[role]
		raw += `"` + role + `":{"image":"ghcr.io/hkt999rtk/rtk_video_cloud/` + name + `","digest":"sha256:` + strings.Repeat(string(rune('b'+i)), 64) + `"}`
	}
	raw += `}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := readIsolatedNativePublication(path)
	if err != nil || p.RunID != 123456 || p.Attempt != 2 || string(p.Manifest) != raw || p.Revision != strings.Repeat("a", 40) || !strings.HasSuffix(p.OpenBao, strings.Repeat("d", 64)) {
		t.Fatal("provided fixture selection was not retained", err)
	}
	for _, bad := range []string{strings.Replace(raw, "sha256:", "tag:", 1), strings.Replace(raw, "video-cloud-emqx-pki", "foreign", 1), `{}`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readIsolatedNativePublication(path); err == nil {
			t.Fatal("invalid publication accepted")
		}
	}
}
