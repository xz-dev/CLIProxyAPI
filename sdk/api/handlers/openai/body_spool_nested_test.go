package openai

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool/bodyspooltest"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Keep the skeleton at dispatch, like the covered Codex executor.
type nestedSpoolCapture342 struct {
	*responsesMultiAgentCaptureExecutor
}

func (nestedSpoolCapture342) SplicesBodySpool() bool { return true }

func TestNestedURLFirstDenial342(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const text = "reject-here"
	url := `d\u0061ta:image/png;x=1\u003bbase64\u002c` + strings.Repeat("QUJD", 16384) + `QUJ\u0044`
	for _, tc := range []struct{ name, path, pattern string }{
		{"chat", "/v1/chat/completions", `{"model":"@","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"#"}},{"type":"text","text":"reject-here"},{"type":"image_url","image_url":{"url":"#"}}]}]}`},
		{"responses", "/v1/responses", `{"model":"@","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"#"},{"type":"input_text","text":"reject-here"},{"type":"input_image","image_url":"#"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &responsesMultiAgentCaptureExecutor{}
			responses, model := newResponsesMultiAgentTestHandler(t, exec)
			responses.AuthManager.RegisterExecutor(&nestedSpoolCapture342{exec})
			handle := responses.Responses
			if tc.name == "chat" {
				handle = NewOpenAIAPIHandler(responses.BaseAPIHandler).ChatCompletions
			}
			raw := []byte(strings.ReplaceAll(strings.Replace(tc.pattern, "@", model, 1), "#", url))
			sk, sp, err := bodyspool.Ingest(bytes.NewReader(raw), bodyspool.Options{Dir: dir, Hop: bodyspool.Hop})
			if err != nil {
				t.Fatal(err)
			}
			if err := sp.Close(); err != nil {
				t.Fatal(err)
			}
			at := bytes.Index(sk, []byte(text))
			if sp.Blobs() != 2 || at < 0 || len(sk) > 1024 {
				t.Fatal("missing nested images or inline separator")
			}
			cut := bytes.Index(raw, []byte(text)) + len(text)
			for _, trial := range []struct {
				name  string
				limit int
			}{
				{"before_second_image", at + len(text) - 1}, {"one_short", len(sk) - 1}, {"exact", len(sk)},
			} {
				t.Run(trial.name, func(t *testing.T) {
					rt, err := bodyspool.NewRuntime(config.BodySpoolConfig{Enabled: true, Dir: dir, CgroupDir: bodyspooltest.CgroupDir(t), DiskReserveBytes: 1, InlineLimitBytes: int64(trial.limit)}, nil)
					if err != nil {
						t.Fatal(err)
					}
					sr := rt.NewRequest("", true)
					defer sr.Close()
					// Keep the second image in a separate read, independent of bufio read-ahead.
					tail := bytes.NewReader(raw[cut:])
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, tc.path, io.MultiReader(bytes.NewReader(raw[:cut]), tail))
					c.Request.ContentLength = int64(len(raw))
					c.Request.Header.Set("Content-Type", "application/json")
					c.Set(bodyspool.GinKey, sr)
					before := len(exec.Payloads())
					handle(c)
					payloads := exec.Payloads()
					calls := len(payloads) - before
					if trial.name == "exact" {
						if rec.Code != http.StatusOK || calls != 1 || sr.Spool().Blobs() != 2 || !sr.Spool().Has(payloads[before]) {
							t.Fatalf("exact limit: status=%d calls=%d blobs=%d", rec.Code, calls, sr.Spool().Blobs())
						}
						return
					}
					if rec.Code != http.StatusRequestEntityTooLarge || calls != 0 || sr.Spool() != nil {
						t.Fatalf("refusal: status=%d calls=%d", rec.Code, calls)
					}
					detail := ojson.GetBytesNoCopy(rec.Body.Bytes(), "error")
					if detail.Get("code").String() != "request_too_large" || detail.Get("hop").String() != bodyspool.Hop || detail.Get("limit_bytes").Int() != int64(trial.limit) {
						t.Fatal("wrong inline refusal envelope")
					}
					if trial.name == "before_second_image" && tail.Len() != len(raw)-cut {
						t.Fatal("read past the first inline refusal into the next image")
					}
				})
			}
		})
	}
}
