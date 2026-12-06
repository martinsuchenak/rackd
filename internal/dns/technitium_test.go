package dns

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTechnitiumTestServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(handler))
}

func TestTechnitiumClientDoAPIHandlesMalformedAndErrorResponses(t *testing.T) {
	t.Run("http status error", func(t *testing.T) {
		server := newTechnitiumTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusBadGateway)
		})
		defer server.Close()

		client := NewTechnitiumClientWithHTTPClient(server.URL, "token", server.Client())
		if err := client.HealthCheck(context.Background()); err == nil {
			t.Fatal("expected HTTP status failure")
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		server := newTechnitiumTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{"))
		})
		defer server.Close()

		client := NewTechnitiumClientWithHTTPClient(server.URL, "token", server.Client())
		if err := client.HealthCheck(context.Background()); err == nil {
			t.Fatal("expected JSON decode failure")
		}
	})

	t.Run("api error payload", func(t *testing.T) {
		server := newTechnitiumTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"error","errorMessage":"bad token"}`))
		})
		defer server.Close()

		client := NewTechnitiumClientWithHTTPClient(server.URL, "token", server.Client())
		if err := client.HealthCheck(context.Background()); err == nil {
			t.Fatal("expected API error")
		}
	})
}

// A failed call names the status and what kind of answer came back, but
// never quotes it: the error reaches API and MCP callers, and the endpoint
// can be any host the SSRF policy allows (found by a Strix run, which read
// an internal service's error page through "Test Connection").
func TestTechnitiumHTTPErrorDoesNotQuoteTheResponse(t *testing.T) {
	for _, tc := range []struct {
		name, contentType, body, want string
	}{
		{"html page", "text/html", "<html><body>SECRET-INTERNAL-RESPONSE</body></html>", "an HTML page"},
		{"json", "application/json", `{"secret":"SECRET-INTERNAL-RESPONSE"}`, "status 500"},
		{"empty", "", "", "empty response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newTechnitiumTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(tc.body))
			})
			defer server.Close()

			err := NewTechnitiumClientWithHTTPClient(server.URL, "token", server.Client()).HealthCheck(context.Background())
			if err == nil {
				t.Fatal("expected an HTTP status failure")
			}
			msg := err.Error()
			if strings.Contains(msg, "SECRET") || strings.Contains(msg, "/api/") {
				t.Errorf("error %q quotes the response or the request path", msg)
			}
			if !strings.Contains(msg, "500 Internal Server Error") || !strings.Contains(msg, tc.want) {
				t.Errorf("error %q; want the status and %q", msg, tc.want)
			}
		})
	}
}

func TestTechnitiumClientListZonesHealthAndZoneExists(t *testing.T) {
	server := newTechnitiumTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/zones/list":
			_, _ = w.Write([]byte(`{"status":"ok","response":{"zones":[{"name":"example.test","type":"Primary"},{"name":"other.test","type":"Primary"}]}}`))
		case "/api/user/session/get":
			_, _ = w.Write([]byte(`{"status":"ok","response":{"version":"1.0"}}`))
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()

	client := NewTechnitiumClientWithHTTPClient(server.URL, "token", server.Client())

	zones, err := client.ListZones(context.Background())
	if err != nil {
		t.Fatalf("ListZones failed: %v", err)
	}
	if len(zones) != 2 || zones[0] != "example.test" {
		t.Fatalf("unexpected zones: %v", zones)
	}

	exists, err := client.ZoneExists(context.Background(), "example.test")
	if err != nil {
		t.Fatalf("ZoneExists failed: %v", err)
	}
	if !exists {
		t.Fatal("expected zone to exist")
	}

	if err := client.HealthCheck(context.Background()); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}
}

func TestTechnitiumClientRecordOperations(t *testing.T) {
	var deleted bool
	server := newTechnitiumTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/zones/records/add":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/zones/records/delete":
			deleted = true
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/zones/records/get":
			if deleted {
				_, _ = w.Write([]byte(`{"status":"ok","response":{"records":[]}}`))
				return
			}
			zone := r.URL.Query().Get("zone")
			domain := r.URL.Query().Get("domain")
			if zone == "" || domain == "" {
				http.Error(w, "missing query", http.StatusBadRequest)
				return
			}
			body := `{"status":"ok","response":{"records":[{"name":"www","type":"A","ttl":300,"rData":{"ipAddress":"10.0.0.5"}},{"name":"alias","type":"CNAME","ttl":300,"rData":{"cname":"target.example.test"}}]}}`
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()

	client := NewTechnitiumClientWithHTTPClient(server.URL, "token", server.Client())

	record, err := client.GetRecord(context.Background(), "example.test", "www", "A")
	if err != nil {
		t.Fatalf("GetRecord failed: %v", err)
	}
	if record.Value != "10.0.0.5" {
		t.Fatalf("unexpected record value: %+v", record)
	}

	list, err := client.ListRecords(context.Background(), "example.test")
	if err != nil {
		t.Fatalf("ListRecords failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 records, got %d", len(list))
	}

	if err := client.CreateRecord(context.Background(), "example.test", &Record{Name: "www", Type: "A", Value: "10.0.0.5", TTL: 300}); err != nil {
		t.Fatalf("CreateRecord failed: %v", err)
	}
	if err := client.UpdateRecord(context.Background(), "example.test", &Record{Name: "www", Type: "A", Value: "10.0.0.6", TTL: 300}); err != nil {
		t.Fatalf("UpdateRecord failed: %v", err)
	}
	if !deleted {
		t.Fatal("expected update path to delete old record after create")
	}
}

// TestTechnitiumClientLegacyTokenFallback covers servers that reject the
// Authorization header (404/401/403) but accept the legacy token query
// parameter: the client must retry once with the parameter and succeed.
func TestTechnitiumClientLegacyTokenFallback(t *testing.T) {
	var sawQueryParamToken bool
	server := newTechnitiumTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/user/session/get" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") == "Bearer secret-token" && r.URL.Query().Get("token") == "" {
			// Header-only request rejected (observed in the field even on
			// v15.x deployments behind certain configurations).
			http.Error(w, `{"status":"error","errorMessage":"token required"}`, http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("token") == "secret-token" {
			sawQueryParamToken = true
			_, _ = w.Write([]byte(`{"status":"ok","response":{"version":"15.2"}}`))
			return
		}
		http.Error(w, `{"status":"error"}`, http.StatusUnauthorized)
	})
	defer server.Close()

	client := NewTechnitiumClientWithHTTPClient(server.URL, "secret-token", server.Client())
	if err := client.HealthCheck(context.Background()); err != nil {
		t.Fatalf("HealthCheck with legacy fallback failed: %v", err)
	}
	if !sawQueryParamToken {
		t.Fatal("expected fallback retry with token query parameter")
	}
}

// TestTechnitiumClientEndpointNormalization verifies trailing slashes and a
// trailing /api are stripped so paths like /api/api/status are never built.
func TestTechnitiumClientEndpointNormalization(t *testing.T) {
	for _, endpoint := range []string{"http://host:5380", "http://host:5380/", "http://host:5380/api", "http://host:5380/api/"} {
		c := NewTechnitiumClientWithHTTPClient(endpoint, "tok", nil)
		if c.endpoint != "http://host:5380" {
			t.Errorf("endpoint %q normalized to %q, want http://host:5380", endpoint, c.endpoint)
		}
	}
}

// TestTechnitiumClientRecordNames checks the client sends fully qualified
// names in the domain parameter and hands back zone-relative names.
func TestTechnitiumClientRecordNames(t *testing.T) {
	var domains []string
	server := newTechnitiumTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/zones/records/add", "/api/zones/records/delete":
			domains = append(domains, r.URL.Query().Get("domain"))
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/zones/records/get":
			domains = append(domains, r.URL.Query().Get("domain"))
			_, _ = w.Write([]byte(`{"status":"ok","response":{"records":[{"name":"example.test","type":"NS","ttl":300,"rData":{"nameServer":"ns1.example.test"}},{"name":"www.example.test","type":"A","ttl":300,"rData":{"ipAddress":"10.0.0.5"}}]}}`))
		default:
			http.NotFound(w, r)
		}
	})
	defer server.Close()

	client := NewTechnitiumClientWithHTTPClient(server.URL, "token", server.Client())
	ctx := context.Background()

	if err := client.CreateRecord(ctx, "example.test", &Record{Name: "web-01", Type: "A", Value: "10.0.0.7"}); err != nil {
		t.Fatalf("CreateRecord failed: %v", err)
	}
	if err := client.DeleteRecord(ctx, "example.test", "@", "TXT", "x"); err != nil {
		t.Fatalf("DeleteRecord failed: %v", err)
	}
	record, err := client.GetRecord(ctx, "example.test", "www", "A")
	if err != nil {
		t.Fatalf("GetRecord failed: %v", err)
	}
	if record.Name != "www" {
		t.Fatalf("GetRecord name = %q, want relative %q", record.Name, "www")
	}
	list, err := client.ListRecords(ctx, "example.test")
	if err != nil {
		t.Fatalf("ListRecords failed: %v", err)
	}
	if list[0].Name != "@" || list[1].Name != "www" {
		t.Fatalf("ListRecords names = %q, %q; want @, www", list[0].Name, list[1].Name)
	}

	want := []string{"web-01.example.test", "example.test", "www.example.test", "example.test"}
	if strings.Join(domains, ",") != strings.Join(want, ",") {
		t.Fatalf("domain params = %v, want %v", domains, want)
	}
}

func TestTechnitiumNameConversion(t *testing.T) {
	for _, c := range []struct{ name, zone, fqdn string }{
		{"web-01", "example.test", "web-01.example.test"},
		{"@", "example.test", "example.test"},
		{"", "example.test.", "example.test"},
		{"www.Example.Test", "example.test", "www.Example.Test"},
		{"10", "1.168.192.in-addr.arpa", "10.1.168.192.in-addr.arpa"},
	} {
		if got := toFQDN(c.name, c.zone); got != c.fqdn {
			t.Errorf("toFQDN(%q, %q) = %q, want %q", c.name, c.zone, got, c.fqdn)
		}
	}
	for _, c := range []struct{ name, zone, rel string }{
		{"web-01.example.test", "example.test", "web-01"},
		{"EXAMPLE.test.", "example.test", "@"},
		{"elsewhere.org", "example.test", "elsewhere.org"},
		{"notexample.test", "example.test", "notexample.test"},
	} {
		if got := toRelative(c.name, c.zone); got != c.rel {
			t.Errorf("toRelative(%q, %q) = %q, want %q", c.name, c.zone, got, c.rel)
		}
	}
}
