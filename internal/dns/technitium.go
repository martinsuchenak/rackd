package dns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/martinsuchenak/rackd/internal/log"
	securl "github.com/martinsuchenak/rackd/internal/webhook"
)

// TechnitiumClient implements the Provider interface for Technitium DNS Server
type TechnitiumClient struct {
	endpoint string
	token    string
	client   *http.Client
}

// providerTimeout bounds each call to the DNS server. Provider calls run inside
// API requests (e.g. "Test Connection"), so it is kept below the default
// REQUEST_TIMEOUT (30s); the caller then gets the real cause (timeout,
// refused, SSRF block) instead of a generic request timeout.
const providerTimeout = 20 * time.Second

// maxResponseBytes caps a Technitium API response.
const maxResponseBytes = 32 << 20

// NewTechnitiumClient creates a new Technitium DNS client
func NewTechnitiumClient(endpoint, token string) *TechnitiumClient {
	// The client carries the provider API token, so it must not be
	// redirectable to arbitrary hosts and must not dial loopback,
	// link-local (cloud metadata) or private ranges. The secure client
	// enforces this at dial time and re-validates every redirect hop.
	return NewTechnitiumClientWithHTTPClient(endpoint, token, securl.NewSecureHTTPClient(providerTimeout))
}

// NewTechnitiumClientWithHTTPClient creates a Technitium DNS client that
// uses the supplied HTTP client. It exists so tests can inject a transport
// bound to a local test server; production code must use NewTechnitiumClient,
// whose client enforces the SSRF protections.
func NewTechnitiumClientWithHTTPClient(endpoint, token string, client *http.Client) *TechnitiumClient {
	// Normalize: the endpoint is the web console root (e.g. http://host:5380);
	// a trailing slash or a trailing "/api" is a common copy-paste mistake and
	// would make every request hit a non-existent path (404).
	endpoint = strings.TrimSuffix(endpoint, "/")
	endpoint = strings.TrimSuffix(endpoint, "/api")
	endpoint = strings.TrimSuffix(endpoint, "/")
	return &TechnitiumClient{
		endpoint: endpoint,
		token:    token,
		client:   client,
	}
}

// Name returns the provider type name
func (c *TechnitiumClient) Name() string {
	return "technitium"
}

// apiResponse represents the standard Technitium API response format
type apiResponse struct {
	Status   string          `json:"status"`
	Message  string          `json:"errorMessage,omitempty"`
	Response json.RawMessage `json:"response,omitempty"`
}

// zoneListResponse represents the response from zones/list API
type zoneListResponse struct {
	Zones []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"zones"`
}

// recordsGetResponse represents the response from zones/records/get API
type recordsGetResponse struct {
	Records []struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		TTL      uint32 `json:"ttl"`
		Disabled bool   `json:"disabled"`
		// Technitium nests record data in rData object
		RData struct {
			IPAddress         string `json:"ipAddress,omitempty"`         // A/AAAA records
			CNAME             string `json:"cname,omitempty"`             // CNAME records
			NameServer        string `json:"nameServer,omitempty"`        // NS records
			Exchange          string `json:"exchange,omitempty"`          // MX records
			Text              string `json:"text,omitempty"`              // TXT records
			PtrName           string `json:"ptrName,omitempty"`           // PTR records
			PrimaryNameServer string `json:"primaryNameServer,omitempty"` // SOA records
		} `json:"rData"`
	} `json:"records"`
}

// doAPI executes an API call to the Technitium DNS server
func (c *TechnitiumClient) doAPI(ctx context.Context, method, path string, params url.Values, result interface{}) error {
	if params == nil {
		params = url.Values{}
	}

	fullURL := c.endpoint + path + "?" + params.Encode()

	var req *http.Request
	var err error
	if method == "POST" {
		req, err = http.NewRequestWithContext(ctx, "POST", fullURL, nil)
	} else {
		req, err = http.NewRequestWithContext(ctx, "GET", fullURL, nil)
	}
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	// Authenticate via Authorization header rather than a token query
	// parameter: query strings leak into proxy/access logs and into
	// url.Error messages on transport failures.
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.client.Do(req)
	if err != nil {
		// Strip the URL from wrapped transport errors; it can embed query
		// parameters (kept above for any future sensitive params).
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = ""
			return fmt.Errorf("request failed: %w", ue)
		}
		return fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Technitium < v15 only authenticates via the token query parameter and
	// ignores the Authorization header; depending on version an
	// unauthenticated call 401s or 404s. Retry once with the legacy
	// parameter so older servers keep working (header-only for v15+).
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		params.Set("token", c.token)
		fullURL := c.endpoint + path + "?" + params.Encode()
		if method == "POST" {
			req, err = http.NewRequestWithContext(ctx, "POST", fullURL, nil)
		} else {
			req, err = http.NewRequestWithContext(ctx, "GET", fullURL, nil)
		}
		if err != nil {
			return fmt.Errorf("failed to create request: %w", err)
		}
		resp, err = c.client.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				ue.URL = ""
				return fmt.Errorf("request failed: %w", ue)
			}
			return fmt.Errorf("request failed: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
	}

	// Check for non-2xx HTTP status before attempting JSON decode. Neither
	// the error nor the log quotes the body: the error reaches API and MCP
	// callers, the in-app log is readable by roles that can't edit the
	// provider, and the endpoint can be any host the SSRF policy allows, so
	// either would let them read from that host. Saying whether the answer
	// was an HTML page still tells a reverse proxy or web server apart from
	// the Technitium API.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		contentType := resp.Header.Get("Content-Type")
		log.Warn("DNS provider returned an HTTP error",
			"endpoint", c.endpoint, "path", path, "status", resp.Status,
			"content_type", contentType, "body_bytes", n)
		return fmt.Errorf("HTTP error: status %s%s", resp.Status, answerKind(contentType, n))
	}

	var apiResp apiResponse
	// Bound what a provider can make Rackd read; a large zone's record list
	// fits well within this.
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&apiResp); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	if apiResp.Status != "ok" {
		if apiResp.Message != "" {
			return fmt.Errorf("API error: %s", apiResp.Message)
		}
		return fmt.Errorf("API error: status %s", apiResp.Status)
	}

	if result != nil && apiResp.Response != nil {
		if err := json.Unmarshal(apiResp.Response, result); err != nil {
			return fmt.Errorf("failed to unmarshal response: %w", err)
		}
	}

	return nil
}

// answerKind describes a failed response without quoting it: an HTML page
// usually means the endpoint is a web server or proxy rather than the
// Technitium API.
func answerKind(contentType string, bodyLen int64) string {
	switch {
	case bodyLen == 0:
		return " (empty response)"
	case strings.Contains(strings.ToLower(contentType), "html"):
		return " (an HTML page, not the Technitium API)"
	default:
		return ""
	}
}

// toFQDN turns a zone-relative record name into the fully qualified name
// Technitium's record API expects in its domain parameter: it finds the zone
// from that name, so a bare "web-01" would be looked up as a zone of its own.
// "@" and "" mean the zone apex; a name already inside the zone is kept.
func toFQDN(name, zone string) string {
	name = strings.TrimSuffix(name, ".")
	zone = strings.TrimSuffix(zone, ".")
	if name == "" || name == "@" {
		return zone
	}
	lname, lzone := strings.ToLower(name), strings.ToLower(zone)
	if lname == lzone || strings.HasSuffix(lname, "."+lzone) {
		return name
	}
	return name + "." + zone
}

// toRelative is the inverse of toFQDN for names Technitium returns: the
// apex becomes "@", names inside the zone lose the zone suffix, and anything
// else is returned unchanged.
func toRelative(name, zone string) string {
	name = strings.TrimSuffix(name, ".")
	zone = strings.TrimSuffix(zone, ".")
	lname, lzone := strings.ToLower(name), strings.ToLower(zone)
	if lname == lzone {
		return "@"
	}
	if strings.HasSuffix(lname, "."+lzone) {
		return name[:len(name)-len(zone)-1]
	}
	return name
}

// recordValueParam maps a record type to the Technitium API parameter that
// carries the record value. The API has no generic "value" parameter — each
// type names it differently (per APIDOCS "Add Record").
func recordValueParam(rtype string) string {
	switch rtype {
	case "A", "AAAA":
		return "ipAddress"
	case "CNAME":
		return "cname"
	case "TXT":
		return "text"
	case "PTR":
		return "ptrName"
	case "NS":
		return "nameServer"
	case "MX":
		return "exchange"
	case "SRV":
		return "target"
	default:
		return "value"
	}
}

// CreateRecord creates a new DNS record in the zone
func (c *TechnitiumClient) CreateRecord(ctx context.Context, zone string, record *Record) error {
	params := url.Values{}
	params.Set("zone", zone)
	params.Set("domain", toFQDN(record.Name, zone))
	params.Set("type", record.Type)
	params.Set(recordValueParam(record.Type), record.Value)
	if record.TTL > 0 {
		params.Set("ttl", fmt.Sprintf("%d", record.TTL))
	}
	if record.Priority != nil {
		params.Set("priority", fmt.Sprintf("%d", *record.Priority))
	}

	return c.doAPI(ctx, "POST", "/api/zones/records/add", params, nil)
}

// UpdateRecord updates an existing DNS record in the zone
// Uses create-then-delete pattern to avoid a window where the record doesn't exist.
// Technitium allows duplicate records, so we add the new one first, then remove the old.
func (c *TechnitiumClient) UpdateRecord(ctx context.Context, zone string, record *Record) error {
	// First, get the existing record to check if it exists
	existing, err := c.GetRecord(ctx, zone, record.Name, record.Type)
	if err != nil {
		// Record doesn't exist, just create it
		return c.CreateRecord(ctx, zone, record)
	}

	// If the value is the same, no update needed
	if existing.Value == record.Value {
		return nil
	}

	// Create the new record first so there's no gap in DNS resolution
	if err := c.CreateRecord(ctx, zone, record); err != nil {
		return fmt.Errorf("failed to create new record during update: %w", err)
	}

	// Now delete the old record; if this fails, we have a duplicate but no data
	// loss — the new record is already in place and the old value may linger
	// until the next sync removes it.
	_ = c.DeleteRecord(ctx, zone, record.Name, record.Type, existing.Value)

	return nil
}

// DeleteRecord deletes a DNS record from the zone.
// The value parameter is required when a domain has multiple records of the
// same type (e.g. several A records) — without it the delete is ambiguous.
func (c *TechnitiumClient) DeleteRecord(ctx context.Context, zone string, name string, rtype string, value string) error {
	params := url.Values{}
	params.Set("zone", zone)
	params.Set("domain", toFQDN(name, zone))
	params.Set("type", rtype)
	if value != "" {
		params.Set(recordValueParam(rtype), value)
	}

	return c.doAPI(ctx, "POST", "/api/zones/records/delete", params, nil)
}

// GetRecord retrieves a specific record from the zone
func (c *TechnitiumClient) GetRecord(ctx context.Context, zone string, name string, rtype string) (*Record, error) {
	params := url.Values{}
	params.Set("zone", zone)
	params.Set("domain", toFQDN(name, zone))
	params.Set("type", rtype)

	var resp recordsGetResponse
	if err := c.doAPI(ctx, "GET", "/api/zones/records/get", params, &resp); err != nil {
		return nil, err
	}

	// Filter for the exact record we're looking for
	for _, r := range resp.Records {
		if r.Type == rtype && strings.EqualFold(toRelative(r.Name, zone), toRelative(name, zone)) {
			return &Record{
				Name:  toRelative(r.Name, zone),
				Type:  r.Type,
				Value: extractRecordValue(r.RData.IPAddress, r.RData.CNAME, r.RData.NameServer, r.RData.Exchange, r.RData.Text, r.RData.PtrName, r.RData.PrimaryNameServer),
				TTL:   int(r.TTL),
			}, nil
		}
	}

	return nil, fmt.Errorf("record %s/%s not found in zone %s", name, rtype, zone)
}

// ListRecords lists all records in a zone
func (c *TechnitiumClient) ListRecords(ctx context.Context, zone string) ([]*Record, error) {
	params := url.Values{}
	params.Set("zone", zone)
	params.Set("domain", zone)     // domain is required by the API
	params.Set("listZone", "true") // list all records in the zone, not just for the domain

	var resp recordsGetResponse
	if err := c.doAPI(ctx, "GET", "/api/zones/records/get", params, &resp); err != nil {
		return nil, err
	}

	records := make([]*Record, 0, len(resp.Records))
	for _, r := range resp.Records {
		records = append(records, &Record{
			Name:  toRelative(r.Name, zone),
			Type:  r.Type,
			Value: extractRecordValue(r.RData.IPAddress, r.RData.CNAME, r.RData.NameServer, r.RData.Exchange, r.RData.Text, r.RData.PtrName, r.RData.PrimaryNameServer),
			TTL:   int(r.TTL),
		})
	}

	return records, nil
}

// extractRecordValue extracts the value from a Technitium record response
// Technitium uses different field names depending on record type
func extractRecordValue(fields ...string) string {
	// Return the first non-empty field
	for _, f := range fields {
		if f != "" {
			return f
		}
	}
	return ""
}

// ListZones lists all available zones on the server
func (c *TechnitiumClient) ListZones(ctx context.Context) ([]string, error) {
	var resp zoneListResponse
	if err := c.doAPI(ctx, "GET", "/api/zones/list", nil, &resp); err != nil {
		return nil, err
	}

	zones := make([]string, 0, len(resp.Zones))
	for _, z := range resp.Zones {
		zones = append(zones, z.Name)
	}

	return zones, nil
}

// ZoneExists checks if a zone exists on the server
func (c *TechnitiumClient) ZoneExists(ctx context.Context, zone string) (bool, error) {
	zones, err := c.ListZones(ctx)
	if err != nil {
		return false, err
	}

	for _, z := range zones {
		if z == zone {
			return true, nil
		}
	}

	return false, nil
}

// HealthCheck verifies connectivity AND authentication against the
// Technitium DNS server. /api/user/session/get exists across versions
// (v15.0+ incl. v15.2 and v15.4) and validates the token, unlike
// /api/status which only exists from v15.3 onward.
func (c *TechnitiumClient) HealthCheck(ctx context.Context) error {
	var resp map[string]interface{}
	if err := c.doAPI(ctx, "GET", "/api/user/session/get", nil, &resp); err != nil {
		return err
	}

	return nil
}
