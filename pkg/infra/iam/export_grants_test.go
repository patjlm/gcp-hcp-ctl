package iam

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-logr/logr"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/iam/plan"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"

	cloudresourcemanager "google.golang.org/api/cloudresourcemanager/v1"
)

// TestExportRefusesWhenGrantsMissing is a regression test for the case where
// every planned resource exists with matching content but the project IAM
// policy carries none of the planned bindings. Export must refuse and name
// the missing grants instead of emitting a receipt cluster create would
// accept.
func TestExportRefusesWhenGrantsMissing(t *testing.T) {
	server, ref := previewCatalog(t, false)
	rendered, err := plan.Build(previewFixture(t).Spec, plan.Input{
		ProjectID:            "test-project",
		ProjectNumber:        "123456789",
		InfraID:              "abc",
		WorkerServiceAccount: "123456789-compute@developer.gserviceaccount.com",
		OIDCIssuerURL:        "https://oidc.example.com/abc",
		SourceReference:      ref,
	})
	if err != nil {
		t.Fatal(err)
	}
	cloud := inSyncCloud(t, rendered)
	// Drop all project-scoped grants; everything else remains converged.
	cloud.projectPolicy = &cloudresourcemanager.Policy{}

	client, err := platformapi.NewClientForTest(server.URL, "test-project")
	if err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	opts := ExportOptions{
		ProjectID:     "test-project",
		InfraID:       "abc",
		Version:       "5.0.2",
		ChannelGroup:  "stable",
		OIDCIssuerURL: "https://oidc.example.com/abc",
		OutputFile:    receipt,
	}
	logger := logr.FromSlogHandler(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	_, err = Export(t.Context(), cloud, fakeServiceChecker{}, client.Versions(), client.WIFConfigTemplates(), opts, logger)
	if err == nil {
		t.Fatal("export must refuse when grants are missing")
	}
	var refusal *ExportRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("want ExportRefusal, got %T: %v", err, err)
	}
	found := false
	for _, finding := range refusal.Findings {
		if strings.Contains(finding, "grant drift") {
			found = true
		}
	}
	if !found {
		t.Fatalf("refusal did not name grant drift: %v", refusal.Findings)
	}
	if _, err := os.Stat(receipt); err == nil {
		t.Fatal("receipt must not be written when export refuses")
	}
}
