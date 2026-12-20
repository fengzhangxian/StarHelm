package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type wave36ErrAfterReader struct {
	chunks [][]byte
	idx    int
	err    error
}

func (r *wave36ErrAfterReader) Read(p []byte) (int, error) {
	if r.idx < len(r.chunks) {
		n := copy(p, r.chunks[r.idx])
		if n < len(r.chunks[r.idx]) {
			r.chunks[r.idx] = r.chunks[r.idx][n:]
		} else {
			r.idx++
		}
		return n, nil
	}
	return 0, r.err
}

type wave36RepeatingSSEReader struct {
	line      []byte
	offset    int
	remaining int64
}

func (r *wave36RepeatingSSEReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	written := 0
	for written < len(p) {
		n := copy(p[written:], r.line[r.offset:])
		written += n
		r.offset += n
		if r.offset >= len(r.line) {
			r.offset = 0
		}
	}
	r.remaining -= int64(written)
	return written, nil
}

func TestWave36MCPSSETrailingProgressNotificationDoesNotClobberRPCResult(t *testing.T) {
	t.Run("DirectReadSSEDataIgnoresTrailingNotification", func(t *testing.T) {
		stream := strings.Join([]string{
			"event: message",
			`data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progress":10,"total":100}}`,
			"",
			"event: message",
			`data: {"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"rpc-ok"}]}}`,
			"",
			"event: message",
			`data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progress":100,"total":100}}`,
			"",
		}, "\n")

		raw, err := readSSEData(strings.NewReader(stream), 1)
		if err != nil {
			t.Fatalf("readSSEData failed: %v", err)
		}
		var resp rpcResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("unmarshal response: %v (raw=%q)", err, string(raw))
		}
		if resp.ID != 1 {
			t.Fatalf("expected id=1, got %d (raw=%q)", resp.ID, string(raw))
		}
		if !strings.Contains(string(resp.Result), "rpc-ok") {
			t.Fatalf("expected rpc-ok in result, got %q", string(resp.Result))
		}
	})

	t.Run("DirectReadSSEDataPrefersMatchingIDOverOtherResponses", func(t *testing.T) {
		stream := strings.Join([]string{
			`data: {"jsonrpc":"2.0","id":99,"result":{"other":true}}`,
			"",
			`data: {"jsonrpc":"2.0","id":1,"result":{"target":true}}`,
			"",
			`data: {"jsonrpc":"2.0","id":100,"result":{"later":true}}`,
			"",
			`data: {"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info","data":"done"}}`,
			"",
		}, "\n")

		raw, err := readSSEData(strings.NewReader(stream), 1)
		if err != nil {
			t.Fatalf("readSSEData failed: %v", err)
		}
		if !strings.Contains(string(raw), `"target":true`) {
			t.Fatalf("expected id=1 response, got %q", string(raw))
		}
	})

	t.Run("EndToEndCallToolOverSSEWithTrailingProgress", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpcRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode rpc request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if req.Method == "initialize" {
				fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"protocolVersion\":\"2025-03-26\"}}\n\n", req.ID)
				return
			}
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"hello-sse\"}]}}\n\n", req.ID)
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":100}}\n\n")
		}))
		defer srv.Close()

		client := NewMCPClient(srv.URL, "tok_w36_sse_progress", 5*time.Second)
		out, err := client.CallTool(context.Background(), "search_workitems", map[string]any{})
		if err != nil {
			t.Fatalf("CallTool failed: %v", err)
		}
		if out != "hello-sse" {
			t.Fatalf("expected hello-sse, got %q", out)
		}
	})
}

func TestWave36MCPSSEMultiLineDataJSONParsesCleanly(t *testing.T) {
	stream := strings.Join([]string{
		": keepalive comment",
		"event: message",
		"data: {",
		`data:   "jsonrpc": "2.0",`,
		`data:   "id": 7,`,
		`data:   "result": {`,
		`data:     "content": [{"type": "text", "text": "line1\nline2"}]`,
		"data:   }",
		"data: }",
		"",
	}, "\n")

	raw, err := readSSEData(strings.NewReader(stream), 7)
	if err != nil {
		t.Fatalf("readSSEData multi-line failed: %v", err)
	}
	var resp rpcResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal multi-line json: %v (raw=%q)", err, string(raw))
	}
	if resp.ID != 7 {
		t.Fatalf("expected id=7, got %d", resp.ID)
	}
	if !strings.Contains(string(resp.Result), `line1\nline2`) {
		t.Fatalf("unexpected multi-line result: %q", string(resp.Result))
	}

	// Also verify multi-line event flushed at EOF without a trailing blank line.
	eofStream := strings.Join([]string{
		"data: {",
		`data: "jsonrpc":"2.0",`,
		`data: "id":8,`,
		`data: "result":{"eof":true}`,
		"data: }",
	}, "\n")
	rawEOF, err := readSSEData(strings.NewReader(eofStream), 8)
	if err != nil {
		t.Fatalf("readSSEData EOF flush failed: %v", err)
	}
	if !strings.Contains(string(rawEOF), `"eof":true`) {
		t.Fatalf("expected eof payload, got %q", string(rawEOF))
	}
}

func TestWave36MCPSSEMidStreamReaderErrorPropagates(t *testing.T) {
	t.Run("UnexpectedEOFPropagates", func(t *testing.T) {
		r := &wave36ErrAfterReader{
			chunks: [][]byte{
				[]byte("event: message\n"),
				[]byte(`data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progress":50}}` + "\n\n"),
				[]byte("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"res"),
			},
			err: io.ErrUnexpectedEOF,
		}
		_, err := readSSEData(r, 1)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF to propagate, got: %v", err)
		}
		if !isTransientMCPTransportErr(err) {
			t.Fatalf("expected propagated error to satisfy isTransientMCPTransportErr: %v", err)
		}
	})

	t.Run("ConnectionResetPropagates", func(t *testing.T) {
		resetErr := errors.New("read tcp 10.0.0.1:443: connection reset by peer")
		r := &wave36ErrAfterReader{
			chunks: [][]byte{[]byte("event: message\ndata: ")},
			err:    resetErr,
		}
		_, err := readSSEData(r, 1)
		if !errors.Is(err, resetErr) {
			t.Fatalf("expected resetErr to propagate, got: %v", err)
		}
		if !isTransientMCPTransportErr(err) {
			t.Fatalf("expected connection reset to satisfy isTransientMCPTransportErr: %v", err)
		}
	})

	t.Run("ReadOnlyCallToolRetriesAfterMidStreamSSEAbort", func(t *testing.T) {
		var toolAttempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpcRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Method == "initialize" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"protocolVersion": "2025-03-26"},
				})
				return
			}
			if toolAttempts.Add(1) == 1 {
				// Write SSE headers and partial body, then abruptly close the raw TCP connection.
				hj, ok := w.(http.Hijacker)
				if !ok {
					t.Errorf("ResponseWriter does not support Hijacker")
					return
				}
				conn, rw, err := hj.Hijack()
				if err != nil {
					t.Errorf("Hijack failed: %v", err)
					return
				}
				_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n10\r\ndata: {\"partial\"\r\n")
				_ = rw.Flush()
				_ = conn.Close()
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"recovered\"}]}}\n\n", req.ID)
		}))
		defer srv.Close()

		client := NewMCPClient(srv.URL, "tok_w36_sse_retry", 5*time.Second)
		out, err := client.CallTool(context.Background(), "search_projects", map[string]any{})
		if err != nil {
			t.Fatalf("expected retry recovery after mid-stream SSE drop, got: %v", err)
		}
		if out != "recovered" || toolAttempts.Load() != 2 {
			t.Fatalf("expected out=recovered with 2 attempts, got out=%q attempts=%d", out, toolAttempts.Load())
		}
	})
}

func TestWave36MCPSSEExceeding8MiBFailsWithBoundedLimitError(t *testing.T) {
	t.Run("MultiLineOver8MiB", func(t *testing.T) {
		r := &wave36RepeatingSSEReader{
			line:      []byte(": padding line for sse bounded limit check 0123456789abcdef\n"),
			remaining: maxMCPSSEBytes + 4096,
		}
		_, err := readSSEData(r, 1)
		if err == nil || !strings.Contains(err.Error(), "exceeded 8 MiB limit") {
			t.Fatalf("expected 8 MiB limit error, got: %v", err)
		}
	})

	t.Run("SingleLineOver8MiB", func(t *testing.T) {
		var buf bytes.Buffer
		buf.Grow(maxMCPSSEBytes + 128)
		buf.WriteString("data: ")
		buf.Write(bytes.Repeat([]byte("a"), maxMCPSSEBytes+64))
		_, err := readSSEData(&buf, 1)
		if err == nil || !strings.Contains(err.Error(), "exceeded 8 MiB limit") {
			t.Fatalf("expected 8 MiB limit error on oversized single line, got: %v", err)
		}
	})

	t.Run("EndToEndHTTPBoundedAt8MiB", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpcRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Method == "initialize" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"protocolVersion": "2025-03-26"},
				})
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			chunk := bytes.Repeat([]byte(": 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abc\n"), 128)
			total := 0
			for total < maxMCPSSEBytes+65536 {
				n, err := w.Write(chunk)
				total += n
				if err != nil {
					return
				}
			}
		}))
		defer srv.Close()

		client := NewMCPClient(srv.URL, "tok_w36_sse_limit", 10*time.Second)
		_, err := client.CallTool(context.Background(), "search_projects", map[string]any{})
		if err == nil || !strings.Contains(err.Error(), "exceeded 8 MiB limit") {
			t.Fatalf("expected bounded 8 MiB limit error over HTTP, got: %v", err)
		}
	})
}
