// Command origincloud-csi-driver is the Origin CSI driver,
// pvs.csi.origincloud.eu. One binary serves both plugins: --mode=controller
// runs the controller plugin (one replica per cluster, beside the CSI
// sidecars), --mode=node the node plugin on every node.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/origincloudhq/csi-driver-origincloud/internal/cloud"
	"github.com/origincloudhq/csi-driver-origincloud/internal/device"
	"github.com/origincloudhq/csi-driver-origincloud/internal/driver"
	"github.com/origincloudhq/csi-driver-origincloud/internal/metadata"
	"github.com/origincloudhq/csi-driver-origincloud/internal/mount"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("origincloud-csi-driver", "error", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		mode        = flag.String("mode", "", "the plugin to run: controller or node")
		endpoint    = flag.String("endpoint", "unix:///csi/csi.sock", "where to serve CSI: unix:///path or tcp://host:port")
		project     = flag.String("project", os.Getenv("ORIGINCLOUD_PROJECT"), "controller: the project to create volumes in (default $ORIGINCLOUD_PROJECT)")
		region      = flag.String("region", os.Getenv("ORIGINCLOUD_REGION"), "controller: the region whose API to call (default $ORIGINCLOUD_REGION)")
		defaultZone = flag.String("default-zone", "", "controller: the zone to create a volume in when the CO names none")
		clusterName = flag.String("cluster-name", os.Getenv("ORIGINCLOUD_CLUSTER_NAME"), "controller: the cluster's name, which tags the volumes and snapshots created (default $ORIGINCLOUD_CLUSTER_NAME)")
		credentials = flag.String("credentials", credentialsMetadata, "controller: where the credential comes from: "+credentialsMetadata+" (the instance's service account) or "+credentialsFederatedTokenFile+" (a service-account token file, for a controller outside the cluster)")
		tokenFile   = flag.String("federated-token-file", os.Getenv("ORIGINCLOUD_OIDC_TOKEN_FILE"), "controller: with --credentials="+credentialsFederatedTokenFile+", the file holding the service-account token (default $ORIGINCLOUD_OIDC_TOKEN_FILE)")
		showVersion = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return nil
	}

	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var srv interface {
		Serve(context.Context, net.Listener) error
	}
	switch *mode {
	case "controller":
		client, err := newClient(ctx, clientConfig{
			source:    *credentials,
			tokenFile: *tokenFile,
			project:   *project,
			region:    *region,
		})
		if err != nil {
			return err
		}
		if srv, err = driver.New(driver.Config{
			Version:     version,
			Cloud:       cloud.New(client),
			Project:     *project,
			DefaultZone: *defaultZone,
			ClusterName: *clusterName,
		}); err != nil {
			return err
		}
	case "node":
		// The node plugin calls no API: it reads its instance from the
		// metadata service, and the controller attaches the volumes.
		if err := refuseControllerFlags(set); err != nil {
			return err
		}
		var err error
		if srv, err = driver.NewNode(driver.NodeConfig{
			Version:  version,
			Metadata: metadata.Client{Endpoint: os.Getenv("ORIGINCLOUD_METADATA_ENDPOINT")},
			Mounter:  mount.New(),
			Devices:  device.Finder{},
		}); err != nil {
			return err
		}
	default:
		return fmt.Errorf("--mode must be controller or node, got %q", *mode)
	}

	l, err := driver.Listen(*endpoint)
	if err != nil {
		return err
	}
	slog.Info("serving", "driver", driver.Name, "version", version, "mode", *mode, "endpoint", *endpoint)
	return srv.Serve(ctx, l)
}
