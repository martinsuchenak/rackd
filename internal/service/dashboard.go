package service

import (
	"context"

	"github.com/martinsuchenak/rackd/internal/storage"
	"github.com/martinsuchenak/rackd/pkg/model"
)

type DashboardService struct {
	store storage.ExtendedStorage
}

func NewDashboardService(store storage.ExtendedStorage) *DashboardService {
	return &DashboardService{store: store}
}

// GetStats retrieves aggregated dashboard statistics
func (s *DashboardService) GetStats(ctx context.Context, staleDays, recentLimit int) (*model.DashboardStats, error) {
	if err := requirePermission(ctx, s.store, "dashboard", "read"); err != nil {
		return nil, err
	}

	if staleDays <= 0 {
		staleDays = 7 // Default to 7 days
	}
	if recentLimit <= 0 {
		recentLimit = 10 // Default to 10 recent discoveries
	}

	stats, err := s.store.GetDashboardStats(ctx, staleDays, recentLimit)
	if err != nil {
		return nil, err
	}
	if err := s.redact(ctx, stats); err != nil {
		return nil, err
	}
	return stats, nil
}

// redact empties the dashboard's record lists the caller can't list directly,
// keeping the counts: dashboard:read is for the aggregate view, and a role
// holding only it must not read stale devices, networks or discovered hosts.
func (s *DashboardService) redact(ctx context.Context, stats *model.DashboardStats) error {
	for _, part := range []struct {
		resource string
		clear    func()
	}{
		{"devices", func() { stats.StaleDeviceList = []model.StaleDevice{} }},
		{"networks", func() { stats.NetworkUtilization = []model.NetworkUtilizationSummary{} }},
		{"discovery", func() { stats.RecentDiscoveries = []model.RecentDiscovery{} }},
	} {
		ok, err := callerHolds(ctx, s.store, part.resource, "list")
		if err != nil {
			return err
		}
		if !ok {
			part.clear()
		}
	}
	return nil
}

// GetUtilizationTrend retrieves utilization trend data for charts
func (s *DashboardService) GetUtilizationTrend(ctx context.Context, resourceType model.SnapshotType, resourceID string, days int) ([]model.UtilizationTrendPoint, error) {
	if err := requirePermission(ctx, s.store, "dashboard", "read"); err != nil {
		return nil, err
	}

	if days <= 0 {
		days = 30 // Default to 30 days
	}

	return s.store.GetUtilizationTrend(ctx, resourceType, resourceID, days)
}
