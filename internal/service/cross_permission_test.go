package service

import (
	"strings"
	"testing"

	"github.com/martinsuchenak/rackd/pkg/model"
)

// Resolving a duplicate-IP conflict takes the IP off other devices, so it
// needs devices:update as well as conflicts:resolve.
func TestResolvingADuplicateIPNeedsDevicePermission(t *testing.T) {
	f := newPrivilegeFixture(t)
	devices := NewDeviceService(f.store)
	keep := &model.Device{Name: "a", Addresses: []model.Address{{IP: "10.1.1.1", Type: "ipv4"}}}
	other := &model.Device{Name: "b", Addresses: []model.Address{{IP: "10.1.1.1", Type: "ipv4"}}}
	for _, d := range []*model.Device{keep, other} {
		if err := devices.Create(f.sys(), d); err != nil {
			t.Fatal(err)
		}
	}
	conflicts := NewConflictService(f.store)
	found, err := conflicts.DetectDuplicateIPs(f.sys())
	if err != nil || len(found) == 0 {
		t.Fatalf("detect: %v, %d conflicts", err, len(found))
	}
	recorded, err := f.store.GetConflictsByIP(f.sys(), "10.1.1.1")
	if err != nil || len(recorded) == 0 {
		t.Fatalf("no recorded conflict: %v", err)
	}
	resolution := &model.ConflictResolution{ConflictID: recorded[0].ID, KeepDeviceID: keep.ID}

	resolver := f.user("resolver", f.role("resolver", "conflicts:resolve"))
	wantForbidden(t, "resolve without devices:update", conflicts.Resolve(as(resolver), resolution))

	both := f.user("both", f.role("both", "conflicts:resolve", "devices:update"))
	if err := conflicts.Resolve(as(both), resolution); err != nil {
		t.Errorf("resolve with both permissions: %v", err)
	}
}

// Routes that return devices through another resource need devices:list, the
// permission for listing them directly; record lists in aggregate responses
// are emptied without it. A role holding only the parent's permission must
// not be able to walk the inventory (Strix vuln-0005, vuln-0006).
func TestDeviceRecordsNeedDevicePermissionThroughOtherResources(t *testing.T) {
	f := newPrivilegeFixture(t)
	ctx := f.sys()
	dc := &model.Datacenter{Name: "dc"}
	if err := NewDatacenterService(f.store).Create(ctx, dc); err != nil {
		t.Fatal(err)
	}
	net := &model.Network{Name: "net", Subnet: "10.9.0.0/24", DatacenterID: dc.ID}
	if err := NewNetworkService(f.store).Create(ctx, net); err != nil {
		t.Fatal(err)
	}
	pool := &model.NetworkPool{NetworkID: net.ID, Name: "pool", StartIP: "10.9.0.10", EndIP: "10.9.0.20"}
	if err := NewPoolService(f.store).Create(ctx, pool); err != nil {
		t.Fatal(err)
	}
	devices := NewDeviceService(f.store)
	addr := []model.Address{{IP: "10.9.0.10", Type: "ipv4", NetworkID: net.ID, PoolID: pool.ID}}
	a := &model.Device{Name: "a", Status: model.DeviceStatusActive, DatacenterID: dc.ID, Addresses: addr}
	b := &model.Device{Name: "b", Status: model.DeviceStatusActive, DatacenterID: dc.ID, Addresses: addr}
	for _, d := range []*model.Device{a, b} {
		if err := devices.Create(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	rels := NewRelationshipService(f.store)
	if err := rels.Add(ctx, a.ID, b.ID, model.RelationshipDependsOn, ""); err != nil {
		t.Fatal(err)
	}
	conflicts := NewConflictService(f.store)
	if _, err := conflicts.DetectDuplicateIPs(ctx); err != nil {
		t.Fatal(err)
	}

	parent := "networks:read networks:list datacenters:read relationships:read relationships:list " +
		"conflicts:read conflicts:list pools:read dashboard:read"
	without := f.user("without", f.role("without", strings.Fields(parent)...))
	with := f.user("with", f.role("with", append(strings.Fields(parent), "devices:list")...))

	_, err := NewNetworkService(f.store).GetDevices(as(without), net.ID)
	wantForbidden(t, "network devices", err)
	_, err = NewDatacenterService(f.store).GetDevices(as(without), dc.ID)
	wantForbidden(t, "datacenter devices", err)
	_, err = rels.Get(as(without), a.ID)
	wantForbidden(t, "device relationships", err)
	_, err = rels.ListAll(as(without))
	wantForbidden(t, "all relationships", err)
	_, err = rels.GetRelated(as(without), a.ID, model.RelationshipDependsOn)
	wantForbidden(t, "related devices", err)
	_, err = conflicts.GetConflictsByDevice(as(without), a.ID)
	wantForbidden(t, "device conflicts", err)

	if got, err := NewNetworkService(f.store).GetDevices(as(with), net.ID); err != nil || len(got) != 2 {
		t.Errorf("network devices with devices:list = %d, %v; want 2", len(got), err)
	}
	if got, err := rels.GetRelated(as(with), a.ID, model.RelationshipDependsOn); err != nil || len(got) != 1 {
		t.Errorf("related devices with devices:list = %d, %v; want 1", len(got), err)
	}

	// Conflicts keep their address but lose the device names without it.
	for who, wantNames := range map[string]bool{without: false, with: true} {
		list, err := conflicts.List(as(who), nil)
		if err != nil || len(list) != 1 {
			t.Fatalf("conflicts = %d, %v; want 1", len(list), err)
		}
		if list[0].IPAddress != "10.9.0.10" || (len(list[0].DeviceNames) > 0) != wantNames || (len(list[0].DeviceIDs) > 0) != wantNames {
			t.Errorf("conflict %+v; want device names shown: %v", list[0], wantNames)
		}
		one, err := conflicts.Get(as(who), list[0].ID)
		if err != nil || (len(one.DeviceNames) > 0) != wantNames {
			t.Errorf("conflict get %+v, %v; want device names shown: %v", one, err, wantNames)
		}
	}

	// The heatmap still marks the address used, without naming the device.
	for who, wantID := range map[string]bool{without: false, with: true} {
		heat, err := NewPoolService(f.store).GetHeatmap(as(who), pool.ID)
		if err != nil {
			t.Fatal(err)
		}
		used := 0
		for _, ip := range heat {
			if ip.Status == "used" {
				used++
				if (ip.DeviceID != "") != wantID {
					t.Errorf("heatmap %+v; want device id shown: %v", ip, wantID)
				}
			}
		}
		if used == 0 {
			t.Error("heatmap shows no used address")
		}
	}

	// The dashboard keeps its counts; the record lists need their own
	// permission. "without" holds networks:list, so it keeps utilization.
	dash := NewDashboardService(f.store)
	stats, err := dash.GetStats(as(without), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if stats.StaleDevices != 2 || len(stats.StaleDeviceList) != 0 || stats.TotalDevices != 2 {
		t.Errorf("dashboard without devices:list: %d stale, list %v, %d total; want counts only", stats.StaleDevices, stats.StaleDeviceList, stats.TotalDevices)
	}
	if len(stats.NetworkUtilization) == 0 {
		t.Error("dashboard dropped network utilization for a caller with networks:list")
	}
	if stats, err := dash.GetStats(as(with), 0, 0); err != nil || len(stats.StaleDeviceList) != 2 {
		t.Errorf("dashboard with devices:list: %+v, %v; want 2 stale devices listed", stats, err)
	}
	dashOnly := f.user("dash-only", f.role("dash-only", "dashboard:read"))
	if stats, err := dash.GetStats(as(dashOnly), 0, 0); err != nil || len(stats.NetworkUtilization) != 0 || stats.TotalNetworks != 1 {
		t.Errorf("dashboard-only caller: %+v, %v; want network count without the network list", stats, err)
	}
}

// An overlapping-subnet conflict names networks and subnets; without
// networks:list the caller sees only that two subnets overlap.
func TestOverlapConflictNeedsNetworkPermission(t *testing.T) {
	f := newPrivilegeFixture(t)
	nets := NewNetworkService(f.store)
	for _, subnet := range []string{"10.8.0.0/16", "10.8.1.0/24"} {
		if err := nets.Create(f.sys(), &model.Network{Name: subnet, Subnet: subnet}); err != nil {
			t.Fatal(err)
		}
	}
	conflicts := NewConflictService(f.store)
	if _, err := conflicts.DetectOverlappingSubnets(f.sys()); err != nil {
		t.Fatal(err)
	}
	only := f.user("only", f.role("only", "conflicts:list"))
	list, err := conflicts.List(as(only), nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("conflicts = %d, %v; want 1", len(list), err)
	}
	c := list[0]
	if len(c.NetworkIDs)+len(c.NetworkNames)+len(c.Subnets) != 0 || strings.Contains(c.Description, "10.8.") {
		t.Errorf("conflict %+v; want no network details", c)
	}
	both := f.user("both", f.role("both", "conflicts:list", "networks:list"))
	if list, err := conflicts.List(as(both), nil); err != nil || len(list) != 1 || len(list[0].Subnets) != 2 {
		t.Errorf("conflicts with networks:list = %+v, %v; want the subnets", list, err)
	}
}
