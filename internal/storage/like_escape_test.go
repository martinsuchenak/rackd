package storage

import (
	"context"
	"testing"

	"github.com/martinsuchenak/rackd/pkg/model"
)

// Name filters and searches match what was typed: % and _ are literal, not
// LIKE wildcards, on every backend.
func TestLikeFiltersMatchWildcardsLiterally(t *testing.T) {
	s := newTestStorage(t)
	ctx := context.Background()

	for i, name := range []string{"lab_a", "labxa", "100%", "1000", "ex!t"} {
		n := &model.Network{Name: name, Subnet: []string{"10.1.0.0/24", "10.2.0.0/24", "10.3.0.0/24", "10.4.0.0/24", "10.5.0.0/24"}[i]}
		if err := s.CreateNetwork(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	for filter, want := range map[string][]string{
		"lab_":  {"lab_a"},
		"100%":  {"100%"},
		"%":     {"100%"},
		"_":     {"lab_a"},
		"ex!t":  {"ex!t"},
		"LAB_A": {"lab_a"},
	} {
		got, err := s.ListNetworks(ctx, &model.NetworkFilter{Name: filter})
		if err != nil {
			t.Fatalf("%q: %v", filter, err)
		}
		var names []string
		for _, n := range got {
			names = append(names, n.Name)
		}
		if len(names) != len(want) || (len(want) > 0 && names[0] != want[0]) {
			t.Errorf("networks named like %q = %v, want %v", filter, names, want)
		}
	}

	for _, d := range []*model.Device{{Name: "one", Tags: []string{"rack_1"}}, {Name: "two", Tags: []string{"rackx1"}}} {
		if err := s.CreateDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.SearchDevices(ctx, "rack_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "one" {
		t.Errorf("search for tag rack_1 found %d devices, want only %q", len(got), "one")
	}
}

// Conflicts for a device are those listing exactly its ID: not every
// conflict for "%", nor those of a device whose ID contains it.
func TestConflictsByDeviceMatchTheExactID(t *testing.T) {
	s := newTestStorage(t)
	ctx := context.Background()
	for i, ids := range [][]string{{"dev-1", "dev-2"}, {"dev-10", "dev-3"}} {
		c := &model.Conflict{Type: model.ConflictTypeDuplicateIP, Status: model.ConflictStatusActive, IPAddress: []string{"10.0.0.1", "10.0.0.2"}[i], DeviceIDs: ids, DeviceNames: ids}
		if err := s.CreateConflict(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]int{"dev-1": 1, "dev-10": 1, "%": 0, "dev-_": 0, "dev": 0} {
		got, err := s.GetConflictsByDeviceID(ctx, id)
		if err != nil {
			t.Fatalf("%q: %v", id, err)
		}
		if len(got) != want {
			t.Errorf("conflicts for device %q = %d, want %d", id, len(got), want)
		}
	}
}
