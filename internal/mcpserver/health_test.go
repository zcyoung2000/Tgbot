package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestHealthStoreProbeHealthyUnhealthyTimeoutAndCacheInvalidation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test installs shell/python fake stdio MCP servers")
	}
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	healthyScript := filepath.Join(root, "ok_mcp.py")
	okCode := `#!/usr/bin/env python3
import json, sys
for line in sys.stdin:
    req = json.loads(line)
    m = req.get("method")
    rid = req.get("id")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"protocolVersion":"2024-11-05","capabilities":{}}}), flush=True)
    elif m == "tools/list":
        print(json.dumps({"jsonrpc":"2.0","id":rid,"result":{"tools":[{"name":"a"},{"name":"b"}]}}), flush=True)
`
	if err := os.WriteFile(healthyScript, []byte(okCode), 0o700); err != nil {
		t.Fatal(err)
	}
	hangScript := filepath.Join(root, "hang_mcp.py")
	if err := os.WriteFile(hangScript, []byte("#!/usr/bin/env python3\nimport time\ntime.sleep(5)\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	hs := NewHealthStore(dataDir)
	hs.probeTimeout = 1500 * time.Millisecond
	hs.nowFn = func() time.Time { return now }

	servers := []Server{
		{Name: "ok", Command: healthyScript},
		{Name: "missing", Command: "/nonexistent/mcp-bin"},
	}
	active, newlyIsolated, all := hs.EvaluateForTurn(context.Background(), servers)
	if len(active) != 1 || active[0].Name != "ok" {
		t.Fatalf("expected only 'ok' active, got %+v", active)
	}
	if len(newlyIsolated) != 1 || newlyIsolated[0].Name != "missing" {
		t.Fatalf("expected 'missing' newly isolated, got %+v", newlyIsolated)
	}
	if all["ok"].ToolCount != 2 || all["ok"].Status != HealthHealthy {
		t.Fatalf("unexpected ok health entry: %+v", all["ok"])
	}
	// Second call within TTL must not re-alert for 'missing'.
	_, newlyIsolated, _ = hs.EvaluateForTurn(context.Background(), servers)
	if len(newlyIsolated) != 0 {
		t.Fatalf("expected no duplicate alert, got %+v", newlyIsolated)
	}

	// Timeout isolation requires 3 consecutive timeouts.
	hangSrv := []Server{{Name: "hang", Command: hangScript}}
	for i := 1; i <= 3; i++ {
		now = now.Add(time.Hour) // bypass failed TTL
		act, iso, mapAll := hs.EvaluateForTurn(context.Background(), hangSrv)
		if i < 3 {
			if len(act) != 1 || len(iso) != 0 || mapAll["hang"].ConsecutiveTimeouts != i {
				t.Fatalf("timeout %d: act=%d iso=%d entry=%+v", i, len(act), len(iso), mapAll["hang"])
			}
		} else {
			if len(act) != 0 || len(iso) != 1 || !mapAll["hang"].Isolated {
				t.Fatalf("timeout 3 should isolate: act=%d iso=%d entry=%+v", len(act), len(iso), mapAll["hang"])
			}
		}
	}
}

func TestProbeHTTPAndSSEAndToolsExtraction(t *testing.T) {
	// HTTP streamable MCP server returning JSON + session id.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		method, _ := req["method"].(string)
		switch method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05"}}`))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "sess-1" {
				http.Error(w, "missing session id", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"search","description":"Search docs"},{"name":"fetch","description":"Fetch a page"}]}}`))
		}
	}))
	defer httpSrv.Close()

	hs := NewHealthStore(t.TempDir())
	entry := hs.ProbeOne(context.Background(), Server{Name: "remote-http", Transport: TransportHTTP, URL: httpSrv.URL})
	if entry.Status != HealthHealthy || entry.ToolCount != 2 || len(entry.Tools) != 2 || entry.Tools[0].Name != "search" {
		t.Fatalf("HTTP probe = %+v", entry)
	}

	// SSE MCP server streaming responses over GET while receiving POSTs.
	var mu sync.Mutex
	var sseCh chan string
	var sseSrv *httptest.Server
	sseSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			ch := make(chan string, 4)
			mu.Lock()
			sseCh = ch
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			fmt.Fprintf(w, "event: endpoint\ndata: %s/messages\n\n", sseSrv.URL)
			flusher.Flush()
			for {
				select {
				case msg := <-ch:
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
					flusher.Flush()
				case <-r.Context().Done():
					return
				}
			}
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		method, _ := req["method"].(string)
		mu.Lock()
		ch := sseCh
		mu.Unlock()
		if method == "initialize" {
			ch <- `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05"}}`
		} else if method == "tools/list" {
			ch <- `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"sse_tool","description":"Runs over SSE"}]}}`
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer sseSrv.Close()

	sseEntry := hs.ProbeOne(context.Background(), Server{Name: "remote-sse", Transport: TransportSSE, URL: sseSrv.URL})
	if sseEntry.Status != HealthHealthy || sseEntry.ToolCount != 1 || len(sseEntry.Tools) != 1 || sseEntry.Tools[0].Name != "sse_tool" {
		t.Fatalf("SSE probe = %+v", sseEntry)
	}
}
