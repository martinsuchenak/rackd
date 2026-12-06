package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// maxBulkItems is the most items one bulk request may carry.
const maxBulkItems = 100

var (
	errTooManyItems = fmt.Errorf("maximum %d items allowed in bulk operations", maxBulkItems)
	errNotAnArray   = errors.New("request body must be a JSON array")
)

// decodeBoundedArray decodes a JSON array of at most max elements, stopping
// as soon as it reads one more. The body size cap alone doesn't bound the
// work: a 1 MiB body of empty objects decodes into hundreds of thousands of
// structs, so the count is checked per element rather than after the whole
// array is in memory.
func decodeBoundedArray[T any](r io.Reader, max int) ([]T, error) {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return nil, nil // null, as json.Decode into a slice accepts
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, errNotAnArray
	}
	var items []T
	for dec.More() {
		if len(items) == max {
			return nil, errTooManyItems
		}
		var item T
		if err := dec.Decode(&item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if _, err := dec.Token(); err != nil { // the closing ]
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the JSON array")
	}
	return items, nil
}

// decodeBulk decodes a bulk request's array body, writing the error response
// and returning false when it is invalid or too long.
func decodeBulk[T any](h *Handler, w http.ResponseWriter, r *http.Request) ([]T, bool) {
	items, err := decodeBoundedArray[T](r.Body, maxBulkItems)
	switch {
	case errors.Is(err, errTooManyItems):
		h.badRequest(w, "Maximum 100 items allowed in bulk operations")
		return nil, false
	case err != nil:
		h.invalidJSON(w)
		return nil, false
	}
	return items, true
}

// MaxMCPBatchCalls is the most calls one MCP JSON-RPC batch may carry; real
// clients send a handful.
const MaxMCPBatchCalls = 32

// LimitMCPBatch refuses a JSON-RPC batch of more than MaxMCPBatchCalls calls
// before the MCP library runs it. The library executes every call in a batch
// and bounds neither the count nor the combined response, so a 1 MiB body of
// cheap calls could make it build a response nearly a hundred times larger.
// Wrap it inside LimitBody, which caps what is read here.
func LimitMCPBatch(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Body == nil {
			next(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeJSONRPCError(w, http.StatusRequestEntityTooLarge, "request body too large")
			} else {
				writeJSONRPCError(w, http.StatusBadRequest, "could not read the request body")
			}
			return
		}
		if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
			_, err := decodeBoundedArray[json.RawMessage](bytes.NewReader(trimmed), MaxMCPBatchCalls)
			if errors.Is(err, errTooManyItems) {
				writeJSONRPCError(w, http.StatusBadRequest, fmt.Sprintf("a batch may hold at most %d calls", MaxMCPBatchCalls))
				return
			}
			// Other malformed batches are the library's to report.
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next(w, r)
	}
}

// writeJSONRPCError writes a JSON-RPC 2.0 Invalid Request error.
func writeJSONRPCError(w http.ResponseWriter, status int, details string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      nil,
		"error": map[string]any{
			"code":    -32600,
			"message": "Invalid Request",
			"data":    map[string]string{"details": details},
		},
	})
}
