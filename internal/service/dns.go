package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/martinsuchenak/rackd/internal/credentials"
	"github.com/martinsuchenak/rackd/internal/dns"
	"github.com/martinsuchenak/rackd/internal/log"
	"github.com/martinsuchenak/rackd/internal/storage"
	wh "github.com/martinsuchenak/rackd/internal/webhook"
	"github.com/martinsuchenak/rackd/pkg/model"
)

// unsupportedProviderMessage is returned for provider types without a working integration.
const unsupportedProviderMessage = "Type must be technitium; PowerDNS and BIND support is planned"

var (
	// ErrDNSProviderInUse is returned when trying to delete a provider that has zones
	ErrDNSProviderInUse = fmt.Errorf("dns provider is in use")
	// ErrDNSZoneInUse is returned when trying to delete a zone that has records
	ErrDNSZoneInUse = fmt.Errorf("dns zone is in use")
	// ErrDNSProviderNotFound is returned when a provider is not found
	ErrDNSProviderNotFound = fmt.Errorf("dns provider %w", ErrNotFound)
	// ErrDNSZoneNotFound is returned when a zone is not found
	ErrDNSZoneNotFound = fmt.Errorf("dns zone %w", ErrNotFound)
	// ErrDNSProviderTestFailed wraps upstream connectivity failures so the
	// API layer can distinguish "provider unreachable/refused/blocked" from
	// internal server errors and surface the cause to the operator.
	ErrDNSProviderTestFailed = fmt.Errorf("dns provider test failed")
	// ErrDNSProviderFailed wraps any other failed call to a provider, such
	// as listing a zone's records for an import.
	ErrDNSProviderFailed = fmt.Errorf("dns provider request failed")
	// ErrDNSRecordNotFound is returned when a record is not found
	ErrDNSRecordNotFound = fmt.Errorf("dns record %w", ErrNotFound)
)

// DNSService handles DNS provider, zone, and record operations
type DNSService struct {
	store         storage.ExtendedStorage
	encryptor     *credentials.Encryptor
	providerCache map[string]dns.Provider
	mu            sync.RWMutex
	devices       *DeviceService
}

func (s *DNSService) setDeviceService(ds *DeviceService) {
	s.devices = ds
}

// NewDNSService creates a new DNS service instance
func NewDNSService(store storage.ExtendedStorage, encryptor *credentials.Encryptor) *DNSService {
	return &DNSService{
		store:         store,
		encryptor:     encryptor,
		providerCache: make(map[string]dns.Provider),
	}
}

// Provider CRUD Operations

// validateDNSProviderEndpoint ensures a provider endpoint is a well-formed
// http(s) URL pointing at a reachable, non-private host. The server issues
// authenticated API requests (carrying the stored provider token) to this
// endpoint, so unchecked values are an SSRF surface.
func validateDNSProviderEndpoint(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ValidationErrors{{Field: "endpoint", Message: "Invalid endpoint URL"}}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ValidationErrors{{Field: "endpoint", Message: "Endpoint must use http or https scheme"}}
	}
	if u.Host == "" {
		return ValidationErrors{{Field: "endpoint", Message: "Endpoint must include a host"}}
	}
	if u.User != nil {
		return ValidationErrors{{Field: "endpoint", Message: "Endpoint must not contain userinfo"}}
	}
	if len(rawURL) > 2048 {
		return ValidationErrors{{Field: "endpoint", Message: "Endpoint too long (max 2048 characters)"}}
	}
	// Reject loopback, link-local (cloud metadata), unspecified, multicast
	// and — unless private targets are explicitly allowed by configuration —
	// RFC1918/CGNAT/ULA destinations. Hostnames are resolved so names that
	// point at internal infrastructure are rejected too.
	if err := wh.ValidateOutboundHost(u.Hostname()); err != nil {
		return ValidationErrors{{Field: "endpoint", Message: "Loopback, link-local, multicast and private network addresses are not allowed (an administrator can allow private ones with SSRF_ALLOWED_TARGETS)"}}
	}
	return nil
}

// CreateProvider creates a new DNS provider configuration
func (s *DNSService) CreateProvider(ctx context.Context, req *model.CreateDNSProviderRequest) (*model.DNSProviderConfig, error) {
	if err := requirePermission(ctx, s.store, "dns-provider", "create"); err != nil {
		return nil, err
	}

	// Validate required fields
	if req.Name == "" {
		return nil, ValidationErrors{{Field: "name", Message: "Name is required"}}
	}
	if req.Type == "" || !req.Type.IsSupported() {
		return nil, ValidationErrors{{Field: "type", Message: unsupportedProviderMessage}}
	}
	if req.Endpoint == "" {
		return nil, ValidationErrors{{Field: "endpoint", Message: "Endpoint is required"}}
	}
	if err := validateDNSProviderEndpoint(req.Endpoint); err != nil {
		return nil, err
	}
	if req.Token == "" {
		return nil, ValidationErrors{{Field: "token", Message: "Token is required"}}
	}

	// Check if provider with same name already exists
	if _, err := s.store.GetDNSProviderByName(ctx, req.Name); err == nil {
		return nil, ErrAlreadyExists
	}

	// Encrypt the token
	encryptedToken, err := s.encryptor.Encrypt(req.Token)
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt token: %w", err)
	}

	provider := &model.DNSProviderConfig{
		Name:        req.Name,
		Type:        req.Type,
		Endpoint:    req.Endpoint,
		Token:       encryptedToken,
		Description: req.Description,
	}

	if err := s.store.CreateDNSProvider(ctx, provider); err != nil {
		return nil, err
	}

	// Don't return the token in the response
	provider.Token = ""
	return provider, nil
}

// GetProvider returns a DNS provider by ID (without token)
func (s *DNSService) GetProvider(ctx context.Context, id string) (*model.DNSProviderConfig, error) {
	if err := requirePermission(ctx, s.store, "dns-provider", "read"); err != nil {
		return nil, err
	}

	provider, err := s.store.GetDNSProvider(ctx, id)
	if err != nil {
		if err == storage.ErrDNSProviderNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	// Don't expose the token
	provider.Token = ""
	return provider, nil
}

// ListProviders returns all DNS providers with optional filtering
func (s *DNSService) ListProviders(ctx context.Context, filter *model.DNSProviderFilter) ([]model.DNSProviderConfig, error) {
	if err := requirePermission(ctx, s.store, "dns-provider", "list"); err != nil {
		return nil, err
	}

	providers, err := s.store.ListDNSProviders(ctx, filter)
	if err != nil {
		return nil, err
	}

	// Clear tokens from response
	for i := range providers {
		providers[i].Token = ""
	}

	return providers, nil
}

// UpdateProvider updates an existing DNS provider
func (s *DNSService) UpdateProvider(ctx context.Context, id string, req *model.UpdateDNSProviderRequest) (*model.DNSProviderConfig, error) {
	if err := requirePermission(ctx, s.store, "dns-provider", "update"); err != nil {
		return nil, err
	}

	provider, err := s.store.GetDNSProvider(ctx, id)
	if err != nil {
		if err == storage.ErrDNSProviderNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	// Apply updates
	if req.Name != nil {
		if *req.Name == "" {
			return nil, ValidationErrors{{Field: "name", Message: "Name cannot be empty"}}
		}
		// Check if new name conflicts with existing provider
		if existing, err := s.store.GetDNSProviderByName(ctx, *req.Name); err == nil && existing.ID != id {
			return nil, ErrAlreadyExists
		}
		provider.Name = *req.Name
	}
	if req.Type != nil && *req.Type != provider.Type {
		// Only a change of type is validated, so providers stored with a type
		// that is no longer accepted can still be renamed or re-keyed.
		if !req.Type.IsSupported() {
			return nil, ValidationErrors{{Field: "type", Message: unsupportedProviderMessage}}
		}
		provider.Type = *req.Type
	}
	if req.Endpoint != nil {
		if *req.Endpoint == "" {
			return nil, ValidationErrors{{Field: "endpoint", Message: "Endpoint cannot be empty"}}
		}
		// The stored token is write-only. Sending it to a new endpoint would
		// let anyone who can edit providers collect it at a host they run.
		if *req.Endpoint != provider.Endpoint && (req.Token == nil || *req.Token == "") {
			return nil, ValidationErrors{{Field: "token", Message: "Enter the token again when changing the endpoint"}}
		}
		if err := validateDNSProviderEndpoint(*req.Endpoint); err != nil {
			return nil, err
		}
		provider.Endpoint = *req.Endpoint
		// Invalidate cached provider since endpoint changed
		s.mu.Lock()
		delete(s.providerCache, id)
		s.mu.Unlock()
	}
	if req.Token != nil {
		if *req.Token == "" {
			return nil, ValidationErrors{{Field: "token", Message: "Token cannot be empty"}}
		}
		encryptedToken, err := s.encryptor.Encrypt(*req.Token)
		if err != nil {
			return nil, fmt.Errorf("failed to encrypt token: %w", err)
		}
		provider.Token = encryptedToken
		// Invalidate cached provider since token changed
		s.mu.Lock()
		delete(s.providerCache, id)
		s.mu.Unlock()
	}
	if req.Description != nil {
		provider.Description = *req.Description
	}

	if err := s.store.UpdateDNSProvider(ctx, provider); err != nil {
		return nil, err
	}

	// Don't return the token
	provider.Token = ""
	return provider, nil
}

// DeleteProvider deletes a DNS provider
func (s *DNSService) DeleteProvider(ctx context.Context, id string) error {
	if err := requirePermission(ctx, s.store, "dns-provider", "delete"); err != nil {
		return err
	}

	// Check if provider has any zones
	zones, err := s.store.GetDNSZonesByProvider(ctx, id)
	if err != nil {
		return err
	}
	if len(zones) > 0 {
		return ErrDNSProviderInUse
	}

	if err := s.store.DeleteDNSProvider(ctx, id); err != nil {
		if err == storage.ErrDNSProviderNotFound {
			return ErrNotFound
		}
		return err
	}

	// Remove from cache
	s.mu.Lock()
	delete(s.providerCache, id)
	s.mu.Unlock()

	return nil
}

// TestProvider tests the connectivity to a DNS provider
func (s *DNSService) TestProvider(ctx context.Context, id string) error {
	if err := requirePermission(ctx, s.store, "dns-provider", "test"); err != nil {
		return err
	}

	provider, err := s.getProvider(ctx, id)
	if err != nil {
		return err
	}

	if err := provider.HealthCheck(ctx); err != nil {
		// The cause never quotes what the endpoint answered (the client
		// logs that instead), but it still names the status, the address
		// and why a connection failed, so only someone who can set the
		// endpoint sees it. Either way the handler answers 502 rather than
		// a generic 500.
		log.Warn("DNS provider test failed", "provider_id", id, "error", err)
		if requirePermission(ctx, s.store, "dns-provider", "update") != nil {
			return fmt.Errorf("%w: the provider didn't answer as expected (someone who can edit it can see why)", ErrDNSProviderTestFailed)
		}
		return fmt.Errorf("%w: %w", ErrDNSProviderTestFailed, err)
	}
	return nil
}

// Zone CRUD Operations

// CreateZone creates a new DNS zone
func (s *DNSService) CreateZone(ctx context.Context, req *model.CreateDNSZoneRequest) (*model.DNSZone, error) {
	if err := requirePermission(ctx, s.store, "dns-zone", "create"); err != nil {
		return nil, err
	}

	// Validate required fields
	if req.Name == "" {
		return nil, ValidationErrors{{Field: "name", Message: "Name is required"}}
	}
	if req.ProviderID == "" {
		return nil, ValidationErrors{{Field: "provider_id", Message: "Provider ID is required"}}
	}

	// Validate provider exists
	if _, err := s.store.GetDNSProvider(ctx, req.ProviderID); err != nil {
		if err == storage.ErrDNSProviderNotFound {
			return nil, ValidationErrors{{Field: "provider_id", Message: "Provider not found"}}
		}
		return nil, err
	}

	// Check if zone with same name already exists
	if _, err := s.store.GetDNSZoneByName(ctx, req.Name); err == nil {
		return nil, ErrAlreadyExists
	}

	// Validate network if provided
	if req.NetworkID != nil && *req.NetworkID != "" {
		if _, err := s.store.GetNetwork(ctx, *req.NetworkID); err != nil {
			return nil, ValidationErrors{{Field: "network_id", Message: "Network not found"}}
		}
	}

	// Set default TTL
	if req.TTL <= 0 {
		req.TTL = 3600
	}

	zone := &model.DNSZone{
		Name:           req.Name,
		ProviderID:     req.ProviderID,
		NetworkID:      req.NetworkID,
		AutoSync:       req.AutoSync,
		CreatePTR:      req.CreatePTR,
		PTRZone:        req.PTRZone,
		TTL:            req.TTL,
		Description:    req.Description,
		LastSyncStatus: model.SyncStatusSuccess,
	}

	if err := s.store.CreateDNSZone(ctx, zone); err != nil {
		return nil, err
	}

	return zone, nil
}

// GetZone returns a DNS zone by ID
func (s *DNSService) GetZone(ctx context.Context, id string) (*model.DNSZone, error) {
	if err := requirePermission(ctx, s.store, "dns-zone", "read"); err != nil {
		return nil, err
	}

	zone, err := s.store.GetDNSZone(ctx, id)
	if err != nil {
		if err == storage.ErrDNSZoneNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	return zone, nil
}

// ListZones returns all DNS zones with optional filtering
func (s *DNSService) ListZones(ctx context.Context, filter *model.DNSZoneFilter) ([]model.DNSZone, error) {
	if err := requirePermission(ctx, s.store, "dns-zone", "list"); err != nil {
		return nil, err
	}

	return s.store.ListDNSZones(ctx, filter)
}

// UpdateZone updates an existing DNS zone
func (s *DNSService) UpdateZone(ctx context.Context, id string, req *model.UpdateDNSZoneRequest) (*model.DNSZone, error) {
	if err := requirePermission(ctx, s.store, "dns-zone", "update"); err != nil {
		return nil, err
	}

	zone, err := s.store.GetDNSZone(ctx, id)
	if err != nil {
		if err == storage.ErrDNSZoneNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	// Apply updates
	if req.Name != nil {
		if *req.Name == "" {
			return nil, ValidationErrors{{Field: "name", Message: "Name cannot be empty"}}
		}
		// Check if new name conflicts with existing zone
		if existing, err := s.store.GetDNSZoneByName(ctx, *req.Name); err == nil && existing.ID != id {
			return nil, ErrAlreadyExists
		}
		zone.Name = *req.Name
	}
	if req.NetworkID != nil {
		if *req.NetworkID != "" {
			if _, err := s.store.GetNetwork(ctx, *req.NetworkID); err != nil {
				return nil, ValidationErrors{{Field: "network_id", Message: "Network not found"}}
			}
		}
		zone.NetworkID = req.NetworkID
	}
	if req.AutoSync != nil {
		zone.AutoSync = *req.AutoSync
	}
	if req.CreatePTR != nil {
		zone.CreatePTR = *req.CreatePTR
	}
	if req.PTRZone != nil {
		zone.PTRZone = req.PTRZone
	}
	if req.TTL != nil {
		if *req.TTL <= 0 {
			return nil, ValidationErrors{{Field: "ttl", Message: "TTL must be positive"}}
		}
		zone.TTL = *req.TTL
	}
	if req.Description != nil {
		zone.Description = *req.Description
	}

	if err := s.store.UpdateDNSZone(ctx, zone); err != nil {
		return nil, err
	}

	return zone, nil
}

// DeleteZone deletes a DNS zone and all its records
func (s *DNSService) DeleteZone(ctx context.Context, id string) error {
	if err := requirePermission(ctx, s.store, "dns-zone", "delete"); err != nil {
		return err
	}

	// Check if zone exists
	zone, err := s.store.GetDNSZone(ctx, id)
	if err != nil {
		if err == storage.ErrDNSZoneNotFound {
			return ErrNotFound
		}
		return err
	}

	// Delete all records in the zone
	if err := s.store.DeleteDNSRecordsByZone(ctx, id); err != nil {
		return fmt.Errorf("failed to delete zone records: %w", err)
	}

	// Delete the zone
	if err := s.store.DeleteDNSZone(ctx, id); err != nil {
		return err
	}

	// If the zone is configured for PTR and has a PTR zone, delete it too
	if zone.PTRZone != nil {
		if ptrZone, err := s.store.GetDNSZoneByName(ctx, *zone.PTRZone); err == nil {
			// Only delete if it's owned by the same provider
			if ptrZone.ProviderID == zone.ProviderID {
				_ = s.store.DeleteDNSRecordsByZone(ctx, ptrZone.ID)
				_ = s.store.DeleteDNSZone(ctx, ptrZone.ID)
			}
		}
	}

	return nil
}

// Record CRUD Operations

// CreateRecord creates a new DNS record
func (s *DNSService) CreateRecord(ctx context.Context, req *model.CreateDNSRecordRequest) (*model.DNSRecord, error) {
	if err := requirePermission(ctx, s.store, "dns", "create"); err != nil {
		return nil, err
	}

	// Validate required fields
	if req.ZoneID == "" {
		return nil, ValidationErrors{{Field: "zone_id", Message: "Zone ID is required"}}
	}
	if req.Name == "" {
		return nil, ValidationErrors{{Field: "name", Message: "Name is required"}}
	}
	if req.Type == "" {
		return nil, ValidationErrors{{Field: "type", Message: "Type is required"}}
	}
	if req.Value == "" {
		return nil, ValidationErrors{{Field: "value", Message: "Value is required"}}
	}

	// Validate zone exists
	zone, err := s.store.GetDNSZone(ctx, req.ZoneID)
	if err != nil {
		if err == storage.ErrDNSZoneNotFound {
			return nil, ValidationErrors{{Field: "zone_id", Message: "Zone not found"}}
		}
		return nil, err
	}

	// Validate device if provided
	if req.DeviceID != nil && *req.DeviceID != "" {
		if _, err := s.store.GetDevice(ctx, *req.DeviceID); err != nil {
			return nil, ValidationErrors{{Field: "device_id", Message: "Device not found"}}
		}
	}

	// Check for duplicate record
	if existing, err := s.store.GetDNSRecordByName(ctx, req.ZoneID, req.Name, req.Type); err == nil {
		// Record exists, update it instead
		return s.UpdateRecord(ctx, existing.ID, &model.UpdateDNSRecordRequest{
			DeviceID: req.DeviceID,
			Value:    &req.Value,
			TTL:      &req.TTL,
		})
	}

	// Set default TTL
	ttl := req.TTL
	if ttl <= 0 {
		ttl = zone.TTL
	}

	record := &model.DNSRecord{
		ZoneID:     req.ZoneID,
		DeviceID:   req.DeviceID,
		Name:       req.Name,
		Type:       req.Type,
		Value:      req.Value,
		TTL:        ttl,
		SyncStatus: model.RecordSyncStatusPending,
	}

	if err := s.store.CreateDNSRecord(ctx, record); err != nil {
		return nil, err
	}

	// Auto-sync if zone is configured for it. Run in the background: the
	// provider call can block for the full HTTP timeout (~30s), which must
	// not hold the API request open (the global request timeout would abort
	// it). The record is created as "pending" and its sync status is updated
	// when the sync completes.
	if zone.AutoSync {
		s.syncRecordAsync(ctx, record)
	}

	return record, nil
}

// GetRecord returns a DNS record by ID
func (s *DNSService) GetRecord(ctx context.Context, id string) (*model.DNSRecord, error) {
	if err := requirePermission(ctx, s.store, "dns", "read"); err != nil {
		return nil, err
	}

	record, err := s.store.GetDNSRecord(ctx, id)
	if err != nil {
		if err == storage.ErrDNSRecordNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	return record, nil
}

// ListRecords returns all DNS records with optional filtering
func (s *DNSService) ListRecords(ctx context.Context, filter *model.DNSRecordFilter) ([]model.DNSRecord, error) {
	if err := requirePermission(ctx, s.store, "dns", "list"); err != nil {
		return nil, err
	}

	return s.store.ListDNSRecords(ctx, filter)
}

// UpdateRecord updates an existing DNS record
func (s *DNSService) UpdateRecord(ctx context.Context, id string, req *model.UpdateDNSRecordRequest) (*model.DNSRecord, error) {
	if err := requirePermission(ctx, s.store, "dns", "update"); err != nil {
		return nil, err
	}

	record, err := s.store.GetDNSRecord(ctx, id)
	if err != nil {
		if err == storage.ErrDNSRecordNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	// Validate device if provided
	if req.DeviceID != nil && *req.DeviceID != "" {
		if _, err := s.store.GetDevice(ctx, *req.DeviceID); err != nil {
			return nil, ValidationErrors{{Field: "device_id", Message: "Device not found"}}
		}
	}

	// Apply updates
	updated := false
	if req.DeviceID != nil {
		record.DeviceID = req.DeviceID
		updated = true
	}
	if req.Name != nil {
		if *req.Name == "" {
			return nil, ValidationErrors{{Field: "name", Message: "Name cannot be empty"}}
		}
		record.Name = *req.Name
		updated = true
	}
	if req.Type != nil {
		if *req.Type == "" {
			return nil, ValidationErrors{{Field: "type", Message: "Type cannot be empty"}}
		}
		record.Type = *req.Type
		updated = true
	}
	if req.Value != nil {
		if *req.Value == "" {
			return nil, ValidationErrors{{Field: "value", Message: "Value cannot be empty"}}
		}
		record.Value = *req.Value
		updated = true
	}
	if req.TTL != nil {
		if *req.TTL < 0 {
			return nil, ValidationErrors{{Field: "ttl", Message: "TTL cannot be negative"}}
		}
		record.TTL = *req.TTL
		updated = true
	}

	if updated {
		record.SyncStatus = model.RecordSyncStatusPending
		record.ErrorMessage = nil
	}

	if err := s.store.UpdateDNSRecord(ctx, record); err != nil {
		return nil, err
	}

	// Auto-sync if zone is configured for it. Background for the same reason
	// as in CreateRecord: provider latency must not hold the request open.
	if zone, err := s.store.GetDNSZone(ctx, record.ZoneID); err == nil && zone.AutoSync && updated {
		s.syncRecordAsync(ctx, record)
	}

	return record, nil
}

// syncRecordAsync syncs a DNS record to its provider in the background and
// persists the outcome on the record. The record stays "pending" until the
// sync completes, then flips to "synced" or "failed" with an error message.
func (s *DNSService) syncRecordAsync(ctx context.Context, record *model.DNSRecord) {
	snapshot := *record
	go func() {
		bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if err := s.SyncRecord(bgCtx, &snapshot); err != nil {
			log.Error("DNS record provider sync failed", "record_id", snapshot.ID, "zone_id", snapshot.ZoneID, "error", err)
			errMsg := err.Error()
			snapshot.ErrorMessage = &errMsg
			snapshot.SyncStatus = model.RecordSyncStatusFailed
			if updateErr := s.store.UpdateDNSRecord(bgCtx, &snapshot); updateErr != nil {
				log.Error("Failed to persist DNS record sync failure", "record_id", snapshot.ID, "error", updateErr)
			}
		}
	}()
}

// DeleteRecord deletes a DNS record
func (s *DNSService) DeleteRecord(ctx context.Context, id string) error {
	if err := requirePermission(ctx, s.store, "dns", "delete"); err != nil {
		return err
	}

	record, err := s.store.GetDNSRecord(ctx, id)
	if err != nil {
		if err == storage.ErrDNSRecordNotFound {
			return ErrNotFound
		}
		return err
	}

	// Get zone for provider info
	zone, err := s.store.GetDNSZone(ctx, record.ZoneID)
	if err != nil {
		return err
	}

	// Try to delete from DNS provider if synced
	if record.SyncStatus == model.RecordSyncStatusSynced {
		if provider, err := s.getProvider(ctx, zone.ProviderID); err == nil {
			if err := provider.DeleteRecord(ctx, zone.Name, record.Name, record.Type, record.Value); err != nil {
				// Log but don't fail - the record may not exist on the provider
				log.Warn("Failed to delete record from DNS provider", "record_id", record.ID, "zone", zone.Name, "error", err)
			}
		}
	}

	if err := s.store.DeleteDNSRecord(ctx, id); err != nil {
		return err
	}

	return nil
}

// Sync Operations

// SyncZone syncs all pending records in a zone to the DNS provider
func (s *DNSService) SyncZone(ctx context.Context, zoneID string) (*model.SyncResult, error) {
	if err := requirePermission(ctx, s.store, "dns-zone", "sync"); err != nil {
		return nil, err
	}

	zone, err := s.store.GetDNSZone(ctx, zoneID)
	if err != nil {
		if err == storage.ErrDNSZoneNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	// Verify provider exists and is accessible
	if _, err := s.getProvider(ctx, zone.ProviderID); err != nil {
		return &model.SyncResult{
			Success: false,
			Error:   err.Error(),
		}, err
	}

	// Get all records in the zone
	records, err := s.store.ListDNSRecords(ctx, &model.DNSRecordFilter{ZoneID: zoneID})
	if err != nil {
		return nil, err
	}

	result := &model.SyncResult{
		Total:     len(records),
		FailedIDs: []string{},
	}

	now := time.Now()

	for _, record := range records {
		if err := s.SyncRecord(ctx, &record); err != nil {
			result.Failed++
			result.FailedIDs = append(result.FailedIDs, record.ID)
		} else {
			result.Synced++
		}
	}

	// Update zone sync status
	if result.Failed == 0 {
		zone.LastSyncStatus = model.SyncStatusSuccess
		zone.LastSyncError = nil
		result.Success = true
	} else if result.Synced == 0 {
		zone.LastSyncStatus = model.SyncStatusFailed
		errMsg := fmt.Sprintf("All %d records failed to sync", result.Failed)
		zone.LastSyncError = &errMsg
		result.Error = errMsg
	} else {
		zone.LastSyncStatus = model.SyncStatusPartial
		errMsg := fmt.Sprintf("%d of %d records failed to sync", result.Failed, result.Total)
		zone.LastSyncError = &errMsg
		result.Error = errMsg
	}
	zone.LastSyncAt = &now

	_ = s.store.UpdateDNSZone(ctx, zone)

	return result, nil
}

// SyncDevice syncs all DNS records associated with a device
func (s *DNSService) SyncDevice(ctx context.Context, deviceID string) (*model.SyncResult, error) {
	if err := requirePermission(ctx, s.store, "dns", "sync"); err != nil {
		return nil, err
	}

	// Get all records for this device
	records, err := s.store.GetDNSRecordsByDevice(ctx, deviceID)
	if err != nil {
		return nil, err
	}

	result := &model.SyncResult{
		Total:     len(records),
		FailedIDs: []string{},
	}

	for _, record := range records {
		if err := s.SyncRecord(ctx, &record); err != nil {
			result.Failed++
			result.FailedIDs = append(result.FailedIDs, record.ID)
		} else {
			result.Synced++
		}
	}

	result.Success = result.Failed == 0

	return result, nil
}

// ImportFromDNS imports all records from a DNS provider zone
func (s *DNSService) ImportFromDNS(ctx context.Context, zoneID string) (*model.ImportResult, error) {
	return s.ImportFromDNSWithOptions(ctx, zoneID, model.ImportDNSOptions{})
}

// ImportFromDNSWithOptions imports all records from a DNS provider zone.
// With DeleteMissing it also deletes local records that were synced to the
// provider before but are no longer there. Records that never reached the
// provider (pending or failed) are kept: they are waiting to be pushed.
func (s *DNSService) ImportFromDNSWithOptions(ctx context.Context, zoneID string, opts model.ImportDNSOptions) (*model.ImportResult, error) {
	if err := requirePermission(ctx, s.store, "dns-zone", "import"); err != nil {
		return nil, err
	}

	zone, err := s.store.GetDNSZone(ctx, zoneID)
	if err != nil {
		if err == storage.ErrDNSZoneNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	provider, err := s.getProvider(ctx, zone.ProviderID)
	if err != nil {
		return &model.ImportResult{
			Success: false,
			Error:   err.Error(),
		}, err
	}

	// Get records from provider
	dnsRecords, err := provider.ListRecords(ctx, zone.Name)
	if err != nil {
		return &model.ImportResult{
			Success: false,
			Error:   err.Error(),
		}, fmt.Errorf("%w: %w", ErrDNSProviderFailed, err)
	}

	// Load devices once for auto-matching; if it fails, continue without matching
	var devices []model.Device
	if devs, err := s.store.ListDevices(ctx, &model.DeviceFilter{}); err == nil {
		devices = devs
	}

	result := &model.ImportResult{
		Total:      len(dnsRecords),
		SkippedIDs: []string{},
		FailedIDs:  []string{},
	}

	for _, dnsRecord := range dnsRecords {
		// Check if record already exists
		existing, err := s.store.GetDNSRecordByName(ctx, zoneID, dnsRecord.Name, dnsRecord.Type)
		switch err {
		case nil:
			// Record exists, update value if different
			if existing.Value != dnsRecord.Value {
				existing.Value = dnsRecord.Value
				if dnsRecord.TTL > 0 {
					existing.TTL = dnsRecord.TTL
				}
				existing.SyncStatus = model.RecordSyncStatusSynced
				now := time.Now().UTC()
				existing.LastSyncAt = &now
				// Auto-match device for updated record
				if devices != nil && existing.DeviceID == nil {
					s.matchDeviceForRecord(existing, zone, devices)
				}
				if err := s.store.UpdateDNSRecord(ctx, existing); err != nil {
					result.Failed++
					result.FailedIDs = append(result.FailedIDs, dnsRecord.Name)
				} else {
					result.Imported++
					if existing.DeviceID != nil {
						result.Linked++
					}
				}
			} else {
				result.Skipped++
				result.SkippedIDs = append(result.SkippedIDs, dnsRecord.Name)
			}
		case storage.ErrDNSRecordNotFound:
			// Create new record
			now := time.Now().UTC()
			record := &model.DNSRecord{
				ZoneID:     zoneID,
				Name:       dnsRecord.Name,
				Type:       dnsRecord.Type,
				Value:      dnsRecord.Value,
				TTL:        dnsRecord.TTL,
				SyncStatus: model.RecordSyncStatusSynced,
				LastSyncAt: &now,
			}
			if dnsRecord.TTL == 0 {
				record.TTL = zone.TTL
			}
			// Auto-match device for new record
			if devices != nil {
				s.matchDeviceForRecord(record, zone, devices)
			}
			if err := s.store.CreateDNSRecord(ctx, record); err != nil {
				result.Failed++
				result.FailedIDs = append(result.FailedIDs, dnsRecord.Name)
			} else {
				result.Imported++
				if record.DeviceID != nil {
					result.Linked++
				}
			}
		default:
			result.Failed++
			result.FailedIDs = append(result.FailedIDs, dnsRecord.Name)
		}
	}

	if opts.DeleteMissing {
		s.deleteMissingRecords(ctx, zoneID, dnsRecords, result)
	}

	result.Success = result.Failed == 0

	return result, nil
}

// deleteMissingRecords deletes the zone's synced local records that the
// provider's listing no longer has.
func (s *DNSService) deleteMissingRecords(ctx context.Context, zoneID string, onProvider []*dns.Record, result *model.ImportResult) {
	present := make(map[string]bool, len(onProvider))
	for _, r := range onProvider {
		present[strings.ToLower(r.Name)+"|"+r.Type] = true
	}
	local, err := s.store.ListDNSRecords(ctx, &model.DNSRecordFilter{ZoneID: zoneID})
	if err != nil {
		result.Failed++
		result.Error = "listing local records to delete: " + err.Error()
		return
	}
	for _, r := range local {
		if r.SyncStatus != model.RecordSyncStatusSynced || present[strings.ToLower(r.Name)+"|"+r.Type] {
			continue
		}
		if err := s.store.DeleteDNSRecord(ctx, r.ID); err != nil {
			result.Failed++
			result.FailedIDs = append(result.FailedIDs, r.Name)
			continue
		}
		result.Deleted++
	}
}

// Helper Functions

// getProvider returns a cached or newly created DNS provider client
func (s *DNSService) getProvider(ctx context.Context, providerID string) (dns.Provider, error) {
	// Try cache first with read lock
	s.mu.RLock()
	if provider, ok := s.providerCache[providerID]; ok {
		s.mu.RUnlock()
		return provider, nil
	}
	s.mu.RUnlock()

	// Acquire write lock and double-check (another goroutine may have populated it)
	s.mu.Lock()
	if provider, ok := s.providerCache[providerID]; ok {
		s.mu.Unlock()
		return provider, nil
	}
	s.mu.Unlock()

	// Get provider config from storage
	config, err := s.store.GetDNSProvider(ctx, providerID)
	if errors.Is(err, storage.ErrDNSProviderNotFound) {
		return nil, ErrDNSProviderNotFound
	}
	if err != nil {
		return nil, err
	}

	// Decrypt token
	token, err := s.encryptor.Decrypt(config.Token)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt provider token: %w", err)
	}

	// Create provider client based on type
	var provider dns.Provider
	switch config.Type {
	case model.DNSProviderTypeTechnitium:
		provider = dns.NewTechnitiumClient(config.Endpoint, token)
	case model.DNSProviderTypePowerDNS:
		return nil, fmt.Errorf("powerdns provider not yet implemented")
	case model.DNSProviderTypeBIND:
		return nil, fmt.Errorf("bind provider not yet implemented")
	default:
		return nil, fmt.Errorf("unknown provider type: %s", config.Type)
	}

	// Cache the provider
	s.mu.Lock()
	s.providerCache[providerID] = provider
	s.mu.Unlock()

	return provider, nil
}

// SyncRecord syncs a single record to the DNS provider
func (s *DNSService) SyncRecord(ctx context.Context, record *model.DNSRecord) error {
	zone, err := s.store.GetDNSZone(ctx, record.ZoneID)
	if err != nil {
		return err
	}

	provider, err := s.getProvider(ctx, zone.ProviderID)
	if err != nil {
		return err
	}

	dnsRecord := &dns.Record{
		Name:  record.Name,
		Type:  record.Type,
		Value: record.Value,
		TTL:   record.TTL,
	}

	// Check if record exists on provider
	existing, err := provider.GetRecord(ctx, zone.Name, record.Name, record.Type)
	if err == nil {
		// Record exists, update it
		if existing.Value != record.Value {
			if err := provider.UpdateRecord(ctx, zone.Name, dnsRecord); err != nil {
				return err
			}
		}
	} else {
		// Record doesn't exist, create it
		if err := provider.CreateRecord(ctx, zone.Name, dnsRecord); err != nil {
			return err
		}
	}

	// Update record as synced
	now := time.Now()
	record.SyncStatus = model.RecordSyncStatusSynced
	record.LastSyncAt = &now
	record.ErrorMessage = nil

	return s.store.UpdateDNSRecord(ctx, record)
}

// MatchZoneForDomain returns the best matching zone and the record prefix.
// It selects the zone with the longest name (most specific match).
// Returns nil if no zone matches.
func MatchZoneForDomain(domain string, zones []model.DNSZone) (*model.DNSZone, string) {
	var bestZone *model.DNSZone
	var bestPrefix string
	for i := range zones {
		zone := &zones[i]
		if domain == zone.Name {
			if bestZone == nil || len(zone.Name) > len(bestZone.Name) {
				bestZone = zone
				bestPrefix = "@"
			}
		} else if strings.HasSuffix(domain, "."+zone.Name) {
			prefix := strings.TrimSuffix(domain, "."+zone.Name)
			if bestZone == nil || len(zone.Name) > len(bestZone.Name) {
				bestZone = zone
				bestPrefix = prefix
			}
		}
	}
	return bestZone, bestPrefix
}

// ptrNameToIP converts a PTR record name back to an IP address.
// For IPv4: "4.3.2.1.in-addr.arpa." -> "1.2.3.4"
// For IPv6: reverses the nibble notation back to a full IPv6 address.
// Returns empty string if the name is not a valid PTR name.
func ptrNameToIP(name string) string {
	// Strip trailing dot if present
	name = strings.TrimSuffix(name, ".")

	if strings.HasSuffix(name, ".in-addr.arpa") {
		// IPv4 PTR
		prefix := strings.TrimSuffix(name, ".in-addr.arpa")
		parts := strings.Split(prefix, ".")
		// Reverse the parts
		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}
		ip := net.ParseIP(strings.Join(parts, "."))
		if ip == nil {
			return ""
		}
		return ip.String()
	}

	if strings.HasSuffix(name, ".ip6.arpa") {
		// IPv6 PTR
		prefix := strings.TrimSuffix(name, ".ip6.arpa")
		nibbles := strings.Split(prefix, ".")
		// Reverse nibbles
		for i, j := 0, len(nibbles)-1; i < j; i, j = i+1, j-1 {
			nibbles[i], nibbles[j] = nibbles[j], nibbles[i]
		}
		if len(nibbles) != 32 {
			return ""
		}
		// Group nibbles into 8 groups of 4
		var groups []string
		for i := 0; i < 32; i += 4 {
			groups = append(groups, strings.Join(nibbles[i:i+4], ""))
		}
		ipStr := strings.Join(groups, ":")
		ip := net.ParseIP(ipStr)
		if ip == nil {
			return ""
		}
		return ip.String()
	}

	return ""
}

// matchDeviceForRecord attempts to match an imported DNS record to a device.
// For A/AAAA records, it matches by IP address.
// For CNAME records, it matches by FQDN against device domains.
// For PTR records, it matches by hostname and sets AddressID via reverse IP.
// For other record types (MX, TXT, NS, SRV, SOA), no matching is performed.
func (s *DNSService) matchDeviceForRecord(record *model.DNSRecord, zone *model.DNSZone, devices []model.Device) {
	switch record.Type {
	case "A", "AAAA":
		// Match by IP: find device with address matching record.Value
		for _, dev := range devices {
			for _, addr := range dev.Addresses {
				if addr.IP == record.Value {
					record.DeviceID = &dev.ID
					record.AddressID = &addr.ID
					return
				}
			}
		}
	case "CNAME":
		// Match by domain: record FQDN (name.zoneName) matches a device domain
		fqdn := record.Name + "." + zone.Name
		for _, dev := range devices {
			for _, domain := range dev.Domains {
				if domain == fqdn {
					record.DeviceID = &dev.ID
					return
				}
			}
		}
	case "PTR":
		// The PTR lives in a reverse zone and its value is the device's
		// FQDN in a forward zone, so match the first label of the value
		// against hostnames, preferring the device that owns the address
		// the record name reverses to.
		target := strings.TrimSuffix(record.Value, ".")
		host, _, _ := strings.Cut(target, ".")
		// Names are relative to the reverse zone, e.g. "10" in 1.168.192.in-addr.arpa
		ip := ptrNameToIP(record.Name + "." + zone.Name)
		var fallback *model.Device
		for i := range devices {
			dev := &devices[i]
			if dev.Hostname == "" || !strings.EqualFold(dev.Hostname, host) {
				continue
			}
			for _, addr := range dev.Addresses {
				if ip != "" && addr.IP == ip {
					record.DeviceID = &dev.ID
					record.AddressID = &addr.ID
					return
				}
			}
			if fallback == nil {
				fallback = dev
			}
		}
		if fallback != nil {
			record.DeviceID = &fallback.ID
		}
		return
	}
	// MX, TXT, NS, SRV, SOA: no matching, DeviceID stays nil
}

// LinkRecord links an unlinked DNS record to an existing device.
// It validates the record is unlinked, the device exists, and optionally
// that the address belongs to the device. For CNAME records with AddToDomains,
// it adds the record's FQDN to the device's Domains list.
func (s *DNSService) LinkRecord(ctx context.Context, recordID string, req *model.LinkDNSRecordRequest) (*model.DNSRecord, error) {
	// Permission check - requires dns:update
	if err := requirePermission(ctx, s.store, "dns", "update"); err != nil {
		return nil, err
	}

	// 1. Get record, validate it's unlinked
	record, err := s.store.GetDNSRecord(ctx, recordID)
	if err != nil {
		if err == storage.ErrDNSRecordNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	if record.DeviceID != nil {
		return nil, ValidationErrors{{Field: "record", Message: "Record is already linked to a device"}}
	}

	// 2. Validate device exists
	device, err := s.store.GetDevice(ctx, req.DeviceID)
	if err != nil {
		if err == storage.ErrDeviceNotFound {
			return nil, ValidationErrors{{Field: "device_id", Message: "Device not found"}}
		}
		return nil, err
	}

	// 3. If AddressID provided, validate it belongs to the device
	if req.AddressID != nil && *req.AddressID != "" {
		found := false
		for _, addr := range device.Addresses {
			if addr.ID == *req.AddressID {
				found = true
				break
			}
		}
		if !found {
			return nil, ValidationErrors{{Field: "address_id", Message: "Address does not belong to the specified device"}}
		}
	}

	// 4. Set DeviceID and AddressID on record
	record.DeviceID = &req.DeviceID
	record.AddressID = req.AddressID

	// 5. If CNAME and AddToDomains, add FQDN to device.Domains
	if record.Type == "CNAME" && req.AddToDomains {
		zone, err := s.store.GetDNSZone(ctx, record.ZoneID)
		if err != nil {
			return nil, fmt.Errorf("failed to get zone: %w", err)
		}

		fqdn := record.Name + "." + zone.Name

		// Add FQDN to device domains if not already present
		alreadyPresent := false
		for _, d := range device.Domains {
			if d == fqdn {
				alreadyPresent = true
				break
			}
		}
		if !alreadyPresent {
			// This changes the device, so it needs device permission too.
			if err := requirePermission(ctx, s.store, "devices", "update"); err != nil {
				return nil, err
			}
			device.Domains = append(device.Domains, fqdn)
			if err := s.store.UpdateDevice(ctx, device); err != nil {
				return nil, fmt.Errorf("failed to update device domains: %w", err)
			}
		}
	}

	// 6. Update record in storage
	if err := s.store.UpdateDNSRecord(ctx, record); err != nil {
		return nil, err
	}

	return record, nil
}

// PromoteRecord creates a new device from an unlinked DNS record's data and links the record to it.
func (s *DNSService) PromoteRecord(ctx context.Context, recordID string, req *model.PromoteDNSRecordRequest) (*model.DNSRecord, error) {
	// Permission check - requires dns:update (linking records is a modification)
	if err := requirePermission(ctx, s.store, "dns", "update"); err != nil {
		return nil, err
	}

	// 1. Get record, validate it's unlinked
	record, err := s.store.GetDNSRecord(ctx, recordID)
	if err != nil {
		if err == storage.ErrDNSRecordNotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}

	if record.DeviceID != nil {
		return nil, ValidationErrors{{Field: "record", Message: "Record is already linked to a device"}}
	}

	// 2. Get zone for NetworkID
	zone, err := s.store.GetDNSZone(ctx, record.ZoneID)
	if err != nil {
		return nil, fmt.Errorf("failed to get zone: %w", err)
	}

	// 3. Build device: Name = name.zoneName (or override), Hostname = record.Name
	deviceName := record.Name + "." + zone.Name
	if req.Name != nil && *req.Name != "" {
		deviceName = *req.Name
	}

	device := &model.Device{
		Name:     deviceName,
		Hostname: record.Name,
		Status:   model.DeviceStatusActive,
	}

	// 4. For A/AAAA: add Address with IP = record.Value, NetworkID = zone.NetworkID
	var addressID string
	if record.Type == "A" || record.Type == "AAAA" {
		addressID = uuid.Must(uuid.NewV7()).String()
		networkID := ""
		if zone.NetworkID != nil {
			networkID = *zone.NetworkID
		}
		device.Addresses = []model.Address{
			{
				ID:        addressID,
				IP:        record.Value,
				Type:      "ipv4",
				NetworkID: networkID,
			},
		}
		if record.Type == "AAAA" {
			device.Addresses[0].Type = "ipv6"
		}
	}

	// 5. Apply overrides (datacenter_id, tags)
	if req.DatacenterID != nil && *req.DatacenterID != "" {
		device.DatacenterID = *req.DatacenterID
	}
	if req.Tags != nil {
		device.Tags = req.Tags
	}

	// 6. Create device via DeviceService.Create
	if err := s.devices.Create(ctx, device); err != nil {
		return nil, fmt.Errorf("failed to create device: %w", err)
	}

	// 7. Set DeviceID on record; for A/AAAA set AddressID to new address ID
	record.DeviceID = &device.ID
	if (record.Type == "A" || record.Type == "AAAA") && addressID != "" {
		record.AddressID = &addressID
	}

	// 8. Update record in storage
	if err := s.store.UpdateDNSRecord(ctx, record); err != nil {
		return nil, err
	}

	return record, nil
}
