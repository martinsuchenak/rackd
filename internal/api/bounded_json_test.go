package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeBoundedArray(t *testing.T) {
	type item struct {
		Name string `json:"name"`
	}
	for _, tc := range []struct {
		name    string
		body    string
		want    int
		wantErr error
		anyErr  bool
	}{
		{name: "empty", body: `[]`, want: 0},
		{name: "null", body: `null`, want: 0},
		{name: "at the limit", body: "[" + strings.Repeat(`{"name":"a"},`, 2) + `{"name":"a"}]`, want: 3},
		{name: "trailing whitespace", body: "[{}]\n", want: 1},
		{name: "over the limit", body: "[" + strings.Repeat(`{},`, 3) + `{}]`, wantErr: errTooManyItems},
		{name: "object", body: `{"name":"a"}`, wantErr: errNotAnArray},
		{name: "unterminated", body: `[{}`, anyErr: true},
		{name: "bad element", body: `[{"name":1}]`, anyErr: true},
		{name: "trailing data", body: `[{}] []`, anyErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeBoundedArray[item](strings.NewReader(tc.body), 3)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			case tc.anyErr:
				if err == nil {
					t.Fatalf("decoded %d items, want an error", len(got))
				}
			default:
				if err != nil || len(got) != tc.want {
					t.Fatalf("got %d items, %v; want %d", len(got), err, tc.want)
				}
			}
		})
	}
}

// The limit stops decoding at the first extra element: a huge array is
// refused without reading the rest of it.
func TestDecodeBoundedArrayStopsEarly(t *testing.T) {
	r := &countingReader{r: strings.NewReader("[" + strings.Repeat(`{},`, 200000) + `{}]`)}
	if _, err := decodeBoundedArray[struct{}](r, maxBulkItems); !errors.Is(err, errTooManyItems) {
		t.Fatalf("err = %v, want errTooManyItems", err)
	}
	if r.n > 64<<10 {
		t.Errorf("read %d bytes before refusing; want it to stop near the limit", r.n)
	}
}

type countingReader struct {
	r interface{ Read([]byte) (int, error) }
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestLimitMCPBatch(t *testing.T) {
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	batch := func(n int) string { return "[" + strings.TrimSuffix(strings.Repeat(call+",", n), ",") + "]" }
	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int // 0: passed to the MCP handler
	}{
		{name: "single call", body: call},
		{name: "small batch", body: " \n" + batch(2)},
		{name: "batch at the limit", body: batch(MaxMCPBatchCalls)},
		{name: "batch over the limit", body: batch(MaxMCPBatchCalls + 1), wantStatus: http.StatusBadRequest},
		{name: "huge batch", body: batch(15000), wantStatus: http.StatusBadRequest},
		{name: "body over the size cap", body: batch(30000), wantStatus: http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			h := LimitBody(LimitMCPBatch(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				got = string(b)
				w.WriteHeader(http.StatusOK)
			}))
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(tc.body)))
			if tc.wantStatus == 0 {
				if rec.Code != http.StatusOK || got != tc.body {
					t.Fatalf("status %d, handler saw %d of %d bytes; want the request passed on intact", rec.Code, len(got), len(tc.body))
				}
				return
			}
			if rec.Code != tc.wantStatus || got != "" {
				t.Fatalf("status %d (handler ran: %v); want %d without running it", rec.Code, got != "", tc.wantStatus)
			}
			if !strings.Contains(rec.Body.String(), `"code":-32600`) {
				t.Errorf("body %s; want a JSON-RPC Invalid Request error", rec.Body.String())
			}
		})
	}
}
