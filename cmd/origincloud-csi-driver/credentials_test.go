package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/origincloudhq/csi-driver-origincloud/internal/cloud"
	pvsv1beta1 "go.origincloud.eu/sdk/pvs/v1beta1"
)

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     clientConfig
		wantErr string
	}{
		{"metadata needs nothing else", clientConfig{source: credentialsMetadata}, ""},
		{"federated", clientConfig{source: credentialsFederatedTokenFile, tokenFile: "/t", project: "p", region: "r"}, ""},
		{"federated without a project", clientConfig{source: credentialsFederatedTokenFile, tokenFile: "/t", region: "r"}, "--project"},
		{"federated without a region", clientConfig{source: credentialsFederatedTokenFile, tokenFile: "/t", project: "p"}, "--region"},
		{"federated without a file", clientConfig{source: credentialsFederatedTokenFile, project: "p", region: "r"}, "--federated-token-file"},
		{"unknown source", clientConfig{source: "static-key"}, "--credentials must be"},
		{"empty source", clientConfig{}, "--credentials must be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.validate()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("validate() = %v, want nil", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("validate() = %v, want an error naming %q", err, tc.wantErr)
			}
		})
	}
}

func TestNodeRefusesControllerFlags(t *testing.T) {
	if err := refuseControllerFlags(map[string]bool{"mode": true, "endpoint": true}); err != nil {
		t.Fatalf("refuseControllerFlags without them = %v", err)
	}
	for _, name := range []string{"credentials", "federated-token-file"} {
		err := refuseControllerFlags(map[string]bool{name: true})
		if err == nil || !strings.Contains(err.Error(), "--"+name) {
			t.Errorf("refuseControllerFlags(--%s) = %v, want an error naming it", name, err)
		}
	}
}

// With a token file, the controller exchanges the file's token at the
// security token service and calls the API with the result. It makes no call
// to the metadata service, whatever the environment says, and impersonates
// no account.
func TestFederatedTokenFileMakesNoMetadataCall(t *testing.T) {
	var metadataCalls atomic.Int32
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metadataCalls.Add(1)
		http.Error(w, "no metadata service here", http.StatusInternalServerError)
	}))
	defer metadata.Close()

	var exchanges atomic.Int32
	var subject atomic.Value
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		subject.Store(r.PostForm.Get("subject_token"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access-1","expires_in":3600}`))
	}))
	defer sts.Close()

	var authorization atomic.Value
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":404,"status":"NOT_FOUND","message":"no such volume"}}`))
	}))
	defer api.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("k8s-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Everything else the environment could offer.
	t.Setenv("ORIGINCLOUD_METADATA_ENDPOINT", metadata.URL)
	t.Setenv("ORIGINCLOUD_IMPERSONATE_SERVICE_ACCOUNT", "//iam.origincloudapis.eu/organizations/o/serviceAccounts/other")
	t.Setenv("ORIGINCLOUD_OIDC_TOKEN_FILE", filepath.Join(t.TempDir(), "other-token"))

	client, err := newClient(context.Background(), clientConfig{
		source:      credentialsFederatedTokenFile,
		tokenFile:   tokenFile,
		project:     "my-project",
		region:      "eu-central1",
		stsEndpoint: sts.URL,
		apiEndpoint: api.URL,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = cloud.New(client).Volumes.GetVolume(context.Background(), &pvsv1beta1.GetVolumeRequest{
		Name: "projects/my-project/zones/eu-central1-az1/volumes/vol-1",
	})
	if err == nil {
		t.Fatal("GetVolume succeeded against a server that answers 404")
	}

	if got := metadataCalls.Load(); got != 0 {
		t.Errorf("the metadata service got %d calls, want none", got)
	}
	if got := exchanges.Load(); got != 1 {
		t.Errorf("the security token service got %d exchanges, want 1 (no impersonation)", got)
	}
	if got := subject.Load(); got != "k8s-token" {
		t.Errorf("the exchanged token = %v, want the token file's", got)
	}
	if got := authorization.Load(); got != "Bearer access-1" {
		t.Errorf("the API got Authorization %v, want the exchanged token", got)
	}
}

// A missing token file is an error of the first call, not a fallback to the
// metadata service.
func TestFederatedTokenFileMissingDoesNotFallBack(t *testing.T) {
	var metadataCalls atomic.Int32
	metadata := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		metadataCalls.Add(1)
	}))
	defer metadata.Close()
	t.Setenv("ORIGINCLOUD_METADATA_ENDPOINT", metadata.URL)

	api := httptest.NewServer(http.NotFoundHandler())
	defer api.Close()

	client, err := newClient(context.Background(), clientConfig{
		source:      credentialsFederatedTokenFile,
		tokenFile:   filepath.Join(t.TempDir(), "absent"),
		project:     "p",
		region:      "eu-central1",
		apiEndpoint: api.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cloud.New(client).Volumes.GetVolume(context.Background(), &pvsv1beta1.GetVolumeRequest{
		Name: "projects/p/zones/eu-central1-az1/volumes/v",
	}); err == nil || !strings.Contains(err.Error(), "OIDC token file") {
		t.Fatalf("GetVolume = %v, want an error about the token file", err)
	}
	if got := metadataCalls.Load(); got != 0 {
		t.Errorf("the metadata service got %d calls, want none", got)
	}
}
