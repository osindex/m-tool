package uiapp

import (
	"slices"
	"testing"

	"mcore/internal/clitools"
)

func TestCLITelemetryOptOutToggleAndTerminalEnv(t *testing.T) {
	home := t.TempDir()
	cliHome := t.TempDir()

	app, err := New(home)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer app.Close()
	app.SetCLIUserHome(cliHome)

	// Default: terminal injects telemetry opt-out env vars.
	envOn, _ := app.BuildTerminalEnv(false)
	for _, want := range []string{"DISABLE_TELEMETRY=1", "DO_NOT_TRACK=1", "OTEL_SDK_DISABLED=true"} {
		if !slices.Contains(envOn, want) {
			t.Fatalf("expected %s in default BuildTerminalEnv, got %v", want, envOn)
		}
	}

	// Explicit enable writes ~/.claude/settings.json and sets cliTelemetryApplied=true.
	app.ApplyCLITelemetryOptOut(true)
	if !clitools.DetectTelemetryOptOut(cliHome) {
		t.Fatal("expected DetectTelemetryOptOut=true after ApplyCLITelemetryOptOut(true)")
	}
	if !app.cliTelemetryApplied.Peek() || !app.cliDisableTelemetry.Peek() {
		t.Fatalf("expected UI signals enabled, applied=%v cfg=%v", app.cliTelemetryApplied.Peek(), app.cliDisableTelemetry.Peek())
	}

	// Explicit disable reverts MCore-owned keys and stops terminal injection.
	app.ApplyCLITelemetryOptOut(false)
	if clitools.DetectTelemetryOptOut(cliHome) {
		t.Fatal("expected DetectTelemetryOptOut=false after ApplyCLITelemetryOptOut(false)")
	}
	if app.cliTelemetryApplied.Peek() || app.cliDisableTelemetry.Peek() {
		t.Fatalf("expected UI signals disabled, applied=%v cfg=%v", app.cliTelemetryApplied.Peek(), app.cliDisableTelemetry.Peek())
	}
	envOff, _ := app.BuildTerminalEnv(false)
	for _, forbidden := range []string{"DISABLE_TELEMETRY=1", "OTEL_SDK_DISABLED=true"} {
		if slices.Contains(envOff, forbidden) {
			t.Fatalf("did not expect %s in BuildTerminalEnv when disabled", forbidden)
		}
	}
}
