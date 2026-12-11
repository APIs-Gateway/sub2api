package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const agentContextMissingCallIDMessage = "function_call_output requires call_id on HTTP requests"

type agentContextHTTPResult struct {
	status       int
	body         string
	upstreamBody []byte
	upstreamHits int
}

// runOpenAIResponsesAgentContextCase drives POST /openai/v1/responses through the
// real handler and gateway service against a stubbed HTTP upstream, and returns
// the response together with the body that was forwarded upstream.
func runOpenAIResponsesAgentContextCase(t *testing.T, requestBody string) agentContextHTTPResult {
	t.Helper()
	gin.SetMode(gin.TestMode)

	var (
		mu     sync.Mutex
		result agentContextHTTPResult
	)
	httpUpstream := openAIHandlerHTTPUpstreamStub{
		do: func(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
			raw, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			mu.Lock()
			result.upstreamHits++
			result.upstreamBody = raw
			mu.Unlock()
			body := `{"id":"resp_agent_ctx","object":"response","model":"gpt-5.1","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		},
	}

	groupID := int64(4301)
	account := service.Account{
		ID:          9951,
		Name:        "openai-agent-context-http",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://api.openai.example",
		},
		Extra: map[string]any{
			openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses),
		},
	}

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true

	accountRepo := &openAIWSUsageHandlerAccountRepoStub{account: account}
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil, nil)
	defer billingCacheSvc.Stop()
	gatewaySvc := service.NewOpenAIGatewayService(
		accountRepo,
		usageRepo,
		nil,
		nil,
		nil,
		nil,
		nil,
		cfg,
		nil,
		nil,
		service.NewBillingService(cfg, nil),
		nil,
		billingCacheSvc,
		httpUpstream,
		&service.DeferredService{},
		nil, // grokTokenProvider
		nil,
		nil,
		nil,
		nil,
		nil,
		nil, // userPlatformQuotaRepo
		nil, // stableStore
		nil, // groupRepo
	)

	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(ctx context.Context, userID int64, maxConcurrency int, requestID string) (bool, error) {
			return true, nil
		},
		acquireAccountSlotFn: func(ctx context.Context, accountID int64, maxConcurrency int, requestID string) (bool, error) {
			return true, nil
		},
	}
	h := &OpenAIGatewayHandler{
		gatewayService:      gatewaySvc,
		billingCacheService: billingCacheSvc,
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
	}

	apiKey := &service.APIKey{
		ID:      1804,
		GroupID: &groupID,
		User:    &service.User{ID: 1704, Status: service.StatusActive},
		Group: &service.Group{
			ID:             groupID,
			Platform:       service.PlatformOpenAI,
			Status:         service.StatusActive,
			RateMultiplier: 1,
		},
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
	})
	router.POST("/openai/v1/responses", h.Responses)

	req := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", strings.NewReader(requestBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	mu.Lock()
	defer mu.Unlock()
	result.status = rec.Code
	result.body = rec.Body.String()
	return result
}

func agentContextRequest(t *testing.T, items ...any) string {
	t.Helper()
	return string(pageContextRequest(t, items...))
}

// Codex Desktop injects browser_tabs and similar context as a call_id-less agent
// function_call_output with no paired function_call. It must reach upstream as a
// user message instead of being rejected with the missing-call_id 400.
func TestOpenAIResponses_AgentContextOutputWithoutCallIDForwardedAsUserMessage(t *testing.T) {
	tabs := `{"tabs":[{"title":"Docs","url":"https://example.com"}]}`
	body := agentContextRequest(t,
		map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "first question"}}},
		map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "first answer"}}},
		pageContextItem("browser_tabs", tabs),
		map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "continue"}}},
	)
	body = strings.Replace(body, `"model":"gpt-5"`, `"model":"gpt-5.1","stream":false`, 1)

	got := runOpenAIResponsesAgentContextCase(t, body)

	require.Equal(t, http.StatusOK, got.status, got.body)
	require.NotContains(t, got.body, agentContextMissingCallIDMessage)
	require.Equal(t, 1, got.upstreamHits)

	input := gjson.GetBytes(got.upstreamBody, "input")
	require.True(t, input.IsArray(), string(got.upstreamBody))
	items := input.Array()
	require.Len(t, items, 4, string(got.upstreamBody))
	for _, item := range items {
		require.NotEqual(t, "function_call_output", item.Get("type").String(), string(got.upstreamBody))
		require.False(t, item.Get("call_id").Exists(), "no call_id may be fabricated: %s", string(got.upstreamBody))
	}
	ctxItem := items[2]
	require.Equal(t, "message", ctxItem.Get("type").String())
	require.Equal(t, "user", ctxItem.Get("role").String())
	require.Equal(t, "input_text", ctxItem.Get("content.0.type").String())
	require.Equal(t, "<external_browser_tabs>"+tabs+"</external_browser_tabs>", ctxItem.Get("content.0.text").String())
	// Neighbouring items keep their order.
	require.Equal(t, "first question", items[0].Get("content.0.text").String())
	require.Equal(t, "continue", items[3].Get("content.0.text").String())
}

// A tool result that carries a real call_id and a paired function_call is not
// context: it must be forwarded untouched even when agent context is present.
func TestOpenAIResponses_PairedFunctionCallOutputUnaffectedByAgentContextNormalization(t *testing.T) {
	call := map[string]any{"type": "function_call", "call_id": "call_pair_1", "name": "shell", "arguments": `{"cmd":"ls"}`}
	output := map[string]any{"type": "function_call_output", "call_id": "call_pair_1", "output": "a.txt"}

	t.Run("paired call only", func(t *testing.T) {
		body := strings.Replace(agentContextRequest(t, call, output), `"model":"gpt-5"`, `"model":"gpt-5.1","stream":false`, 1)

		got := runOpenAIResponsesAgentContextCase(t, body)

		require.Equal(t, http.StatusOK, got.status, got.body)
		require.Equal(t, 1, got.upstreamHits)
		items := gjson.GetBytes(got.upstreamBody, "input").Array()
		require.Len(t, items, 2, string(got.upstreamBody))
		require.Equal(t, "function_call", items[0].Get("type").String())
		require.Equal(t, "call_pair_1", items[0].Get("call_id").String())
		require.Equal(t, "function_call_output", items[1].Get("type").String())
		require.Equal(t, "call_pair_1", items[1].Get("call_id").String())
		require.Equal(t, "a.txt", items[1].Get("output").String())
	})

	t.Run("paired call mixed with agent context", func(t *testing.T) {
		body := strings.Replace(agentContextRequest(t, pageContextItem("browser_tabs", "tabs"), call, output), `"model":"gpt-5"`, `"model":"gpt-5.1","stream":false`, 1)

		got := runOpenAIResponsesAgentContextCase(t, body)

		require.Equal(t, http.StatusOK, got.status, got.body)
		require.Equal(t, 1, got.upstreamHits)
		items := gjson.GetBytes(got.upstreamBody, "input").Array()
		require.Len(t, items, 3, string(got.upstreamBody))
		require.Equal(t, "message", items[0].Get("type").String())
		require.Equal(t, "user", items[0].Get("role").String())
		require.Equal(t, "<external_browser_tabs>tabs</external_browser_tabs>", items[0].Get("content.0.text").String())
		require.Equal(t, "function_call", items[1].Get("type").String())
		require.Equal(t, "function_call_output", items[2].Get("type").String())
		require.Equal(t, "call_pair_1", items[2].Get("call_id").String())
	})
}

// Only the agent namespace is treated as context: an ordinary tool output with
// no call_id and no tool call context is still rejected before reaching upstream.
func TestOpenAIResponses_NonAgentFunctionCallOutputWithoutCallIDStillRejected(t *testing.T) {
	item := map[string]any{"type": "function_call_output", "name": "read_file", "output": "body"}
	body := strings.Replace(agentContextRequest(t, item), `"model":"gpt-5"`, `"model":"gpt-5.1","stream":false`, 1)

	got := runOpenAIResponsesAgentContextCase(t, body)

	require.Equal(t, http.StatusBadRequest, got.status, got.body)
	require.Contains(t, got.body, agentContextMissingCallIDMessage)
	require.Zero(t, got.upstreamHits)
}
