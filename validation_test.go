package main

import (
	"context"
	"testing"
)

func TestValidationRequiresExplicitIsolatedDataDirectory(t *testing.T) {
	previous := configuredDataDir.Load()
	defer configuredDataDir.Store(previous)
	configuredDataDir.Store(nil)
	if _, err := runNativeValidation(context.Background()); err == nil {
		t.Fatal("validation allowed implicit user data directory")
	}
}

func TestValidationReportDistinguishesFailuresAndSkips(t *testing.T) {
	report := nativeValidationReport{Passed: true}
	report.check(context.Background(), "passed", func() error { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report.check(ctx, "canceled", func() error { t.Fatal("executed canceled action"); return nil })
	if report.Passed || report.Checks[0].Status != "passed" || report.Checks[1].Status != "failed" {
		t.Fatal("failure incorrectly reported as passing")
	}
}
