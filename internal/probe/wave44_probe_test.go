package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWave44PingMCPSSEErrorDetection(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		wantErrSub  string
	}{
		{
			name:        "single_line_sse_rpc_error",
			contentType: "text/event-stream",
			body:        "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-32001,\"message\":\"Unauthorized\"}}\n\n",
			wantErrSub:  "RPC -32001: Unauthorized",
		},
		{
			name:        "multi_line_sse_rpc_error",
			contentType: "text/event-stream; charset=utf-8",
			body: "event: message\r\n" +
				"id: 1\r\n" +
				"data: {\"jsonrpc\":\"2.0\",\"id\":1,\r\n" +
				"data:\"error\":{\"code\":-32001,\"message\":\"Unauthorized\"}}\r\n" +
				"\r\n" +
				"event: message\r\n" +
				"data: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"ok\":true}}\r\n\r\n",
			wantErrSub: "RPC -32001: Unauthorized",
		},
		{
			name:        "sse_data_fallback_without_event_stream_header",
			contentType: "text/plain",
			body:        ": keepalive\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-32001,\"message\":\"Unauthorized\"}}\n",
			wantErrSub:  "RPC -32001: Unauthorized",
		},
		{
			name:        "single_line_sse_result_ok",
			contentType: "text/event-stream",
			body:        "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":\"2025-03-26\"}}\n\n",
			wantErrSub:  "",
		},
		{
			name:        "multi_line_sse_result_ok",
			contentType: "text/event-stream",
			body: ": ping\n\n" +
				"event: message\n" +
				"data: {\"jsonrpc\":\"2.0\",\n" +
				"data: \"id\":1,\"result\":{\"ok\":true}}\n\n",
			wantErrSub: "",
		},
		{
			name:        "plain_json_rpc_error",
			contentType: "application/json",
			body:        `{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"Unauthorized"}}`,
			wantErrSub:  "RPC -32001: Unauthorized",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			pr := New()
			pr.httpClient = srv.Client()

			err := pr.pingMCP(context.Background(), srv.URL, "test-bearer", "")
			if tc.wantErrSub == "" {
				if err != nil {
					t.Fatalf("pingMCP returned unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("pingMCP returned nil, want error containing %q", tc.wantErrSub)
			}
			if !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("pingMCP error = %q, want substring %q", err.Error(), tc.wantErrSub)
			}
		})
	}
}
