package auth

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexFirstChunkBudget(t *testing.T) {
	for _, scenario := range []string{"headers", "silent", "long-stream", "disabled", "other-provider", "failover", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				provider := "codex"
				if scenario == "other-provider" {
					provider = "other"
				}
				m := NewManager(nil, nil, nil)
				cfg := &config.Config{}
				if scenario != "disabled" {
					cfg.Codex.FirstChunkTimeoutSeconds = 120
				}
				m.SetConfig(cfg)
				m.SetRetryConfig(0, 0, 0)
				model := "first-chunk-" + scenario
				registerIssue8873Auth(t, m, provider, model, "one")
				if scenario == "failover" {
					registerIssue8873Auth(t, m, provider, model, "two")
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if scenario == "canceled" {
					time.AfterFunc(time.Second, cancel)
				}
				exec := &issue8873Executor{provider: provider, streamFn: func(attempt context.Context, _ *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options, n int32) (*cliproxyexecutor.StreamResult, error) {
					if scenario == "headers" || scenario == "canceled" || scenario == "failover" && n == 1 {
						<-attempt.Done()
						return nil, attempt.Err()
					}
					ch := make(chan cliproxyexecutor.StreamChunk)
					go func() {
						defer close(ch)
						ch <- cliproxyexecutor.StreamChunk{}
						if scenario == "silent" {
							<-attempt.Done()
							return
						}
						if scenario == "long-stream" {
							ch <- cliproxyexecutor.StreamChunk{Payload: []byte("first")}
						}
						if scenario != "failover" {
							time.Sleep(10 * time.Minute)
						}
						select {
						case ch <- cliproxyexecutor.StreamChunk{Payload: []byte("last")}:
						case <-attempt.Done():
						}
					}()
					return &cliproxyexecutor.StreamResult{Chunks: ch}, nil
				}}
				m.RegisterExecutor(exec)
				start := time.Now()
				data, err := collectStreamResult(m.ExecuteStream(ctx, []string{provider}, cliproxyexecutor.Request{Model: model}, cliproxyexecutor.Options{Stream: true}))
				switch scenario {
				case "headers", "silent":
					if statusCodeFromError(err) != http.StatusGatewayTimeout || time.Since(start) != 120*time.Second {
						t.Fatalf("got %v after %v", err, time.Since(start))
					}
				case "canceled":
					if err != context.Canceled {
						t.Fatalf("got %v", err)
					}
				default:
					want := "last"
					if scenario == "long-stream" {
						want = "firstlast"
					}
					if err != nil || string(data) != want {
						t.Fatalf("got %q, %v", data, err)
					}
					if scenario == "failover" && exec.calls.Load() != 2 {
						t.Fatalf("calls = %d", exec.calls.Load())
					}
				}
			})
		})
	}
}
