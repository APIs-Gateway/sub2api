//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// GPT-6.2 Sol / Astra 与 GPT-6.3 Astra 支持，同步自上游 Wei-Shaw/sub2api #8906 / #9376
// （6107cf174、41e965a28 及其后续修复）。fork 没有 Ultrafast、reasoning-effort 策略与
// 上游 Codex 模型目录，上游 openai_gpt62_test.go / openai_gpt63_test.go 中对应部分不在此列。

var gpt62And63Models = []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.3-astra"}

func TestGPT62And63IdentityEffortAndSampling(t *testing.T) {
	for _, base := range gpt62And63Models {
		require.Contains(t, openai.DefaultModelIDs(), base)
		for _, suffix := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact", "2026-12-11"} {
			model := "openai/" + strings.ToUpper(base) + "-" + suffix
			require.Equal(t, base, normalizeKnownOpenAICodexModel(model), model)
			require.Equal(t, base, normalizeCodexModel(model), "forwarded model and billed model must agree: "+model)
			require.Equal(t, base, NormalizeOpenAICompatRequestedModel(model), model)
			require.Equal(t, base, ModelFamily(model), model)
			require.True(t, isOpenAIGPT6Model(model), model)
			require.True(t, shouldAutoInjectPromptCacheKeyForCompat(model), model)
			require.True(t, openai.RequiresResponsesForToolCalls(model), model)
			require.False(t, openai.IsGPT61SolModelSpelling(model), model)
			require.False(t, openai.IsGPT61TerraModelSpelling(model), model)
			require.False(t, isOpenAIGPT6AstraModel(model), model)
		}
		// max 原样保留；none / minimal 与 6.1 Sol 一样被拒绝。
		require.Equal(t, "max", normalizeOpenAIReasoningEffortForModel("max", base))
		for _, effort := range []string{"none", "minimal"} {
			for _, body := range []string{
				`{"reasoning":{"effort":"` + effort + `"}}`,
				`{"reasoning_effort":"` + effort + `"}`,
				`{"output_config":{"effort":"` + effort + `"}}`,
				`{"model":"` + base + `-` + effort + `"}`,
			} {
				require.ErrorContains(t, validateGPT61SolCompatRequest([]byte(body), base), "does not support reasoning effort", body)
			}
			require.ErrorContains(t, validateGPT61SolCompatRequest([]byte(`{"thinking":{"type":"disabled"}}`), base), "does not support reasoning effort")
			_, err := apicompat.ChatCompletionsToResponses(&apicompat.ChatCompletionsRequest{Model: base, ReasoningEffort: effort})
			require.ErrorContains(t, err, base+" does not support reasoning effort")
			_, err = apicompat.AnthropicToResponses(&apicompat.AnthropicRequest{Model: base, OutputConfig: &apicompat.AnthropicOutputConfig{Effort: effort}})
			require.ErrorContains(t, err, base+" does not support reasoning effort")
		}

		sampling := 0.7
		for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
			req := &apicompat.AnthropicRequest{Model: base + "-" + effort, Temperature: &sampling, TopP: &sampling}
			applyOpenAICompatModelNormalization(req)
			require.Equal(t, base, req.Model)
			require.Equal(t, effort, req.OutputConfig.Effort)
			converted, err := apicompat.AnthropicToResponses(req)
			require.NoError(t, err)
			require.Equal(t, effort, converted.Reasoning.Effort, "Anthropic max must stay max, not xhigh")
			require.Nil(t, converted.Temperature)
			require.Nil(t, converted.TopP)
			require.NoError(t, validateGPT61SolCompatRequest([]byte(`{"reasoning":{"effort":"`+effort+`"}}`), base))
		}
		// 日期快照 / compact 后缀不当作 effort 写进 output_config。
		for _, model := range []string{base + "-openai-compact", base + "-2026-12-11"} {
			req := &apicompat.AnthropicRequest{Model: model}
			applyOpenAICompatModelNormalization(req)
			if req.OutputConfig != nil {
				require.Empty(t, req.OutputConfig.Effort, model)
			}
		}
		// 显式 output_config.effort 优先于模型后缀。
		explicit := &apicompat.AnthropicRequest{Model: base + "-max", OutputConfig: &apicompat.AnthropicOutputConfig{Effort: "low"}}
		applyOpenAICompatModelNormalization(explicit)
		require.Equal(t, "low", explicit.OutputConfig.Effort)

		body, changed, err := normalizeGPT6ResponsesSampling([]byte(`{"temperature":0.7,"top_p":0.9,"logprobs":true,"top_logprobs":3,"include":["reasoning.encrypted_content","message.output_text.logprobs"]}`), base)
		require.NoError(t, err)
		require.True(t, changed)
		require.JSONEq(t, `{"include":["reasoning.encrypted_content"]}`, string(body))
		// reasoning.effort=none 保留采样参数（与 GPT-6 Sol/Luna 一致）。
		kept, changed, err := normalizeGPT6ResponsesSampling([]byte(`{"temperature":0.7,"reasoning":{"effort":"none"}}`), base)
		require.NoError(t, err)
		require.False(t, changed)
		require.JSONEq(t, `{"temperature":0.7,"reasoning":{"effort":"none"}}`, string(kept))

		_, ok := apiKeyCodexModelsWithoutResponsesLite[base]
		require.True(t, ok, base)
		require.NotEmpty(t, openai.CodexBaseInstructionsForModel(base))
	}
}

func TestGPT62And63DoesNotMatchOtherModels(t *testing.T) {
	for _, model := range []string{
		"gpt-6.2", "gpt-6.3", "gpt-6.2-foo", "gpt-6.2-sol-preview", "gpt-6.2-astra-law", "gpt-6.2-solitude",
		"gpt-6.3-sol", "gpt-6.3-foo", "gpt-6.3-astra-preview", "gpt-6.3-astra-ultra", "gpt-6.3-astra-persistent", "gpt-6.3-astra-2026",
		"gpt-6.2-terra", "gpt-6.1-astra",
	} {
		require.Empty(t, openAIGPT62Or63BaseModel(model), model)
		require.Empty(t, normalizeKnownOpenAICodexModel(model), model)
		require.Empty(t, ModelFamily(model), model)
		require.False(t, openai.RequiresResponsesForToolCalls(model), model)
		require.False(t, isOpenAIGPT6Model(model), model)
		require.NoError(t, validateGPT61SolCompatRequest([]byte(`{"reasoning_effort":"none"}`), model), model)
	}
	// 邻近型号不受影响。
	require.Equal(t, "gpt-6.1-sol", normalizeKnownOpenAICodexModel("gpt-6.1-sol-max"))
	require.Equal(t, "gpt-6.1-terra", normalizeKnownOpenAICodexModel("gpt-6.1-terra"))
	require.Equal(t, "gpt-6-astra", normalizeKnownOpenAICodexModel("gpt-6"))
	require.Equal(t, "gpt-6-sol", normalizeKnownOpenAICodexModel("gpt-6-sol"))
	require.Error(t, validateGPT61SolCompatRequest([]byte(`{"reasoning_effort":"none"}`), "gpt-6.1-sol"))
	require.NoError(t, validateGPT61SolCompatRequest([]byte(`{"reasoning_effort":"none"}`), "gpt-6.1-terra"))
	require.NoError(t, validateGPT61SolCompatRequest([]byte(`{"reasoning_effort":"none"}`), "gpt-6-sol"))
}

func TestGPT62And63FallbackPricing(t *testing.T) {
	want := map[string]struct{ in, out, cacheWrite, cacheRead float64 }{
		"gpt-6.2-sol":   {2e-6, 10e-6, 2.5e-6, 0.1e-6},
		"gpt-6.2-astra": {8e-6, 40e-6, 10e-6, 0.4e-6},
		"gpt-6.3-astra": {8e-6, 40e-6, 10e-6, 0.4e-6},
	}
	sources := map[string]*BillingService{
		"billing_fallback": newTestBillingService(),
		"pricing_fallback": NewBillingService(&config.Config{}, &PricingService{pricingData: map[string]*LiteLLMModelPricing{}}),
		// 目录只有邻近型号时，不得被基础版本号（gpt-6 / gpt-6.1）截走。
		"catalog_with_neighbours": NewBillingService(&config.Config{}, &PricingService{pricingData: map[string]*LiteLLMModelPricing{
			"gpt-6":   {InputCostPerToken: 10e-6, OutputCostPerToken: 50e-6},
			"gpt-6.2": {InputCostPerToken: 9e-6, OutputCostPerToken: 49e-6},
			"gpt-6.3": {InputCostPerToken: 9e-6, OutputCostPerToken: 49e-6},
		}}),
	}
	for name, svc := range sources {
		for base, w := range want {
			for _, model := range []string{base, "openai/" + base + "-max", strings.ReplaceAll(base, "-", "_"), base + "-openai-compact", base + "-2026-12-11"} {
				pricing, err := svc.GetModelPricing(model)
				require.NoError(t, err, name+"/"+model)
				require.InDelta(t, w.in, pricing.InputPricePerToken, 1e-15, name+"/"+model)
				require.InDelta(t, w.in*2, pricing.InputPricePerTokenPriority, 1e-15, name+"/"+model)
				require.InDelta(t, w.out, pricing.OutputPricePerToken, 1e-15, name+"/"+model)
				require.InDelta(t, w.out*2, pricing.OutputPricePerTokenPriority, 1e-15, name+"/"+model)
				require.InDelta(t, w.cacheWrite, pricing.CacheCreationPricePerToken, 1e-15, name+"/"+model)
				require.InDelta(t, w.cacheRead, pricing.CacheReadPricePerToken, 1e-15, name+"/"+model)
				require.Equal(t, 272_000, pricing.LongContextInputThreshold, name+"/"+model)
				require.InDelta(t, 2.0, pricing.LongContextInputMultiplier, 1e-12, name+"/"+model)
				require.InDelta(t, 1.5, pricing.LongContextOutputMultiplier, 1e-12, name+"/"+model)
			}
		}
		// 未知后缀不得按 6.2 / 6.3 计价（按 gpt-6 Astra 之类回退也不能是 8/40）。
		for _, model := range []string{"gpt-6.3-astra-preview", "gpt-6.2-sol-preview"} {
			if pricing, err := svc.GetModelPricing(model); err == nil && pricing != nil {
				require.NotEqual(t, 40e-6, pricing.OutputPricePerToken, name+"/"+model)
			}
		}
	}
	// 共享的 6.1 Sol 兜底价不被 6.2 Sol 的拷贝牵连。
	svc := newTestBillingService()
	require.NotSame(t, svc.fallbackPrices["gpt-6.1-sol"], svc.fallbackPrices["gpt-6.2-sol"])
	require.NotSame(t, svc.fallbackPrices["gpt-6.2-astra"], svc.fallbackPrices["gpt-6.3-astra"])
}

func TestGPT62And63CostWithServiceTier(t *testing.T) {
	svc := newTestBillingService()
	for _, tc := range []struct {
		model string
		unit  float64
	}{{"gpt-6.2-sol", 2e-6}, {"gpt-6.2-astra", 8e-6}, {"gpt-6.3-astra", 8e-6}} {
		tokens := UsageTokens{InputTokens: 100, OutputTokens: 50, CacheCreationTokens: 40, CacheReadTokens: 20}
		for _, c := range []struct {
			tier  string
			ratio float64
		}{{"", 1}, {"priority", 2}} {
			cost, err := svc.CalculateCostWithServiceTier(tc.model, tokens, 1.0, c.tier)
			require.NoError(t, err, tc.model)
			require.InDelta(t, 100*tc.unit*c.ratio, cost.InputCost, 1e-12, tc.model+c.tier)
			require.InDelta(t, 50*tc.unit*5*c.ratio, cost.OutputCost, 1e-12, tc.model+c.tier)
			require.InDelta(t, 40*tc.unit*1.25*c.ratio, cost.CacheCreationCost, 1e-12, tc.model+c.tier)
			require.InDelta(t, 20*tc.unit*0.05*c.ratio, cost.CacheReadCost, 1e-12, tc.model+c.tier)
		}
		// 272K 以内按基础价，超过后输入 2 倍、输出 1.5 倍。
		cost, err := svc.CalculateCostWithServiceTier(tc.model, UsageTokens{InputTokens: 272000, OutputTokens: 50}, 1.0, "")
		require.NoError(t, err)
		require.InDelta(t, 272000*tc.unit, cost.InputCost, 1e-12)
		cost, err = svc.CalculateCostWithServiceTier(tc.model, UsageTokens{InputTokens: 272001, OutputTokens: 50}, 1.0, "")
		require.NoError(t, err)
		require.InDelta(t, 272001*tc.unit*2, cost.InputCost, 1e-12)
		require.InDelta(t, 50*tc.unit*5*1.5, cost.OutputCost, 1e-12)
	}
}

func TestGPT62And63DynamicPricingLookup(t *testing.T) {
	entries := map[string]*LiteLLMModelPricing{}
	for _, base := range gpt62And63Models {
		entries[base] = &LiteLLMModelPricing{InputCostPerToken: 1}
	}
	entries["gpt-6.1-sol"] = &LiteLLMModelPricing{InputCostPerToken: 2}
	svc := &PricingService{pricingData: entries}
	for _, base := range gpt62And63Models {
		for _, model := range []string{base, base + "-max", "openai/" + base + "-openai-compact", strings.ToUpper(strings.ReplaceAll(base, "-", "_")), base + "-2026-12-11"} {
			require.Same(t, entries[base], svc.GetModelPricing(model), model)
		}
		require.Equal(t, base, normalizeModelNameForPricing("openai/"+base+"-high"))
	}
	require.Same(t, entries["gpt-6.1-sol"], svc.GetModelPricing("gpt-6.1-sol-max"))

	empty := &PricingService{pricingData: map[string]*LiteLLMModelPricing{}}
	require.Same(t, openAIGPT61SolFallbackPricing, empty.matchOpenAIModel("gpt-6.2-sol-high"))
	require.Same(t, openAIGPT62AstraFallbackPricing, empty.matchOpenAIModel("gpt-6.2-astra"))
	require.Same(t, openAIGPT62AstraFallbackPricing, empty.matchOpenAIModel("gpt-6.3-astra-max"))
	require.NotSame(t, openAIGPT62AstraFallbackPricing, empty.matchOpenAIModel("gpt-6.1-sol"))
}

// 内置回退价格表（backend/resources/model-pricing）里 6.2 / 6.3 的价格必须与上游一致。
func TestGPT62And63BundledCatalogPricing(t *testing.T) {
	data, err := (&PricingService{}).parsePricingData(loadBundledPricingJSONForTest(t))
	require.NoError(t, err)
	want := map[string]struct{ in, out, cacheRead float64 }{
		"gpt-6.2-sol":   {2e-6, 10e-6, 0.1e-6},
		"gpt-6.2-astra": {8e-6, 40e-6, 0.4e-6},
		"gpt-6.3-astra": {8e-6, 40e-6, 0.4e-6},
	}
	for model, w := range want {
		entry, ok := data[model]
		require.True(t, ok, model)
		require.InDelta(t, w.in, entry.InputCostPerToken, 1e-15, model)
		require.InDelta(t, w.out, entry.OutputCostPerToken, 1e-15, model)
		require.InDelta(t, w.cacheRead, entry.CacheReadInputTokenCost, 1e-15, model)
		require.InDelta(t, 2*w.in, entry.InputCostPerTokenPriority, 1e-15, model)
		svc := NewBillingService(&config.Config{}, &PricingService{pricingData: data})
		pricing, err := svc.GetModelPricing(model + "-max")
		require.NoError(t, err, model)
		require.InDelta(t, w.in, pricing.InputPricePerToken, 1e-15, model)
		require.InDelta(t, w.out, pricing.OutputPricePerToken, 1e-15, model)
	}
}

func loadBundledPricingJSONForTest(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "resources", "model-pricing", "model_prices_and_context_window.json"))
	require.NoError(t, err)
	return raw
}

func TestGPT62And63ChatFallbackRejectsTools(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, base := range gpt62And63Models {
		account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public": base}}}
		newCtx := func(path, body string) (*gin.Context, *httptest.ResponseRecorder) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			return c, rec
		}
		body := `{"model":"public","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"lookup"}}]}`
		c, rec := newCtx("/v1/chat/completions", body)
		_, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, []byte(body), "")
		require.ErrorContains(t, err, base+" requires Responses")
		require.Equal(t, http.StatusBadRequest, rec.Code)
	}
}

func TestGPT62And63CompatHTTPRejectsDisabledReasoning(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, model := range gpt62And63Models {
		for _, protocol := range []string{"chat", "responses", "messages"} {
			for _, effort := range []string{"none", "minimal"} {
				t.Run(model+"/"+protocol+"/"+effort, func(t *testing.T) {
					var body string
					switch protocol {
					case "chat":
						body = `{"model":"public","reasoning_effort":"` + effort + `","messages":[{"role":"user","content":"hi"}]}`
					case "responses":
						body = `{"model":"public","reasoning":{"effort":"` + effort + `"},"input":"hi"}`
					case "messages":
						body = `{"model":"public","output_config":{"effort":"` + effort + `"},"messages":[{"role":"user","content":"hi"}],"max_tokens":100}`
					}
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, strings.NewReader(body))
					account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public": model}}}
					svc := &OpenAIGatewayService{cfg: &config.Config{}}
					var err error
					switch protocol {
					case "chat":
						_, err = svc.forwardAsRawChatCompletions(context.Background(), c, account, []byte(body), "")
					case "responses":
						_, err = svc.forwardResponsesViaRawChatCompletions(context.Background(), c, account, []byte(body))
					case "messages":
						_, err = svc.forwardAnthropicViaRawChatCompletions(context.Background(), c, account, []byte(body), "")
					}
					require.ErrorContains(t, err, "does not support reasoning effort")
					require.Equal(t, http.StatusBadRequest, recorder.Code)
				})
			}
		}
	}
}

// 映射后的上游型号是 6.2 / 6.3 时，直转 Chat 与 Responses→Chat 回退都要清掉采样参数。
func TestGPT62And63ChatPathsDropSamplingAfterMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, model := range gpt62And63Models {
		account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"api_key":       "sk-test",
			"base_url":      "https://api.example.invalid",
			"model_mapping": map[string]any{"public": model},
		}}
		run := func(path, body string, call func(svc *OpenAIGatewayService, c *gin.Context) error) map[string]any {
			captured := &httpUpstreamRecorder{err: errors.New("capture outbound request")}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: captured}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			require.Error(t, call(svc, c))
			var outbound map[string]any
			require.NoError(t, json.Unmarshal(captured.lastBody, &outbound), model+" "+path)
			return outbound
		}

		chatBody := `{"model":"public","messages":[{"role":"user","content":"hi"}],"temperature":0.3,"top_p":0.8,"reasoning_effort":"max"}`
		out := run("/v1/chat/completions", chatBody, func(svc *OpenAIGatewayService, c *gin.Context) error {
			_, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, []byte(chatBody), "")
			return err
		})
		require.Equal(t, model, out["model"])
		require.Equal(t, "max", out["reasoning_effort"])
		require.NotContains(t, out, "temperature")
		require.NotContains(t, out, "top_p")

		respBody := `{"model":"public","input":"hi","temperature":0.3,"top_p":0.8,"reasoning":{"effort":"max"}}`
		out = run("/v1/responses", respBody, func(svc *OpenAIGatewayService, c *gin.Context) error {
			_, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), c, account, []byte(respBody))
			return err
		})
		require.Equal(t, model, out["model"])
		require.NotContains(t, out, "temperature")
		require.NotContains(t, out, "top_p")

		msgBody := `{"model":"public","max_tokens":100,"temperature":0.3,"top_p":0.8,"output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`
		out = run("/v1/messages", msgBody, func(svc *OpenAIGatewayService, c *gin.Context) error {
			_, err := svc.forwardAnthropicViaRawChatCompletions(context.Background(), c, account, []byte(msgBody), "")
			return err
		})
		require.Equal(t, model, out["model"])
		require.NotContains(t, out, "temperature")
		require.NotContains(t, out, "top_p")
	}
}

func TestGPT62And63ResponsesRequiredMessageUsesCanonicalModel(t *testing.T) {
	require.EqualError(t, errResponsesRequiredForTools("openai/gpt-6.2-sol-max"), "gpt-6.2-sol requires Responses for tool calls; this account only supports Chat Completions")
	require.EqualError(t, errResponsesRequiredForTools("gpt-6.3-astra-2026-12-11"), "gpt-6.3-astra requires Responses for tool calls; this account only supports Chat Completions")
}

func TestGPT62And63CodexInstructions(t *testing.T) {
	for _, base := range gpt62And63Models {
		instructions := openai.CodexBaseInstructionsForModel(base)
		require.True(t, strings.HasPrefix(instructions, "You are Codex, an agent based on GPT-6"), base)
		require.Equal(t, instructions, openai.CodexBaseInstructionsForModel("openai/"+base+"-max"), base)
	}
	// 6.3 与 6.2 的官方 prompt 不同，不能互相串用。
	require.NotEqual(t, openai.CodexBaseInstructionsForModel("gpt-6.3-astra"), openai.CodexBaseInstructionsForModel("gpt-6.2-astra"))
}
