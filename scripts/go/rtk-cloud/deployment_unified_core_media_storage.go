package main

import "strings"

// Structured storage intent is authoritative. Minimal scopes with no selected
// target do not acquire an allocation prerequisite merely from API defaults.
func environmentCoreMediaConfigured(cfg deploymentConfig) bool {
	target := cfg.Storage.RuntimeMedia
	return target.Bucket != "" || target.Region != "" || target.Prefix != ""
}

func environmentNeedsMediaStorage(cfg deploymentConfig) bool {
	return cfg.Values["VIDEO_STORAGE_SERVICE_REGISTRATION_ENABLED"] == "true" ||
		environmentCoreMediaConfigured(cfg) && lkeClipDirectUploadEnabled(cfg.Values) && cfg.Values["VIDEO_STORAGE_CORE_CUTOVER_ENABLED"] != "true"
}

// Fresh preallocation may carry selected public intent, never an invented
// provider endpoint or evidence that the future bucket already exists.
func projectConfiguredCoreMediaInputs(cfg deploymentConfig, values map[string]string) {
	if !environmentCoreMediaConfigured(cfg) {
		return
	}
	target := cfg.Storage.RuntimeMedia
	values["VIDEO_CLOUD_BLOB_BUCKET"], values["VIDEO_CLOUD_BLOB_REGION"], values["VIDEO_CLOUD_BLOB_PREFIX"] = target.Bucket, target.Region, target.Prefix
}

// Executable consumers use the original same-target allocation observation.
// Other feature flags and the selected configuration remain unchanged.
func projectCoreMediaRenderInputs(cfg deploymentConfig, observation environmentOTAStorageObservation, values map[string]string) error {
	if !environmentNeedsMediaStorage(cfg) {
		return nil
	}
	if err := validateMediaStorageObservation(cfg, observation); err != nil {
		return err
	}
	if declared := strings.TrimRight(values["VIDEO_CLOUD_BLOB_ENDPOINT"], "/"); declared != "" && declared != strings.TrimRight(observation.Endpoint, "/") {
		return videoStorageStartupBlocker("", "declared media endpoint differs from the original selected allocation")
	}
	projectConfiguredCoreMediaInputs(cfg, values)
	values["VIDEO_CLOUD_BLOB_ENDPOINT"] = observation.Endpoint
	return nil
}
