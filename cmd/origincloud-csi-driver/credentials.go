package main

import (
	"context"
	"fmt"
	"os"

	"go.origincloud.eu/sdk/core"
)

// The sources the controller takes its credential from.
const (
	// credentialsMetadata authenticates as the service account of the
	// instance the controller runs on, through the instance's metadata
	// service.
	credentialsMetadata = "metadata"
	// credentialsFederatedTokenFile exchanges a Kubernetes service-account
	// token, projected into a file, for a workload service account's access
	// tokens: for a controller that runs outside the cluster, with no
	// instance and no metadata service.
	credentialsFederatedTokenFile = "federated-token-file"
)

// clientConfig is what the controller builds its API client from.
type clientConfig struct {
	// source is credentialsMetadata or credentialsFederatedTokenFile.
	source string
	// tokenFile is the file holding the service-account token; only for
	// credentialsFederatedTokenFile.
	tokenFile string
	// project and region are the controller's project and region.
	project, region string
	// stsEndpoint and apiEndpoint replace the security token service and
	// the API's hosts, for a test.
	stsEndpoint, apiEndpoint string
}

// validate says what is wrong with the configuration, or returns nil.
func (c clientConfig) validate() error {
	switch c.source {
	case credentialsMetadata:
		return nil
	case credentialsFederatedTokenFile:
		if c.tokenFile == "" {
			return fmt.Errorf("--credentials=%s needs --federated-token-file (or $ORIGINCLOUD_OIDC_TOKEN_FILE)", credentialsFederatedTokenFile)
		}
		// Without an instance there is nothing to take the project or the
		// region from: say so at start-up, not at the first call.
		if c.project == "" {
			return fmt.Errorf("--credentials=%s needs --project (or $ORIGINCLOUD_PROJECT)", credentialsFederatedTokenFile)
		}
		if c.region == "" {
			return fmt.Errorf("--credentials=%s needs --region (or $ORIGINCLOUD_REGION)", credentialsFederatedTokenFile)
		}
		return nil
	default:
		return fmt.Errorf("--credentials must be %s or %s, got %q", credentialsMetadata, credentialsFederatedTokenFile, c.source)
	}
}

// credentials returns the configured source's credentials. Neither falls
// back to another source, or reads any credential from the environment
// beyond the one named.
func (c clientConfig) credentials() (core.Credentials, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	switch c.source {
	case credentialsFederatedTokenFile:
		credentials := core.FederatedFromFile(c.tokenFile)
		credentials.Endpoint = c.stsEndpoint
		return credentials, nil
	default:
		credentials := core.InstanceMetadata()
		if endpoint := os.Getenv("ORIGINCLOUD_METADATA_ENDPOINT"); endpoint != "" {
			credentials.Endpoint = endpoint
		}
		return credentials, nil
	}
}

// newClient returns the API client the controller calls Origin Cloud with.
// It takes the credentials of the configured source and no others: no
// static key, token or file is read, whatever the environment holds, and no
// service account is impersonated.
func newClient(ctx context.Context, cfg clientConfig) (*core.Client, error) {
	credentials, err := cfg.credentials()
	if err != nil {
		return nil, err
	}
	opts := []core.Option{
		core.WithCredentials(credentials),
		core.WithImpersonateServiceAccount(""),
		core.WithUserAgent("origincloud-csi-driver/" + version),
	}
	if cfg.region != "" {
		opts = append(opts, core.WithRegion(cfg.region))
	}
	if cfg.apiEndpoint != "" {
		opts = append(opts, core.WithEndpoint(cfg.apiEndpoint))
	}
	return core.NewClient(ctx, opts...)
}

// refuseControllerFlags returns an error naming the flags of the controller
// that the node plugin was given: it keeps no Origin credential.
func refuseControllerFlags(set map[string]bool) error {
	for _, name := range []string{"credentials", "federated-token-file"} {
		if set[name] {
			return fmt.Errorf("--%s is a controller flag: the node plugin keeps no Origin credential", name)
		}
	}
	return nil
}
