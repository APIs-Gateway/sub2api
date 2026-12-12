// Package openai provides helpers and types for OpenAI API integration.
package openai

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// Model represents an OpenAI model
type Model struct {
	ID          string `json:"id"`
	Object      string `json:"object"`
	Created     int64  `json:"created"`
	OwnedBy     string `json:"owned_by"`
	Type        string `json:"type"`
	DisplayName string `json:"display_name"`
}

// DefaultModels OpenAI models list
var DefaultModels = []Model{
	{ID: "gpt-6-astra", Object: "model", Created: 1788480000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6 Astra"},
	{ID: "gpt-6", Object: "model", Created: 1788480000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6 (Astra)"},
	{ID: "gpt-6.3-astra", Object: "model", Created: 1796947200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.3 Astra"},
	{ID: "gpt-6.2-sol", Object: "model", Created: 1794873600, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.2 Sol"},
	{ID: "gpt-6.2-astra", Object: "model", Created: 1794873600, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.2 Astra"},
	{ID: "gpt-6.1-sol", Object: "model", Created: 1790640000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.1 Sol"},
	// Created 照搬上游（1704067200 = 2024-01-01，疑似占位值），待上游修正后再同步。
	{ID: "gpt-6.1-terra", Object: "model", Created: 1704067200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.1 Terra"},
	{ID: "gpt-6-sol", Object: "model", Created: 1790035200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6 Sol"},
	{ID: "gpt-6-luna", Object: "model", Created: 1790035200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6 Luna"},
	{ID: "gpt-5.6", Object: "model", Created: 1780876800, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.6 (Sol)"},
	{ID: "gpt-5.6-sol", Object: "model", Created: 1780876800, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.6 Sol"},
	{ID: "gpt-5.6-terra", Object: "model", Created: 1780876800, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.6 Terra"},
	{ID: "gpt-5.6-luna", Object: "model", Created: 1780876800, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.6 Luna"},
	{ID: "gpt-5.5", Object: "model", Created: 1776873600, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.5"},
	{ID: "gpt-5.4", Object: "model", Created: 1738368000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.4"},
	{ID: "gpt-5.4-mini", Object: "model", Created: 1738368000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.4 Mini"},
	{ID: "gpt-5.3-codex", Object: "model", Created: 1735689600, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.3 Codex"},
	{ID: "gpt-5.3-codex-spark", Object: "model", Created: 1735689600, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.3 Codex Spark"},
	{ID: "codex-auto-review", Object: "model", Created: 1776902400, OwnedBy: "openai", Type: "model", DisplayName: "Codex Auto Review"},
	{ID: "gpt-5.2", Object: "model", Created: 1733875200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.2"},
	{ID: "gpt-image-1", Object: "model", Created: 1733875200, OwnedBy: "openai", Type: "model", DisplayName: "GPT Image 1"},
	{ID: "gpt-image-1.5", Object: "model", Created: 1735689600, OwnedBy: "openai", Type: "model", DisplayName: "GPT Image 1.5"},
	{ID: "gpt-image-2", Object: "model", Created: 1738368000, OwnedBy: "openai", Type: "model", DisplayName: "GPT Image 2"},
	{ID: "gpt-image-2.5-flare", Object: "model", Created: 1788825600, OwnedBy: "openai", Type: "model", DisplayName: "GPT Image 2.5 Flare"},
	{ID: "gpt-image-2.5-sunburst", Object: "model", Created: 1788825600, OwnedBy: "openai", Type: "model", DisplayName: "GPT Image 2.5 Sunburst"},
}

// DefaultModelIDs returns the default model ID list
func DefaultModelIDs() []string {
	ids := make([]string, len(DefaultModels))
	for i, m := range DefaultModels {
		ids[i] = m.ID
	}
	return ids
}

// DefaultTestModel default model for testing OpenAI accounts
const DefaultTestModel = "gpt-5.4"

// CodexUsageProbeModel is the model used for OAuth Codex usage probes.
const CodexUsageProbeModel = "codex-auto-review"

// DefaultInstructions default instructions for non-Codex CLI requests.
// 内容为真实 Codex CLI 的 GPT-5-Codex base prompt（codex 系模型默认）。
//
//go:embed instructions.txt
var DefaultInstructions string

// instructionsGPT51 / instructionsGPT52 / instructionsGPT55 / instructionsGPT6Astra
// 为对应非 codex 模型的真实 Codex 编码 agent base prompt，用于模型感知的 instructions 选择。
// GPT-5.5 同时作为 GPT-5 系列的 fallback（覆盖 5.3 / 5.4 等未单独维护 prompt 的版本）。
//
//go:embed instructions_gpt5_1.txt
var instructionsGPT51 string

//go:embed instructions_gpt5_2.txt
var instructionsGPT52 string

//go:embed instructions_gpt5_5.txt
var instructionsGPT55 string

// Source: openai/codex codex-rs/models-manager/models.json at 121f91fd5d9d.
//
//go:embed instructions_gpt6_astra.txt
var instructionsGPT6Astra string

// Source: openai/codex codex-rs/models-manager/models.json at b1e72963c3b7
// (gpt-6.1-sol model_messages.instructions_template).
//
//go:embed instructions_gpt6_1_sol.txt
var instructionsGPT61Sol string

// GPT-6.2 Sol / Astra 与 GPT-6.3 Astra 的官方 Codex 模型描述（同步自上游
// Wei-Shaw/sub2api 6107cf174 / 41e965a28，取 upstream/main 上已对齐 openai/codex
// rust-v0.172.0 / rust-v0.177.3 的版本）。fork 目前只用其中的
// model_messages.instructions_template 作为 Codex base instructions。
//
//go:embed codex_gpt62_sol.json
var CodexGPT62SolMetadata []byte

//go:embed codex_gpt62_astra.json
var CodexGPT62AstraMetadata []byte

//go:embed codex_gpt63_astra.json
var CodexGPT63AstraMetadata []byte

// codexInstructionsTemplate returns the base prompt bundled in an official
// Codex model descriptor. The descriptors are embedded at build time, so a parse
// failure is a programming error.
func codexInstructionsTemplate(descriptor []byte) string {
	var metadata struct {
		ModelMessages struct {
			InstructionsTemplate string `json:"instructions_template"`
		} `json:"model_messages"`
	}
	if err := json.Unmarshal(descriptor, &metadata); err != nil {
		panic(err)
	}
	return metadata.ModelMessages.InstructionsTemplate
}

// 描述 JSON 有 70~100KB，CodexBaseInstructionsForModel 在请求路径上调用，解析结果只算一次。
var (
	instructionsGPT62Sol   = sync.OnceValue(func() string { return codexInstructionsTemplate(CodexGPT62SolMetadata) })
	instructionsGPT62Astra = sync.OnceValue(func() string { return codexInstructionsTemplate(CodexGPT62AstraMetadata) })
	instructionsGPT63Astra = sync.OnceValue(func() string { return codexInstructionsTemplate(CodexGPT63AstraMetadata) })
)

// latestCodexInstructions 返回当前已知最新版本的 Codex base instructions，
// 若 GPT-5.5 prompt 意外为空则回退到 DefaultInstructions，保证非空。
func latestCodexInstructions() string {
	if v := strings.TrimSpace(instructionsGPT55); v != "" {
		return instructionsGPT55
	}
	return DefaultInstructions
}

// CanonicalizeOpenAIModelAliasSpelling normalizes provider prefixes, case,
// separators, and known compact spellings used by OpenAI model aliases.
func CanonicalizeOpenAIModelAliasSpelling(model string) string {
	model = strings.TrimSpace(model)
	if slash := strings.LastIndexByte(model, '/'); slash >= 0 {
		model = strings.TrimSpace(model[slash+1:])
	}
	model = strings.ToLower(model)
	if model == "" {
		return ""
	}

	normalized := strings.ReplaceAll(model, "_", "-")
	normalized = strings.Join(strings.Fields(normalized), "-")
	for strings.Contains(normalized, "--") {
		normalized = strings.ReplaceAll(normalized, "--", "-")
	}

	if strings.HasPrefix(normalized, "gpt5") {
		normalized = "gpt-5" + strings.TrimPrefix(normalized, "gpt5")
	}
	if !strings.HasPrefix(normalized, "gpt-") && !strings.Contains(normalized, "codex") {
		return ""
	}

	replacements := []struct {
		from string
		to   string
	}{
		{"gpt-5.4mini", "gpt-5.4-mini"},
		{"gpt-5.4nano", "gpt-5.4-nano"},
		{"gpt-5.3-codexspark", "gpt-5.3-codex-spark"},
		{"gpt-5.3codexspark", "gpt-5.3-codex-spark"},
		{"gpt-5.3codex", "gpt-5.3-codex"},
	}
	for _, replacement := range replacements {
		normalized = strings.ReplaceAll(normalized, replacement.from, replacement.to)
	}
	return normalized
}

// CodexBaseInstructionsForModel 按模型返回最匹配的真实 Codex base instructions：
//   - gpt-6.3-astra（含 effort / compact / 日期后缀写法）→ GPT-6.3 Astra prompt
//   - gpt-6.2-sol / gpt-6.2-astra（同上）→ GPT-6.2 prompt
//   - gpt-6.1-sol（含 effort / compact / 日期后缀写法）→ GPT-6.1 Sol prompt
//   - gpt-6 / gpt-6-astra（含供应商前缀与日期变体）→ GPT-6 Astra prompt
//   - 含 "codex" 的模型（gpt-5-codex / gpt-5.x-codex / codex-max / spark 等）→ GPT-5-Codex prompt
//   - gpt-5.5 系非 codex 模型 → GPT-5.5 prompt
//   - gpt-5.2 系非 codex 模型 → GPT-5.2 prompt
//   - gpt-5.1 系非 codex 模型 → GPT-5.1 prompt
//   - 其它（包括 GPT-5.3 / GPT-5.4 / GPT-5.6 及未知模型）→ 回退到最新版本（当前 GPT-5.5）
//
// 任一专用 prompt 意外为空时回退链最终落到 DefaultInstructions，保证返回非空。
func CodexBaseInstructionsForModel(model string) string {
	canonical := CanonicalizeOpenAIModelAliasSpelling(model)
	switch {
	case GPT63ModelID(canonical) == "gpt-6.3-astra":
		if v := instructionsGPT63Astra(); strings.TrimSpace(v) != "" {
			return v
		}
	case GPT62ModelID(canonical) == "gpt-6.2-sol":
		if v := instructionsGPT62Sol(); strings.TrimSpace(v) != "" {
			return v
		}
	case GPT62ModelID(canonical) == "gpt-6.2-astra":
		if v := instructionsGPT62Astra(); strings.TrimSpace(v) != "" {
			return v
		}
	case IsGPT61SolModelSpelling(canonical):
		if v := strings.TrimSpace(instructionsGPT61Sol); v != "" {
			return instructionsGPT61Sol
		}
	case canonical == "gpt-6" || canonical == "gpt-6-astra" || strings.HasPrefix(canonical, "gpt-6-astra-"):
		if v := strings.TrimSpace(instructionsGPT6Astra); v != "" {
			return instructionsGPT6Astra
		}
	case strings.Contains(canonical, "codex"):
		return DefaultInstructions
	case strings.HasPrefix(canonical, "gpt-5.5"):
		return latestCodexInstructions()
	case strings.HasPrefix(canonical, "gpt-5.2"):
		if v := strings.TrimSpace(instructionsGPT52); v != "" {
			return instructionsGPT52
		}
	case strings.HasPrefix(canonical, "gpt-5.1"):
		if v := strings.TrimSpace(instructionsGPT51); v != "" {
			return instructionsGPT51
		}
	}
	return latestCodexInstructions()
}

// IsGPT6SolOrLunaModelSpelling recognizes the official GPT-6 Sol/Luna IDs and
// the local effort/compact suffix spellings, including provider prefixes such
// as "openai/gpt-6-sol-max". Unknown suffixes (gpt-6-solitude,
// gpt-6-luna-preview) and GPT-6 Astra are deliberately excluded.
func IsGPT6SolOrLunaModelSpelling(model string) bool {
	canonical := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(canonical, "/"); idx >= 0 {
		canonical = strings.TrimSpace(canonical[idx+1:])
	}
	canonical = strings.ReplaceAll(canonical, "_", "-")
	canonical = strings.Join(strings.Fields(canonical), "-")
	for _, base := range []string{"gpt-6-sol", "gpt-6-luna"} {
		if canonical == base {
			return true
		}
		if suffix, ok := strings.CutPrefix(canonical, base+"-"); ok {
			switch suffix {
			case "none", "low", "medium", "high", "xhigh", "max", "openai-compact":
				return true
			}
			// 日期快照（gpt-6-luna-2026-09-22）与 codexVersionModelPrefixes 的路由口径一致，
			// 否则上游按 Luna 处理、本地却回退到 gpt-6 / gpt-5.4 计价。
			if isDateSnapshotSuffix(suffix) {
				return true
			}
		}
	}
	return false
}

// gpt6ModelIDWithSuffixes 返回 canonical 命中的 bases 之一：等于基名，或「基名-<后缀>」，
// 后缀为 effort / openai-compact / YYYY-MM-DD 日期快照。none/minimal 也认，
// 以便请求校验能显式拒绝（而不是让它们落到别的模型的计价上）。
func gpt6ModelIDWithSuffixes(model string, bases ...string) string {
	canonical := CanonicalizeOpenAIModelAliasSpelling(model)
	for _, base := range bases {
		if canonical == base {
			return base
		}
		suffix, ok := strings.CutPrefix(canonical, base+"-")
		if !ok {
			continue
		}
		switch suffix {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact":
			return base
		}
		if isDateSnapshotSuffix(suffix) {
			return base
		}
	}
	return ""
}

// GPT62ModelID 同步自上游 6107cf174：返回 gpt-6.2-sol / gpt-6.2-astra 的官方 ID，
// 认供应商前缀、本地 effort/compact 后缀。与 GPT-6.1 Sol/Terra 一致，fork 额外认
// YYYY-MM-DD 日期快照（网关 codexVersionModelPrefixes 会把它转发成同一个模型，
// 计费必须按同一个模型走；上游此处不认日期）。-preview / -pro 等未知后缀不是 6.2。
func GPT62ModelID(model string) string {
	return gpt6ModelIDWithSuffixes(model, "gpt-6.2-sol", "gpt-6.2-astra")
}

// GPT63ModelID 同步自上游 41e965a28 / bbd68808c：返回 gpt-6.3-astra 的官方 ID，
// 认供应商前缀、日期快照与本地 effort/compact 后缀。Codex CLI 的 ultra / persistent
// 是客户端 UI 别名，不属于原生 API 的模型/effort 写法，故不认。
func GPT63ModelID(model string) string {
	return gpt6ModelIDWithSuffixes(model, "gpt-6.3-astra")
}

// IsGPT61SolModelSpelling recognizes gpt-6.1-sol and its local effort/compact
// and date snapshot spellings, with the same provider-prefix and separator
// tolerance as IsGPT6SolOrLunaModelSpelling. none/minimal suffixes are still
// recognized so request validation can reject them explicitly.
func IsGPT61SolModelSpelling(model string) bool {
	canonical := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(canonical, "/"); idx >= 0 {
		canonical = strings.TrimSpace(canonical[idx+1:])
	}
	canonical = strings.ReplaceAll(canonical, "_", "-")
	canonical = strings.Join(strings.Fields(canonical), "-")
	if canonical == "gpt-6.1-sol" {
		return true
	}
	suffix, ok := strings.CutPrefix(canonical, "gpt-6.1-sol-")
	if !ok {
		return false
	}
	switch suffix {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact":
		return true
	}
	return isDateSnapshotSuffix(suffix)
}

// IsGPT61TerraModelSpelling recognizes gpt-6.1-terra and its local
// effort/compact spellings (同步自上游 342366742)。Terra 支持 reasoning.effort=none。
// 另外 minimal 与 YYYY-MM-DD 日期快照写法也认：网关（codexVersionModelPrefixes）会把它们
// 转发成 gpt-6.1-terra，计费必须按同一个模型走（上游没有这两种写法，属 fork 的差异）。
// -pro / -ultra 等未知后缀仍不是 Terra。
func IsGPT61TerraModelSpelling(model string) bool {
	canonical := CanonicalizeOpenAIModelAliasSpelling(model)
	if canonical == "gpt-6.1-terra" {
		return true
	}
	suffix, ok := strings.CutPrefix(canonical, "gpt-6.1-terra-")
	if !ok {
		return false
	}
	switch suffix {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact":
		return true
	default:
		return isDateSnapshotSuffix(suffix)
	}
}

// RequiresResponsesForToolCalls reports whether the model must use the
// Responses API for tool calls (GPT-6.1 Sol / Terra, GPT-6.2, GPT-6.3); Chat
// Completions-only accounts must reject tool requests for them.
func RequiresResponsesForToolCalls(model string) bool {
	return GPT63ModelID(model) != "" || GPT62ModelID(model) != "" || IsGPT61SolModelSpelling(model) || IsGPT61TerraModelSpelling(model)
}

// ValidateGPT61ReasoningEffort 汇总「不支持关闭推理」的 GPT-6.x 模型的 effort 校验：
// GPT-6.1 Sol、GPT-6.2 Sol/Astra、GPT-6.3 Astra 只支持 low/medium/high/xhigh/max。
// GPT-6.1 Terra 支持 none，不在此列。
func ValidateGPT61ReasoningEffort(model, effort string) error {
	if err := ValidateGPT63ReasoningEffort(model, effort); err != nil {
		return err
	}
	if err := ValidateGPT62ReasoningEffort(model, effort); err != nil {
		return err
	}
	return ValidateGPT61SolReasoningEffort(model, effort)
}

// ValidateGPT62ReasoningEffort rejects disabled and minimal reasoning on GPT-6.2.
func ValidateGPT62ReasoningEffort(model, effort string) error {
	return validateGPT6NoDisabledReasoning(GPT62ModelID(model), effort)
}

// ValidateGPT63ReasoningEffort rejects disabled and minimal reasoning on GPT-6.3.
func ValidateGPT63ReasoningEffort(model, effort string) error {
	return validateGPT6NoDisabledReasoning(GPT63ModelID(model), effort)
}

func validateGPT6NoDisabledReasoning(base, effort string) error {
	if base == "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "minimal":
		return fmt.Errorf("%s does not support reasoning effort %q; use low, medium, high, xhigh or max", base, effort)
	}
	return nil
}

// ValidateGPT61SolReasoningEffort rejects disabled reasoning for GPT-6.1 Sol,
// which only supports low/medium/high/xhigh/max, instead of silently raising
// the client's requested effort on compatibility paths.
func ValidateGPT61SolReasoningEffort(model, effort string) error {
	if !IsGPT61SolModelSpelling(model) {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "minimal":
		return fmt.Errorf("gpt-6.1-sol does not support reasoning effort %q; use low, medium, high, xhigh or max", effort)
	}
	return nil
}

// isDateSnapshotSuffix reports whether suffix has the YYYY-MM-DD shape.
func isDateSnapshotSuffix(suffix string) bool {
	parts := strings.Split(suffix, "-")
	if len(parts) != 3 || len(parts[0]) != 4 || len(parts[1]) != 2 || len(parts[2]) != 2 {
		return false
	}
	for _, part := range parts {
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}
