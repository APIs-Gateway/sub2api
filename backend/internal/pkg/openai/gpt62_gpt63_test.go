package openai

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// GPT-6.2 Sol / Astra 与 GPT-6.3 Astra 支持同步自上游 6107cf174 / 41e965a28。

func TestGPT62IdentityAndEffort(t *testing.T) {
	for _, base := range []string{"gpt-6.2-sol", "gpt-6.2-astra"} {
		require.Contains(t, DefaultModelIDs(), base)
		for _, id := range []string{base, "openai/" + base + "-max", "GPT_" + base[4:], base + "-openai-compact", base + "-none", base + "-2026-11-17"} {
			require.Equal(t, base, GPT62ModelID(id), id)
			require.Empty(t, GPT63ModelID(id), id)
			require.True(t, RequiresResponsesForToolCalls(id), id)
			require.False(t, IsGPT61SolModelSpelling(id), id)
		}
		for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
			require.NoError(t, ValidateGPT61ReasoningEffort(base, effort))
		}
		for _, effort := range []string{"none", "minimal", " None "} {
			require.ErrorContains(t, ValidateGPT61ReasoningEffort(base, effort), base+" does not support reasoning effort")
			require.ErrorContains(t, ValidateGPT62ReasoningEffort(base+"-2026-11-17", effort), "use low, medium, high, xhigh or max")
		}
	}
	for _, id := range []string{"gpt-6.2", "gpt-6.2-foo", "gpt-6.2-sol-preview", "gpt-6.2-astra-ultra", "gpt-6.2-solitude", "gpt-6.1-sol", "gpt-6.3-astra"} {
		require.Empty(t, GPT62ModelID(id), id)
	}
	// 其它型号不受 6.2 校验影响。
	require.NoError(t, ValidateGPT62ReasoningEffort("gpt-6.1-terra", "none"))
	require.NoError(t, ValidateGPT61ReasoningEffort("gpt-6.1-terra", "none"))
	require.NoError(t, ValidateGPT61ReasoningEffort("gpt-6-sol", "none"))
	require.Error(t, ValidateGPT61ReasoningEffort("gpt-6.1-sol", "none"))
}

func TestGPT63AstraIdentityAndEffort(t *testing.T) {
	require.Contains(t, DefaultModelIDs(), "gpt-6.3-astra")
	for _, id := range []string{"gpt-6.3-astra", "gpt-6.3-astra-2026-12-11", "openai/gpt-6.3-astra-2026-12-11", "openai/gpt-6.3-astra-max", "GPT_6.3_ASTRA", "gpt-6.3-astra-openai-compact"} {
		require.Equal(t, "gpt-6.3-astra", GPT63ModelID(id), id)
		require.Empty(t, GPT62ModelID(id), id)
		require.True(t, RequiresResponsesForToolCalls(id), id)
	}
	// ultra / persistent 是 Codex CLI 的客户端 UI 别名，不属于原生 API 的模型写法。
	for _, id := range []string{"gpt-6.3", "gpt-6.3-foo", "gpt-6.3-astra-preview", "gpt-6.3-astra-ultra", "gpt-6.3-astra-persistent", "gpt-6.3-astra-2026", "gpt-6.2-astra"} {
		require.Empty(t, GPT63ModelID(id), id)
	}
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		require.NoError(t, ValidateGPT61ReasoningEffort("gpt-6.3-astra", effort))
		require.NoError(t, ValidateGPT61ReasoningEffort("gpt-6.3-astra-2026-12-11", effort))
	}
	for _, effort := range []string{"none", "minimal"} {
		err := ValidateGPT61ReasoningEffort("gpt-6.3-astra", effort)
		require.ErrorContains(t, err, "use low, medium, high, xhigh or max")
		require.NotContains(t, err.Error(), "ultra")
		require.NotContains(t, err.Error(), "persistent")
		require.ErrorContains(t, ValidateGPT61ReasoningEffort("gpt-6.3-astra-2026-12-11", effort), "use low, medium, high, xhigh or max")
	}
}

func TestGPT62And63CodexBaseInstructions(t *testing.T) {
	for _, model := range []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.3-astra"} {
		require.Contains(t, CodexBaseInstructionsForModel(model), "based on GPT-6", model)
		require.Equal(t, CodexBaseInstructionsForModel(model), CodexBaseInstructionsForModel("openai/"+model+"-max"), model)
	}
	require.Equal(t, CodexBaseInstructionsForModel("gpt-6.3-astra"), CodexBaseInstructionsForModel("gpt-6.3-astra-2026-12-11"))
	// 现有型号的 prompt 不被新分支改变。
	require.Equal(t, instructionsGPT61Sol, CodexBaseInstructionsForModel("gpt-6.1-sol"))
	require.Equal(t, instructionsGPT6Astra, CodexBaseInstructionsForModel("gpt-6-astra"))
	require.Equal(t, latestCodexInstructions(), CodexBaseInstructionsForModel("gpt-5.5"))
}
