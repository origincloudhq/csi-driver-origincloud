package driver

import (
	"context"
	"strings"
	"testing"

	"github.com/origincloudhq/csi-driver-origincloud/internal/cloud/fake"
)

// withClusterName returns a driver for the same cloud as d, with the
// cluster name.
func withClusterName(t *testing.T, d *Driver, clusterName string) *Driver {
	t.Helper()
	cfg := d.cfg
	cfg.ClusterName = clusterName
	named, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return named
}

func wantClusterTag(t *testing.T, kind string, tags map[string]string, want string) {
	t.Helper()
	if got, ok := tags[tagCluster]; got != want || ok != (want != "") {
		t.Fatalf("the %s's cluster tag is %q (present: %t), want %q", kind, got, ok, want)
	}
}

func TestCreateTagsWithTheClusterName(t *testing.T) {
	for _, clusterName := range []string{"", "prod-1"} {
		t.Run("cluster name "+clusterName, func(t *testing.T) {
			d, f := newDriver(t)
			d = withClusterName(t, d, clusterName)
			volume := mustCreate(t, d, "pvc-1")
			wantClusterTag(t, "volume", f.Volume(volume).GetTags(), clusterName)
			snapshot := mustSnapshot(t, d, "snap-1", volume).SnapshotId
			wantClusterTag(t, "snapshot", f.Snapshot(snapshot).GetTags(), clusterName)
			restored, err := d.CreateVolume(context.Background(), restoreReq("pvc-2", snapshot))
			if err != nil {
				t.Fatal(err)
			}
			wantClusterTag(t, "restored volume", f.Volume(restored.Volume.VolumeId).GetTags(), clusterName)
		})
	}
}

// A repeated create finds what exists and leaves its tags as they are,
// whatever cluster name the controller has by then.
func TestCreateNeverRetags(t *testing.T) {
	for _, tc := range []struct{ before, after string }{
		{"", "prod-1"},
		{"prod-1", "prod-2"},
		{"prod-1", ""},
	} {
		t.Run(tc.before+" to "+tc.after, func(t *testing.T) {
			d, f := newDriver(t)
			before := withClusterName(t, d, tc.before)
			volume := mustCreate(t, before, "pvc-1")
			snapshot := mustSnapshot(t, before, "snap-1", volume).SnapshotId

			after := withClusterName(t, d, tc.after)
			if again := mustCreate(t, after, "pvc-1"); again != volume {
				t.Fatalf("a retry created a second volume: %s", again)
			}
			if again := mustSnapshot(t, after, "snap-1", volume).SnapshotId; again != snapshot {
				t.Fatalf("a retry took a second snapshot: %s", again)
			}
			wantClusterTag(t, "volume", f.Volume(volume).GetTags(), tc.before)
			wantClusterTag(t, "snapshot", f.Snapshot(snapshot).GetTags(), tc.before)
		})
	}
}

func TestNewChecksTheClusterName(t *testing.T) {
	for name, valid := range map[string]bool{
		"":                       true,
		"c":                      true,
		"my cluster":             true,
		strings.Repeat("ü", 256): true,
		strings.Repeat("a", 257): false,
		" prod":                  false,
		"prod ":                  false,
		"pr\nod":                 false,
		"pr\x7fod":               false,
	} {
		_, err := New(Config{Cloud: fake.New().Cloud(), Project: "p1", ClusterName: name})
		if (err == nil) != valid {
			t.Errorf("cluster name %q: %v, want valid: %t", name, err, valid)
		}
	}
}
