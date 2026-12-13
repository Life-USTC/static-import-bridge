package main

import (
	"context"
	"strings"
	"testing"
)

func TestCommandConfiguration(t *testing.T) {
	for _, name := range []string{"STATIC_IMPORT_WEBHOOK_SECRET", "STATIC_SNAPSHOT_PATH", "STATIC_SNAPSHOT_MANIFEST_URL", "DATABASE_URL"} {
		t.Setenv(name, "")
	}
	for _, tc := range []struct {
		args     []string
		required string
	}{
		{nil, "usage"},
		{[]string{"unexpected"}, "usage"},
		{[]string{"worker", "unused"}, "usage"},
		{[]string{"webhook"}, "STATIC_IMPORT_WEBHOOK_SECRET"},
		{[]string{"worker"}, "STATIC_SNAPSHOT_MANIFEST_URL"},
		{[]string{"load"}, "STATIC_SNAPSHOT_PATH"},
		{[]string{"load-manifest"}, "STATIC_SNAPSHOT_MANIFEST_URL"},
	} {
		if err := run(t.Context(), tc.args); err == nil || !strings.Contains(err.Error(), tc.required) {
			t.Errorf("run(%v): %v", tc.args, err)
		}
	}
	t.Setenv("STATIC_SNAPSHOT_MANIFEST_URL", "https://example.test/snapshot-manifest.json")
	if err := run(t.Context(), []string{"worker"}); err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", "deliberately-invalid-private-connection")
	if err := run(t.Context(), []string{"worker"}); err == nil || strings.Contains(err.Error(), "private-connection") {
		t.Fatal("unsafe connection error")
	}
}

func TestBooleanSettings(t *testing.T) {
	for _, tc := range []struct {
		raw            string
		value, invalid bool
	}{
		{" True ", true, false}, {"1", true, false}, {"FALSE", false, false}, {"0", false, false}, {"", false, true}, {"yes", false, true},
	} {
		t.Setenv("STATIC_LOADER_DRY_RUN", tc.raw)
		got, err := boolSetting("STATIC_LOADER_DRY_RUN")
		if got != tc.value || (err != nil) != tc.invalid {
			t.Errorf("setting %q: %v %v", tc.raw, got, err)
		}
	}
}
func TestHealthcheckHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if healthcheck(ctx) == nil {
		t.Fatal("canceled request reported a healthy service")
	}
}
