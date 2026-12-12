package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// openaiCCRawAllowedHeaders 是 CC 直转路径专用的客户端 header 透传白名单。
//
// **关键**：不能复用 openaiAllowedHeaders——后者含 Codex 客户端专属 header
// （originator / session_id / x-codex-turn-state / x-codex-turn-metadata / conversation_id），
// 这些在 ChatGPT OAuth 上游是必需的，但透传给 DeepSeek/Kimi/GLM 等第三方
// OpenAI 兼容上游会造成：
//   - 完全忽略（多数友好厂商）——隐性污染上游统计
//   - 400 "unknown parameter"（严格上游）——可见错误
//
// 这里仅放行通用 HTTP header；content-type / authorization / accept 由上下文
// 显式设置，不依赖透传。
//
// 参见决策记录：
// pensieve/short-term/maxims/dont-reuse-shared-headers-whitelist-across-different-upstream-trust-domains
var openaiCCRawAllowedHeaders = map[string]bool{
	"accept-language": true,
	"user-agent":      true,
}

// forwardAsRawChatCompletions 直转客户端的 Chat Completions 请求到上游
// `{base_url}/v1/chat/completions`，**不**做 CC↔Responses 协议转换。
//
// 适用场景：account.type=apikey && 上游已被探测确认不支持 /v1/responses 端点，覆盖
// 两类账号：
//   - account.platform=openai（如 DeepSeek/Kimi/GLM/Qwen 等第三方 OpenAI 兼容上游）
//   - account.platform=grok（xAI 的 /v1/responses 仅 OAuth 走 forwardGrokResponses；
//     APIKey 账号没有对应的 Responses 端点，Chat Completions 请求必然经这条直转路径，
//     凭证需按 platform 分流读取，见下方「5. Build upstream request」）
//
// 与 ForwardAsChatCompletions 的关键差异：
//
//   - 不调用 apicompat.ChatCompletionsToResponses，body 仅做模型 ID 改写
//   - 上游 URL 拼到 /v1/chat/completions 而非 /v1/responses
//   - 流式响应 SSE 直接透传给客户端（上游 chunk 已是 CC 格式）
//   - 非流式响应 JSON 直接透传，仅按需提取 usage
//   - 不应用 codex OAuth transform（APIKey 路径无 OAuth）
//   - 不注入 prompt_cache_key（OAuth 专属机制）
//
// 调用入口：openai_gateway_chat_completions.go::ForwardAsChatCompletions
// 在函数顶部按 openai_compat.ShouldUseResponsesAPI 分流。
func (s *OpenAIGatewayService) forwardAsRawChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	return s.forwardAsRawChatCompletionsFromStart(ctx, c, account, body, defaultMappedModel, time.Now())
}

// A proven conversion rejection and its raw recovery share one attempt clock.
// Direct raw requests retain their existing start time at this entry point.
func (s *OpenAIGatewayService) forwardAsRawChatCompletionsFromStart(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	if err := rejectAmbiguousGatewayModel(c, body); err != nil {
		return nil, err
	}
	// 1. Parse minimal fields needed for routing/billing
	originalModel := gjson.GetBytes(body, "model").String()
	if originalModel == "" {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, fmt.Errorf("missing model in request")
	}
	clientStream := gjson.GetBytes(body, "stream").Bool()

	// 2. Resolve model mapping (same as ForwardAsChatCompletions)
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	if err := validateGPT61SolCompatRequest(body, upstreamModel); err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	if openai.RequiresResponsesForToolCalls(upstreamModel) && (len(gjson.GetBytes(body, "tools").Array()) > 0 || len(gjson.GetBytes(body, "functions").Array()) > 0) {
		err := errResponsesRequiredForTools(upstreamModel)
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	reasoningEffort := extractOpenAIReasoningEffortFromBody(body, upstreamModel, billingModel, originalModel)
	// 国产模型默认 effort 补充：需要 mappedModel 判定，推迟到 billingModel 算出之后。
	reasoningEffort = ApplyThinkingEnabledFallback(reasoningEffort, body, billingModel)

	// 3. Rewrite model in body (no protocol conversion)
	upstreamBody := body
	if upstreamModel != originalModel {
		upstreamBody = ReplaceModelInBody(body, upstreamModel)
	}
	if normalizedBody, normalized := normalizeGLMOpenAIReasoningEffortForRawChatBody(upstreamBody, upstreamModel); normalized {
		upstreamBody = normalizedBody
	}

	// GPT-6.2 / GPT-6.3 推理时拒绝采样参数；直转 Chat 不经过 Responses 转换，这里显式清理
	// （同步自上游 bbd68808c）。
	if openAIGPT62Or63BaseModel(upstreamModel) != "" {
		normalized, _, samplingErr := normalizeGPT6ResponsesSampling(upstreamBody, upstreamModel)
		if samplingErr != nil {
			return nil, samplingErr
		}
		upstreamBody = normalized
	}

	// 4. Apply OpenAI fast policy on the CC body
	updatedBody, policyErr := s.applyOpenAIFastPolicyToBody(ctx, account, upstreamModel, upstreamBody)
	if policyErr != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(policyErr, &blocked) {
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
			writeChatCompletionsError(c, http.StatusForbidden, "permission_error", blocked.Message)
		}
		return nil, policyErr
	}
	upstreamBody = updatedBody
	// API Key accounts without Responses support use this direct Chat path.
	// Apply the same model-aware compatibility rule before forwarding to GPT.
	upstreamBody, _ = sanitizeGPTPromptCacheHints(upstreamBody, upstreamModel)
	if account.Platform == PlatformGrok {
		strippedBody, stripErr := stripRedundantGrokChatViewImageTool(upstreamBody)
		if stripErr != nil {
			return nil, fmt.Errorf("strip redundant Grok Chat view_image tool: %w", stripErr)
		}
		upstreamBody, stripErr = sanitizeGrokUnsupportedFields(strippedBody)
		if stripErr != nil {
			return nil, fmt.Errorf("sanitize Grok unsupported fields: %w", stripErr)
		}
		upstreamBody, stripErr = sanitizeGrokRawChatCompatFields(upstreamBody)
		if stripErr != nil {
			return nil, fmt.Errorf("sanitize Grok raw Chat fields: %w", stripErr)
		}
	}
	if clientStream {
		var usageErr error
		upstreamBody, usageErr = ensureOpenAIChatStreamUsage(upstreamBody)
		if usageErr != nil {
			return nil, fmt.Errorf("enable stream usage: %w", usageErr)
		}
	}

	logger.L().Debug("openai chat_completions raw: forwarding without protocol conversion",
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", clientStream),
	)

	// 5. Build upstream request
	//
	// account.Type 在这里恒为 AccountTypeAPIKey（本函数只服务 APIKey 账号，见函数
	// 顶部注释）。GetOpenAIApiKey()/GetOpenAIBaseURL() 内部按 Platform==PlatformOpenAI
	// 硬门控，对 Platform==PlatformGrok 恒返回空字符串——必须走 s.GetAccessToken
	// （其 AccountTypeAPIKey+PlatformGrok 分支读 GetCredential("api_key")，与
	// forwardGrokResponses 共用同一个中心化 token resolver）+ account.GetGrokBaseURL()
	// 取凭证，否则 Grok+APIKey 账号一旦被路由到这条直转路径就会必然因凭证为空失败。
	// 详见 issue #796。
	apiKey, _, err := s.GetAccessToken(ctx, account)
	if err != nil || apiKey == "" {
		return nil, fmt.Errorf("account %d missing api_key", account.ID)
	}
	baseURL := account.GetOpenAIBaseURL()
	if account.Platform == PlatformGrok {
		baseURL = account.GetGrokBaseURL()
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com"
	}
	validatedURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base_url: %w", err)
	}
	targetURL := buildOpenAIChatCompletionsURL(validatedURL)
	// Strict Chat providers reject the developer role; adapt per selected
	// destination without mutating the body a failover retry would reuse.
	upstreamBody, err = normalizeStrictChatDeveloperRoles(account, targetURL, upstreamBody)
	if err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	upstreamBody = ensureDeepSeekChatReasoningPlaceholders(targetURL, upstreamBody)
	// Use the tier in the final outbound body. The Fast policy may have removed
	// or replaced the client's requested tier before this point.
	serviceTier := extractOpenAIServiceTierFromBody(upstreamBody)

	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	upstreamReq, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, targetURL, bytes.NewReader(upstreamBody))
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}
	upstreamReq = upstreamReq.WithContext(WithHTTPUpstreamProfile(upstreamReq.Context(), HTTPUpstreamProfileOpenAI))
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Authorization", "Bearer "+apiKey)
	if clientStream {
		upstreamReq.Header.Set("Accept", "text/event-stream")
	} else {
		upstreamReq.Header.Set("Accept", "application/json")
	}

	// 透传白名单中的客户端 header。详见 openaiCCRawAllowedHeaders 的设计说明。
	for key, values := range c.Request.Header {
		lowerKey := strings.ToLower(key)
		if openaiCCRawAllowedHeaders[lowerKey] {
			for _, v := range values {
				upstreamReq.Header.Add(key, v)
			}
		}
	}
	customUA := account.GetOpenAIUserAgent()
	if customUA != "" {
		upstreamReq.Header.Set("user-agent", customUA)
	}
	account.ApplyHeaderOverrides(upstreamReq.Header)

	// 6. Send request
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	if recovery, _ := c.Get(openAIStructuredInputRawFallbackKey); recovery == "pending" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := c.Request.Context().Err(); err != nil {
			return nil, err
		}
		c.Set(openAIStructuredInputRawFallbackKey, true)
	}
	recordUpstream429Attempt(account.ID)
	resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer func() { _ = resp.Body.Close() }()

	// 7. Handle error response with failover
	if resp.StatusCode >= 400 {
		respBody, proofReadErr := s.readUpstreamErrorBodyComplete(resp)
		_ = resp.Body.Close()
		resp.Body = &billingInflightProviderErrorBody{Reader: bytes.NewReader(respBody), readErr: proofReadErr}

		upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
		upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
		if account.Platform == PlatformGrok && isGrokContentPolicyRejection(resp.StatusCode, respBody) {
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
				UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: upstreamRequestIDFromHeader(resp.Header), Kind: "http_error", Message: upstreamMsg})
			return nil, s.writeGrokContentPolicyRejection(c, resp.StatusCode, upstreamMsg)
		}
		shouldFailover := s.shouldFailoverOpenAIUpstreamResponse(account, resp.StatusCode, upstreamMsg, respBody)
		var tempUnscheduled bool
		shouldFailover, tempUnscheduled = s.openAIPromoteTempUnscheduleFailover(ctx, c, account, resp.StatusCode, respBody, shouldFailover, upstreamModel)
		if shouldFailover {
			upstreamDetail := ""
			if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
				maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
				if maxBytes <= 0 {
					maxBytes = 2048
				}
				upstreamDetail = truncateString(string(respBody), maxBytes)
			}
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  upstreamRequestIDFromHeader(resp.Header),
				Kind:               "failover",
				Message:            upstreamMsg,
				Detail:             upstreamDetail,
			})
			markBillingInflightProviderRefusal(c, resp.StatusCode, respBody, proofReadErr)
			shouldDisable := tempUnscheduled
			if !tempUnscheduled {
				shouldDisable = s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, upstreamModel)
			}
			return nil, applyOpenAIPoolAvailabilityFailover(account, applyOpenAIRequestScopedCapacityFailover(account, &UpstreamFailoverError{
				StatusCode:             resp.StatusCode,
				ResponseBody:           respBody,
				RetryableOnSameAccount: openAIRetryableOnSameAccount(resp.StatusCode, upstreamMsg, respBody, !shouldDisable && account.IsPoolMode() && (account.IsPoolModeRetryableStatus(resp.StatusCode) || isOpenAITransientProcessingError(resp.StatusCode, upstreamMsg, respBody))),
			}, upstreamMsg, respBody), respBody)
		}
		return s.handleChatCompletionsErrorResponse(resp, c, account, billingModel)
	}

	// 8. Forward response
	if clientStream {
		return s.streamRawChatCompletions(c, resp, account, originalModel, billingModel, upstreamModel, reasoningEffort, serviceTier, startTime, len(body))
	}
	return s.bufferRawChatCompletions(c, resp, account, originalModel, billingModel, upstreamModel, reasoningEffort, serviceTier, startTime)
}

// streamRawChatCompletions 透传上游 CC SSE 流到客户端，并提取 usage（包括
// 末尾 [DONE] 之前的 chunk 中的 usage 字段，按 OpenAI CC 协议）。
//
// usage 字段仅在客户端请求 stream_options.include_usage=true 时出现于上游响应中。
// 网关会对上游强制打开 include_usage 以保证计费完整，并原样向下游透传 usage，
// 让级联代理或下游计费系统也能拿到完整用量。
func (s *OpenAIGatewayService) streamRawChatCompletions(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	reasoningEffort *string,
	serviceTier *string,
	startTime time.Time,
	requestBodyLen int,
) (*OpenAIForwardResult, error) {
	requestID := upstreamRequestIDFromHeader(resp.Header)

	headersWritten := false
	writeStreamHeaders := func() {
		if headersWritten {
			return
		}
		headersWritten = true
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		}
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		c.Writer.Header().Set("X-Accel-Buffering", "no")
		c.Writer.WriteHeader(http.StatusOK)
	}

	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)

	var usage OpenAIUsage
	var firstTokenMs *int
	clientDisconnected := false
	clientOutputStarted := false
	semanticOutputDelivered := false
	var outputBeforeError *bool
	pendingLines := make([]string, 0, 8)
	pendingSemanticEnd := make([]bool, 0, 8)
	pendingBytes := 0
	refusalDetector := newOpenAIChatSilentRefusalDetector(requestBodyLen)
	// 上游模型不一致只在首个带 model 的 chunk 上比对一次。
	upstreamModelChecked := false
	// 首个 data 行经过模型比对之前，注释行 / 空行（如中转站的 ": OPENROUTER PROCESSING"）
	// 先进 pendingLines 暂存，避免提前写响应头把 clientOutputStarted 置位、让拦截退化为观察模式。
	holdPreDataLines := true
	var terminal openAIRawStreamTerminalState
	var streamError error
	suppressOutput := false
	flushPending := func() {
		if clientDisconnected || clientOutputStarted {
			return
		}
		writeStreamHeaders()
		for i, pending := range pendingLines {
			n, err := c.Writer.WriteString(pending + "\n")
			if err != nil || n != len(pending)+1 {
				clientDisconnected = true
				break
			}
			if pendingSemanticEnd[i] {
				semanticOutputDelivered = true
			}
		}
		pendingLines = pendingLines[:0]
		pendingSemanticEnd = pendingSemanticEnd[:0]
		pendingBytes = 0
		clientOutputStarted = !clientDisconnected
		if !clientDisconnected {
			c.Writer.Flush()
		}
	}

	writeLine := func(line string, semanticEnd bool) {
		if clientDisconnected || suppressOutput {
			return
		}
		if !clientOutputStarted && (holdPreDataLines || !refusalDetector.ShouldReleaseClientOutput()) {
			pendingLines = append(pendingLines, line)
			pendingSemanticEnd = append(pendingSemanticEnd, semanticEnd)
			pendingBytes += len(line) + 1
			return
		}
		if !clientOutputStarted {
			flushPending()
			if clientDisconnected {
				return
			}
		}
		n, werr := c.Writer.WriteString(line + "\n")
		if werr == nil && n != len(line)+1 {
			werr = io.ErrShortWrite
		}
		if werr != nil {
			clientDisconnected = true
			logger.L().Debug("openai chat_completions raw: client disconnected, continuing to drain upstream for billing",
				zap.Error(werr),
				zap.String("request_id", requestID),
			)
			return
		}
		if semanticEnd {
			semanticOutputDelivered = true
		}
	}
	emitLateSilentRefusal := func() {
		message := s.recordOpenAIStreamUpstreamError(c, account, false, requestID, "http_error", nil, openAISilentRefusalUpstreamMessage)
		streamError = fmt.Errorf("upstream response failed: %s", message)
		if !clientDisconnected {
			writeStreamHeaders()
			if _, err := c.Writer.WriteString(buildChatStreamErrorSSE(openAISilentRefusalErrorCode, openAISilentRefusalClientMessage)); err == nil {
				c.Writer.Flush()
			} else {
				clientDisconnected = true
			}
		}
		suppressOutput = true
	}

	// Parse complete SSE frames before writing them. A legal event may contain
	// several data: lines; classifying each line separately misses its error.
	var frameLines []string
	var frameData []string
	var frameEvent string
	frameBytes := 0
	frameMetadataBytes := 0
	frameTooLarge := false
	processFrame := func() *UpstreamFailoverError {
		payload := strings.Join(frameData, "\n")
		frameSemantic := false
		// publicErrFrame 非 nil 时，本帧是上游的 error 帧：写给客户端的是固定英文形态，不是上游原文。
		var publicErrFrame []byte
		if len(frameData) > 0 && !frameTooLarge {
			payloadBytes := []byte(payload)
			frameDetector := newOpenAIChatSilentRefusalDetector(0)
			frameDetector.ObservePayload(payloadBytes)
			frameSemantic = frameDetector.HasSemanticOutput()
			payloadType := strings.TrimSpace(gjson.Get(payload, "type").String())
			isError := gjson.Get(payload, "error").IsObject() || payloadType == "response.failed" || frameEvent == "error" || frameEvent == "response.failed"
			if isError {
				// A failed frame can carry output that was never emitted as a chat chunk.
				frameSemantic = false
			}
			if isError && streamError == nil {
				beforeError := semanticOutputDelivered
				outputBeforeError = &beforeError
				message := extractOpenAISSEErrorMessage(payloadBytes)
				shouldFailover := openAIStreamErrorEventShouldFailover(payloadBytes, message)
				if payloadType == "response.failed" || frameEvent == "response.failed" {
					shouldFailover = openAIStreamFailedEventShouldFailover(payloadBytes, message)
				}
				if !shouldFailover && openAIPoolAvailabilityErrorForAccount(account, payloadBytes) {
					shouldFailover = true
				}
				if !clientOutputStarted && !clientDisconnected && shouldFailover {
					return s.newOpenAIStreamFailoverError(c, account, false, requestID, payloadBytes, message, resp.Header)
				}
				message = s.recordOpenAIStreamUpstreamError(c, account, false, requestID, "http_error", payloadBytes, message)
				streamError = fmt.Errorf("upstream response failed: %s", message)
				if pub := chatPublicErrorForStreamFailure(payloadBytes, message); pub.HTTPStatus > 0 {
					publicErrFrame = pub.JSONBody()
				}
				// Discard the pre-error role and metadata without dropping the error frame.
				if !clientOutputStarted {
					pendingLines = pendingLines[:0]
					pendingSemanticEnd = pendingSemanticEnd[:0]
					pendingBytes = 0
				}
				refusalDetector.sawError = true
			}
			refusalDetector.ObservePayload(payloadBytes)
			terminal.ObserveDataLine(strings.TrimSpace(payload))
			if strings.TrimSpace(payload) != "[DONE]" {
				usageOnlyChunk := isOpenAIChatUsageOnlyStreamChunk(payload)
				if u := extractCCStreamUsage(payload); u != nil {
					usage = *u
				}
				if firstTokenMs == nil && !usageOnlyChunk {
					elapsed := int(time.Since(startTime).Milliseconds())
					firstTokenMs = &elapsed
				}
				if !upstreamModelChecked && streamError == nil {
					if got := extractUpstreamResponseModel(payloadBytes); got != "" {
						upstreamModelChecked = true
						if ferr := s.checkUpstreamModelMismatch(c, account, requestID, resp.Header,
							sentModelForCheck(upstreamModel, originalModel), got, true, !clientOutputStarted, usage, originalModel); ferr != nil {
							return ferr
						}
					}
				}
			}
			holdPreDataLines = false
		}
		if strings.TrimSpace(payload) == "[DONE]" && clientOutputStarted && refusalDetector.IsSilentRefusal() && streamError == nil {
			emitLateSilentRefusal()
			return nil
		}
		if !frameTooLarge && !suppressOutput {
			if len(frameData) > 1 && gjson.Valid(payload) {
				// Re-emit a multi-line JSON frame as one data line so the model alias
				// and tool-call identity rewrites see the complete JSON value.
				var compact bytes.Buffer
				if err := json.Compact(&compact, []byte(payload)); err == nil {
					collapsed := make([]string, 0, len(frameLines))
					wroteData := false
					for _, line := range frameLines {
						if _, ok := extractOpenAISSEDataLine(line); ok {
							if !wroteData {
								collapsed = append(collapsed, "data: "+compact.String())
								wroteData = true
							}
							continue
						}
						collapsed = append(collapsed, line)
					}
					frameLines = collapsed
				}
			}
			// Enforce the pre-content budget at a complete frame boundary; never
			// release half an SSE event to the client.
			if !clientOutputStarted && (holdPreDataLines || !refusalDetector.ShouldReleaseClientOutput()) && pendingBytes+frameBytes >= openAIChatPreambleMaxBytes {
				if !upstreamModelChecked {
					message := fmt.Sprintf("chat stream preamble exceeded %d bytes before model validation", openAIChatPreambleMaxBytes)
					s.recordOpenAIStreamUpstreamError(c, account, false, requestID, "http_error", nil, message)
					streamError = errors.New(message)
					suppressOutput = true
					pendingLines = nil
					pendingSemanticEnd = nil
					pendingBytes = 0
					return nil
				}
				flushPending()
			}
			if publicErrFrame != nil {
				frameLines = replaceSSEFrameDataLines(frameLines, publicErrFrame)
			}
			for i, line := range frameLines {
				semanticEnd := frameSemantic && i == len(frameLines)-1 && line == ""
				line = stripEmptyChatToolCallIdentityFromSSELine(alignClientVisibleModelInSSELine(line, originalModel))
				writeLine(line, semanticEnd)
			}
			if streamError != nil {
				suppressOutput = true
			}
			if !clientDisconnected && clientOutputStarted {
				c.Writer.Flush()
			}
		}
		return nil
	}
	resetFrame := func() {
		frameLines = nil
		frameData = nil
		frameEvent = ""
		frameBytes = 0
		frameMetadataBytes = 0
		frameTooLarge = false
	}
	type rawScanEvent struct {
		line string
		err  error
	}
	lines := make(chan rawScanEvent, 16)
	done := make(chan struct{})
	go func() {
		defer close(lines)
		for scanner.Scan() {
			select {
			case lines <- rawScanEvent{line: scanner.Text()}:
			case <-done:
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case lines <- rawScanEvent{err: err}:
			case <-done:
			}
		}
	}()
	defer close(done)
	preambleTimer := time.NewTimer(openAIChatPreambleMaxWait)
	defer preambleTimer.Stop()
	preambleCh := preambleTimer.C
	var drainTimer *time.Timer
	var drainCh <-chan time.Time
	defer func() {
		if drainTimer != nil {
			drainTimer.Stop()
		}
	}()
	var scanErr error
	for {
		if streamError != nil && drainTimer == nil {
			drainTimer = time.NewTimer(openAIChatErrorDrainMaxWait)
			drainCh = drainTimer.C
			preambleCh = nil
		}
		select {
		case <-drainCh:
			// A broken upstream can stall after its error. Preserve usage already
			// received, then return the recorded error without holding the request.
			goto streamDone
		case <-preambleCh:
			if !clientOutputStarted && !clientDisconnected && streamError == nil {
				if upstreamModelChecked && len(pendingLines) > 0 {
					flushPending()
				} else {
					writeStreamHeaders()
					n, err := c.Writer.WriteString(":\n\n")
					if err != nil {
						clientDisconnected = true
					} else {
						addOpenAIStreamKeepaliveBytes(c, n)
						c.Writer.Flush()
						preambleTimer.Reset(openAIChatPreambleMaxWait)
					}
				}
			}
			if clientOutputStarted || clientDisconnected || streamError != nil {
				preambleCh = nil
			}
		case ev, ok := <-lines:
			if !ok {
				goto streamDone
			}
			if ev.err != nil {
				scanErr = ev.err
				goto streamDone
			}
			line := ev.line
			if frameTooLarge {
				if line == "" {
					resetFrame()
				}
				continue
			}
			frameLines = append(frameLines, line)
			frameBytes += len(line) + 1
			if data, ok := extractOpenAISSEDataLine(line); ok {
				frameData = append(frameData, data)
			} else if event, ok := extractOpenAISSEEventLine(line); ok {
				frameEvent = event
				frameMetadataBytes += len(line) + 1
			} else {
				terminal.ObserveNonDataLine(line)
				frameMetadataBytes += len(line) + 1
			}
			if line == "" {
				if ferr := processFrame(); ferr != nil {
					return nil, ferr
				}
				resetFrame()
				continue
			}
			// Reject an endless/oversized frame without exposing unvalidated data.
			// Keep draining later frames so usage still reaches billing.
			if !frameTooLarge && (frameMetadataBytes >= openAIChatMultiLineFrameMaxBytes || (len(frameData) > 1 && frameBytes >= openAIChatMultiLineFrameMaxBytes)) {
				frameTooLarge = true
				if streamError == nil {
					message := fmt.Sprintf("chat multiline SSE frame exceeded %d bytes", openAIChatMultiLineFrameMaxBytes)
					s.recordOpenAIStreamUpstreamError(c, account, false, requestID, "http_error", nil, message)
					streamError = errors.New(message)
				}
				suppressOutput = true
				frameLines = nil
				frameData = nil
			}
		}
	}
streamDone:
	// A scanner error or drain deadline can follow a complete JSON payload
	// without the final SSE blank line. Preserve its usage before returning.
	if len(frameLines) > 0 && !frameTooLarge {
		if ferr := processFrame(); ferr != nil {
			return nil, ferr
		}
	}

	resultWithUsage := func() *OpenAIForwardResult {
		partialOutputDelivered := semanticOutputDelivered
		if outputBeforeError != nil {
			partialOutputDelivered = *outputBeforeError
		}
		return &OpenAIForwardResult{
			RequestID:              requestID,
			Usage:                  usage,
			Model:                  originalModel,
			BillingModel:           billingModel,
			UpstreamModel:          upstreamModel,
			ReasoningEffort:        reasoningEffort,
			ServiceTier:            serviceTier,
			Stream:                 true,
			Duration:               time.Since(startTime),
			FirstTokenMs:           firstTokenMs,
			ClientDisconnect:       clientDisconnected,
			PartialOutputDelivered: partialOutputDelivered,
		}
	}
	if streamError != nil {
		return resultWithUsage(), streamError
	}

	if scanErr == nil {
		scanErr = scanner.Err()
	}
	if scanErr != nil && !errors.Is(scanErr, context.Canceled) && !errors.Is(scanErr, context.DeadlineExceeded) {
		logger.L().Warn("openai chat_completions raw: stream read error",
			zap.Error(scanErr),
			zap.String("request_id", requestID),
		)
	}

	// 客户端取消/断开后上游读失败与上游截断不可区分（取消会连带取消上游请求），
	// 沿用既有语义：按已收到的用量正常收尾计费，不判为上游故障。
	clientAborted := clientDisconnected ||
		errors.Is(scanErr, context.Canceled) ||
		errors.Is(scanErr, context.DeadlineExceeded)

	// 上游在任何终止信号之前结束：连接被 reset（scanErr != nil）或干净 EOF。
	// 两者都不能再记成功——此前统一返回 nil error，把上游截断伪装成
	// `HTTP 200 + usage 0/0`，客户端收到半截回答且 Ops 侧完全无感。
	if !clientAborted && terminal.IsTruncated(clientOutputStarted) {
		cause := scanErr
		if cause == nil {
			cause = ErrOpenAIUpstreamStreamTruncated
		}
		logger.L().Warn("openai chat_completions raw: upstream stream truncated before terminal chunk",
			zap.Error(cause),
			zap.String("request_id", requestID),
			zap.Int64("account_id", account.ID),
			zap.String("upstream_model", upstreamModel),
			zap.Bool("saw_sse_data", terminal.sawDataLine),
			zap.Bool("client_output_started", clientOutputStarted),
		)
		if !clientOutputStarted {
			// 响应头尚未提交：可以透明换号重试，客户端不会看到半截流。
			return nil, newOpenAIRawStreamTruncatedFailoverError(c, account, requestID, cause)
		}
		// 已写出语义字节：无法再 failover，改为带类型的上游错误。handler 会据此
		// 补发 SSE error 帧并把本次请求计入 SLA 失败。
		recordOpenAIRawStreamTruncation(c, account, requestID, cause, "http_error")
		return resultWithUsage(), newOpenAIUpstreamStreamReadError(cause)
	}
	if clientOutputStarted && refusalDetector.IsSilentRefusal() {
		emitLateSilentRefusal()
		return resultWithUsage(), streamError
	}

	if scanErr == nil && !clientDisconnected && !clientOutputStarted {
		if refusalDetector.IsSilentRefusal() {
			return nil, newOpenAISilentRefusalFailoverError(c, account, requestID)
		}
		if len(pendingLines) > 0 {
			flushPending()
		}
	}

	return resultWithUsage(), nil
}

// replaceSSEFrameDataLines 把一个 SSE 帧的所有 data 行换成单行 data: <payload>，
// event / id / 空行等其余行原样保留。
func replaceSSEFrameDataLines(frameLines []string, payload []byte) []string {
	out := make([]string, 0, len(frameLines))
	replaced := false
	for _, line := range frameLines {
		if _, ok := extractOpenAISSEDataLine(line); ok {
			if !replaced {
				out = append(out, "data: "+string(payload))
				replaced = true
			}
			continue
		}
		out = append(out, line)
	}
	return out
}

// ensureOpenAIChatStreamUsage 确保 raw Chat Completions 流式请求会让上游返回 usage。
// usage 也会继续向下游透传，支持级联代理和下游计费系统。
func ensureOpenAIChatStreamUsage(body []byte) ([]byte, error) {
	updated, err := sjson.SetBytes(body, "stream_options.include_usage", true)
	if err != nil {
		return body, err
	}
	return updated, nil
}

func isOpenAIChatUsageOnlyStreamChunk(payload string) bool {
	if strings.TrimSpace(payload) == "" {
		return false
	}
	if !gjson.Get(payload, "usage").Exists() {
		return false
	}
	choices := gjson.Get(payload, "choices")
	return choices.Exists() && choices.IsArray() && len(choices.Array()) == 0
}

// extractCCStreamUsage 从单个 CC 流式 chunk 的 payload 中提取 usage 字段。
// CC 协议中 usage 仅出现在末尾 chunk（且仅当 include_usage 生效时），
// 但上游可能在多个 chunk 中重复——总是用最新值。
func extractCCStreamUsage(payload string) *OpenAIUsage {
	usageResult := gjson.Get(payload, "usage")
	if !usageResult.Exists() || !usageResult.IsObject() {
		return nil
	}
	u, ok := openAIUsageFromGJSON(usageResult)
	if !ok {
		return nil
	}
	return &u
}

// bufferRawChatCompletions 透传上游 CC 非流式 JSON 响应。
func (s *OpenAIGatewayService) bufferRawChatCompletions(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	reasoningEffort *string,
	serviceTier *string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := upstreamRequestIDFromHeader(resp.Header)

	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		if !errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
			writeChatCompletionsError(c, http.StatusBadGateway, "api_error", "Failed to read upstream response")
		}
		return nil, fmt.Errorf("read upstream body: %w", err)
	}

	var usage OpenAIUsage
	if parsedUsage, ok := openAIUsageFromGJSON(gjson.GetBytes(respBody, "usage")); ok {
		usage = parsedUsage
	}

	responseModel := gjson.GetBytes(respBody, "model").String()
	// 上游模型不一致拦截：整包尚未写回客户端，直接按 failover 切号。
	if got := strings.TrimSpace(responseModel); got != "" {
		if ferr := s.checkUpstreamModelMismatch(c, account, requestID, resp.Header,
			sentModelForCheck(upstreamModel, originalModel), got, false, true, usage, originalModel); ferr != nil {
			return nil, ferr
		}
	}
	if requiresBillableGrokChatUsage(account, billingModel, upstreamModel, responseModel) && !hasBillableGrokChatUsage(usage) {
		upstreamRequestID := firstNonEmpty(requestID, resp.Header.Get("xai-request-id"))
		return nil, newGrokMissingUsageFailoverError(c, account, upstreamRequestID)
	}

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		c.Writer.Header().Set("Content-Type", ct)
	} else {
		c.Writer.Header().Set("Content-Type", "application/json")
	}
	c.Writer.WriteHeader(http.StatusOK)
	// 客户端可见 model 对齐（审计已在上面的比对里取走真实值；model_mapping 的反向改写也由此覆盖）。
	_, _ = c.Writer.Write(alignClientVisibleModel(respBody, originalModel))

	return &OpenAIForwardResult{
		RequestID:       requestID,
		Usage:           usage,
		Model:           originalModel,
		BillingModel:    billingModel,
		UpstreamModel:   upstreamModel,
		ReasoningEffort: reasoningEffort,
		ServiceTier:     serviceTier,
		Stream:          false,
		Duration:        time.Since(startTime),
	}, nil
}

// buildOpenAIChatCompletionsURL 拼接上游 Chat Completions 端点 URL。
//
//   - base 已是 /chat/completions：原样返回
//   - base 以 /v1 结尾：追加 /chat/completions
//   - base 以其他版本段结尾（如 /v4）：追加 /chat/completions
//   - 其他情况：追加 /v1/chat/completions
//
// 与 buildOpenAIResponsesURL 是姐妹函数。
func buildOpenAIChatCompletionsURL(base string) string {
	return buildOpenAIEndpointURL(base, "/v1/chat/completions")
}

func normalizeGLMOpenAIReasoningEffortForRawChatBody(body []byte, mappedModel string) ([]byte, bool) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(mappedModel)), "glm-") {
		return body, false
	}

	path := "reasoning.effort"
	raw := strings.TrimSpace(gjson.GetBytes(body, path).String())
	if raw == "" {
		path = "reasoning_effort"
		raw = strings.TrimSpace(gjson.GetBytes(body, path).String())
	}
	if raw == "" {
		return body, false
	}

	mapped := mapGLMOpenAIReasoningEffort(raw)
	if mapped == "" || mapped == raw {
		return body, false
	}

	modified, err := sjson.SetBytes(body, path, mapped)
	if err != nil {
		return body, false
	}
	return modified, true
}

func mapGLMOpenAIReasoningEffort(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return ""
	}
	value = strings.NewReplacer("-", "", "_", "", " ", "").Replace(value)

	switch value {
	case "low", "medium", "high":
		return "high"
	case "xhigh", "extrahigh", "max", "ultracode":
		return "max"
	default:
		return ""
	}
}
