//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// jsonUEscape spells the six-byte JSON escape backslash, 'u', hex at run time.
func jsonUEscape(hex string) string { return `\` + "u" + hex }

func TestResponsesInputHasAgentFunctionCallOutput(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"unknown name", `{"input":[{"type":"function_call_output","namespace":"agent","name":"browser_tabs","output":"tabs"}]}`, true},
		{"blank call id", `{"input":[{"type":"function_call_output","namespace":"agent","name":"browser_tabs","call_id":" ","output":"tabs"}]}`, true},
		{"no namespace", `{"input":[{"type":"function_call_output","name":"read_file","output":"body"}]}`, false},
		{"other namespace", `{"input":[{"type":"function_call_output","namespace":"codex_app","name":"read_file","output":"body"}]}`, false},
		{"real call id", `{"input":[{"type":"function_call_output","namespace":"agent","name":"browser_tabs","call_id":"call_real","output":"tabs"}]}`, false},
		{"escaped type", `{"input":[{"` + jsonUEscape("0074") + `ype":"function_call_output","namespace":"agent","name":"browser_tabs"}]}`, true},
		{"escaped namespace", `{"input":[{"type":"function_call_output","namespace":"` + jsonUEscape("0061") + `gent","name":"browser_tabs"}]}`, true},
		{"type not output", `{"input":[{"type":"function_call","namespace":"agent","name":"browser_tabs"}]}`, false},
		{"non-object item", `{"input":["function_call_output agent browser_tabs"]}`, false},
		{"input not array", `{"input":{"type":"function_call_output","namespace":"agent","name":"browser_tabs"}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ResponsesInputHasAgentFunctionCallOutput([]byte(tc.body)))
		})
	}
}
