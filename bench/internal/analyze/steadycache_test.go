package analyze

import (
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// TestSteadyCacheCoversSharedPrefixesAndStaggeredConversations: aligned conversations, whose hit share
// swings per cycle by design, and bundles without a recorded layout are not checked.
func TestSteadyCacheCoversSharedPrefixesAndStaggeredConversations(t *testing.T) {
	conversation := spec.Workload{Conversation: &spec.Conversation{Turns: 4}}
	prefixes := spec.Workload{Dataset: &spec.Dataset{SharedPrefix: &spec.SharedPrefix{Tokens: 64, Groups: 10}}}
	for name, testCase := range map[string]struct {
		run  input.Run
		want bool
	}{
		"shared prefixes":                      {input.Run{Spec: spec.RunSpec{Workload: prefixes}}, true},
		"staggered conversation":               {input.Run{Spec: spec.RunSpec{Workload: conversation}, ConversationLayout: spec.WorkloadInfoConversationLayoutStaggered}, true},
		"aligned conversation (no layout)":     {input.Run{Spec: spec.RunSpec{Workload: conversation}}, false},
		"neither":                              {input.Run{}, false},
		"layout recorded without conversation": {input.Run{ConversationLayout: spec.WorkloadInfoConversationLayoutStaggered}, false},
	} {
		if got := reusesCacheAtSteadyState(testCase.run); got != testCase.want {
			t.Errorf("%s: %v, want %v", name, got, testCase.want)
		}
	}
}
