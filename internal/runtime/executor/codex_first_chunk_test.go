package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexBufferedFirstChunkFailover(t *testing.T) {
	for _, recoverSecond := range []bool{false, true} {
		t.Run(fmt.Sprintf("recover=%t", recoverSecond), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			var mu sync.Mutex
			var attempts []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				mu.Lock()
				attempts = append(attempts, r.Header.Get("Authorization"))
				n := len(attempts)
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_test\"}}\n\n")
				w.(http.Flusher).Flush()
				if n == 2 && recoverSecond {
					fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test\",\"status\":\"completed\",\"output\":[]}}\n\n")
					return
				}
				select {
				case <-r.Context().Done():
				case <-ctx.Done():
				}
			}))
			defer upstream.Close()
			cfg, err := config.ParseConfigBytes([]byte("upstream:\n  codex:\n    stream-bootstrap-buffering: true\n    first-chunk-timeout-seconds: 1\n"))
			if err != nil || !cfg.Codex.StreamBootstrapBuffering || cfg.Codex.FirstChunkBudget() != time.Second {
				t.Fatalf("invalid Codex test config: %v", err)
			}
			m := auth.NewManager(nil, nil, nil)
			m.SetConfig(cfg)
			m.SetRetryConfig(3, 30*time.Second, 0)
			m.RegisterExecutor(NewCodexExecutor(cfg))
			const model = "gpt-5.4"
			for _, id := range []string{"test-first-a", "test-first-b", "test-first-c"} {
				registry.GetGlobalRegistry().RegisterClient(id, "codex", []*registry.ModelInfo{{ID: model}})
				defer registry.GetGlobalRegistry().UnregisterClient(id)
				_, err := m.Register(auth.WithSkipPersist(ctx), &auth.Auth{ID: id, Provider: "codex", Status: auth.StatusActive, Attributes: map[string]string{"api_key": id, "base_url": upstream.URL}})
				if err != nil {
					t.Fatal(err)
				}
			}
			res, err := m.ExecuteStream(ctx, []string{"codex"}, executor.Request{Model: model, Payload: []byte(`{"model":"gpt-5.4","input":"hello"}`)}, executor.Options{Stream: true, SourceFormat: translator.FormatOpenAIResponse})
			var data strings.Builder
			if res != nil {
				for chunk := range res.Chunks {
					if chunk.Err != nil {
						err = chunk.Err
					}
					data.Write(chunk.Payload)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if ctx.Err() != nil || len(attempts) != 2 || attempts[0] == attempts[1] {
				t.Fatalf("attempts=%v err=%v output=%s", attempts, err, data.String())
			}
			if recoverSecond {
				if err != nil || !strings.Contains(data.String(), "response.completed") || strings.Count(data.String(), "response.created") != 1 {
					t.Fatalf("output=%s err=%v", data.String(), err)
				}
			} else if err == nil || data.Len() != 0 {
				t.Fatalf("output=%s err=%v", data.String(), err)
			}
		})
	}
}
