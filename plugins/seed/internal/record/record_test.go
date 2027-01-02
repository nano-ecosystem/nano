package record

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"github.com/nano-ecosystem/nano/cluster"
)

func TestVersionAndSnapshot(t *testing.T) {
	v := cluster.SeedVersion{Cluster: "Á/arena ", Owner: "A", Boot: "boot", Epoch: 2, Renewal: 1, Revision: 1}
	r := cluster.SeedRecord{Version: v, Snapshot: bytes.Repeat([]byte{0, 1, 255, 0}, 128<<10)}
	raw, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(v.Cluster, raw)
	if err != nil || got.Version != v || !bytes.Equal(got.Snapshot, r.Snapshot) {
		t.Fatalf("round trip: %v", err)
	}
	if _, err := Decode("á/arena ", raw); err == nil {
		t.Fatal("wrong cluster")
	}
	if _, err := Decode(v.Cluster, append(raw, ' ')); err == nil {
		t.Fatal("noncanonical record")
	}
	if _, err := Decode(v.Cluster, nil); err == nil {
		t.Fatal("empty record")
	}
	for _, bad := range []func(*cluster.SeedRecord){
		func(r *cluster.SeedRecord) { r.Cluster = "" },
		func(r *cluster.SeedRecord) { r.Cluster = strings.Repeat("a", 256) },
		func(r *cluster.SeedRecord) { r.Cluster = "\xff" },
		func(r *cluster.SeedRecord) { r.Epoch = 0 },
		func(r *cluster.SeedRecord) { r.Renewal = math.MaxUint64 },
		func(r *cluster.SeedRecord) { r.Revision = math.MaxUint64 },
		func(r *cluster.SeedRecord) { r.Boot = "" },
		func(r *cluster.SeedRecord) { r.Owner = "" },
		func(r *cluster.SeedRecord) { r.Snapshot = make([]byte, 512<<10+1) },
	} {
		next := r
		bad(&next)
		if _, err := Encode(next); err == nil {
			t.Fatal("accepted bad record")
		}
	}
}

func TestTransitions(t *testing.T) {
	init := cluster.SeedVersion{Cluster: "a"}
	v := cluster.SeedVersion{Cluster: "a", Owner: "A", Boot: "boot", Epoch: 1, Renewal: 1}
	renew, change, release, takeover := v, v, v, v
	renew.Renewal++
	change.Revision++
	release.Owner, release.Boot, release.Renewal = "", "", 0
	takeover.Epoch, takeover.Boot = 2, "other"
	for _, pair := range [][2]cluster.SeedVersion{{init, v}, {v, renew}, {v, change}, {v, release}, {v, takeover}, {release, takeover}} {
		if !Transition(pair[0], pair[1]) {
			t.Fatal("rejected valid transition")
		}
	}
	cross := takeover
	cross.Cluster = "b"
	for _, pair := range [][2]cluster.SeedVersion{{v, v}, {v, cross}, {release, v}, {v, init}, {renew, v}, {change, renew}, {init, change}, {takeover, v}} {
		if Transition(pair[0], pair[1]) {
			t.Fatal("accepted invalid transition")
		}
	}
}
