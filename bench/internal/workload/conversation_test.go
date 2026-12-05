package workload

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

func conversationWorkload(turns, concurrent int) spec.Workload {
	return spec.Workload{
		Api: spec.WorkloadApiChat, Seed: 7,
		Dataset:      &spec.Dataset{Type: spec.DatasetTypeSynthetic, InputTokens: spec.TokenDistribution{Mean: 20}, OutputTokens: spec.TokenDistribution{Mean: 10}},
		Conversation: &spec.Conversation{Turns: turns, Concurrent: concurrent},
	}
}

func messagesOf(t *testing.T, request Request) []chatMessage {
	t.Helper()
	var body chatBody
	if err := json.Unmarshal(request.Body, &body); err != nil {
		t.Fatal(err)
	}
	return body.Messages
}

func TestEachTurnRepeatsTheConversationSoFar(t *testing.T) {
	generator, err := New(conversationWorkload(3, 2), "m", nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var requests []Request
	for range 8 {
		requests = append(requests, generator.Next())
	}
	// Slot 0 (offset 0) is requests 0, 2, 4 (turns 0, 1, 2), then 6 starts
	// its next conversation.
	turn0, turn1, turn2, next := messagesOf(t, requests[0]), messagesOf(t, requests[2]), messagesOf(t, requests[4]), messagesOf(t, requests[6])
	if len(turn0) != 1 || len(turn1) != 3 || len(turn2) != 5 || len(next) != 1 {
		t.Fatalf("message counts %d %d %d %d", len(turn0), len(turn1), len(turn2), len(next))
	}
	if !reflect.DeepEqual(turn1[:1], turn0) || !reflect.DeepEqual(turn2[:3], turn1) {
		t.Error("a turn does not repeat the earlier messages byte for byte")
	}
	if turn1[1].Role != "assistant" || turn2[3].Role != "assistant" {
		t.Errorf("roles %v", turn2)
	}
	if next[0] == turn0[0] {
		t.Error("the next conversation reuses the first one's text")
	}
	// Slot 1 is a different conversation, which starts at turn 1.
	if got := messagesOf(t, requests[1]); len(got) != 3 || got[0] == turn0[0] {
		t.Error("two slots share a conversation")
	}
	// The input grows: 20 + 10 + 20 tokens at turn 1, 20 + 10 + 20 + 10 + 20 at
	// turn 2, and turn 1's reply is
	// the assistant message turn 2 replays.
	if requests[2].ExpectedInputTokens != 50 || requests[4].ExpectedInputTokens != 80 || requests[2].ExpectedOutputTokens != 10 {
		t.Errorf("expected tokens %d %d %d", requests[2].ExpectedInputTokens, requests[4].ExpectedInputTokens, requests[2].ExpectedOutputTokens)
	}
}

func TestConversationTextDoesNotDependOnGenerationOrder(t *testing.T) {
	first, _ := New(conversationWorkload(4, 3), "m", nil, Options{})
	second, _ := New(conversationWorkload(4, 3), "m", nil, Options{})
	var a []Request
	for range 12 {
		a = append(a, first.Next())
	}
	// The second generator skips straight to slot 0's last turn: its history
	// is built from the seed, so it matches.
	second.next.Store(9)
	if got, want := messagesOf(t, second.Next()), messagesOf(t, a[9]); !reflect.DeepEqual(got, want) {
		t.Errorf("turn 3 differs when generated first:\n%v\n%v", got, want)
	}
}

func TestConversationIsHashedAndChatOnly(t *testing.T) {
	single := conversationWorkload(3, 2)
	single.Conversation = nil
	plain, _ := Hash(single, Options{})
	multi, _ := Hash(conversationWorkload(3, 2), Options{})
	other, _ := Hash(conversationWorkload(4, 2), Options{})
	if plain == multi || multi == other {
		t.Error("the conversation shape must change the workload hash")
	}
	completion := conversationWorkload(3, 2)
	completion.Api = spec.WorkloadApiCompletion
	if _, err := New(completion, "m", nil, Options{}); err == nil {
		t.Error("a multi-turn completion workload was accepted")
	}
}

func TestShardsSplitTheSequenceWithoutOverlap(t *testing.T) {
	workload := spec.Workload{
		Api:     spec.WorkloadApiChat,
		Seed:    7,
		Dataset: &spec.Dataset{Type: spec.DatasetTypeSynthetic, InputTokens: spec.TokenDistribution{Mean: 20}, OutputTokens: spec.TokenDistribution{Mean: 5}},
	}
	whole, err := New(workload, "m", nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	const shards = 3
	parts := make([]*Generator, shards)
	for index := range parts {
		if parts[index], err = New(workload, "m", nil, Options{ShardIndex: index, ShardCount: shards}); err != nil {
			t.Fatal(err)
		}
	}
	for index := range 12 {
		want := whole.Next()
		got := parts[index%shards].Next()
		if got.Index != want.Index || string(got.Body) != string(want.Body) {
			t.Fatalf("request %d: shard %d sent index %d, want the unsharded request %d", index, index%shards, got.Index, want.Index)
		}
	}
}

// TestPrimingRunsOneConversationCycle: a conversation workload primes the
// sequence's next turns x concurrent requests, each asking for one token, with
// the same messages those positions carry; the stages then go on from there,
// as a generator that sent the same requests unprimed would.
func TestPrimingRunsOneConversationCycle(t *testing.T) {
	primed, err := New(conversationWorkload(3, 2), "m", nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := New(conversationWorkload(3, 2), "m", nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Warmup took one request first, so priming starts mid-cycle.
	if a, b := primed.Next(), plain.Next(); string(a.Body) != string(b.Body) {
		t.Fatal("warmup requests differ")
	}
	count, next := primed.PrimeSource()
	if count != 6 {
		t.Fatalf("%d priming requests, want 3 turns x 2 conversations", count)
	}
	for i := range count {
		request := next(i)
		want := plain.Next()
		if request.Index != want.Index || request.Index != i+1 {
			t.Errorf("priming request %d has index %d, want %d", i, request.Index, i+1)
		}
		if !reflect.DeepEqual(messagesOf(t, request), messagesOf(t, want)) {
			t.Errorf("priming request %d sends other messages than its place in the sequence", i)
		}
		var body struct {
			MaxTokens int `json:"max_tokens"`
		}
		if err := json.Unmarshal(request.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body.MaxTokens != 1 || request.ExpectedOutputTokens != 1 {
			t.Errorf("priming request %d asks for %d tokens (expected %d), want 1", i, body.MaxTokens, request.ExpectedOutputTokens)
		}
	}
	for i := range 6 {
		if a, b := primed.Next(), plain.Next(); string(a.Body) != string(b.Body) || a.Index != b.Index {
			t.Fatalf("stage request %d differs from the unprimed sequence", i)
		}
	}
	// Over the cycle every slot passed exactly one restart: the request after
	// it is one conversation on, at the same turn, whatever turn it began at.
	conversations := primed.conversations
	for index := 1; index <= count; index++ {
		slot, number, turn := conversations.position(index)
		afterSlot, afterNumber, afterTurn := conversations.position(index + count)
		if afterSlot != slot || afterNumber != number+1 || afterTurn != turn {
			t.Errorf("request %d (slot %d, conversation %d, turn %d) is followed a cycle later by slot %d, conversation %d, turn %d",
				index, slot, number, turn, afterSlot, afterNumber, afterTurn)
		}
	}
}

func TestSlotsStartAtStaggeredTurns(t *testing.T) {
	for _, c := range []struct {
		concurrent, turns int
		check             func(counts map[int]int) bool
		want              string
	}{
		{12, 6, func(counts map[int]int) bool {
			return len(counts) == 6 && minCount(counts) == 2 && maxCount(counts) == 2
		}, "each turn exactly twice"},
		{7, 3, func(counts map[int]int) bool { return len(counts) == 3 && maxCount(counts)-minCount(counts) <= 1 }, "counts within one"},
		{4, 6, func(counts map[int]int) bool { return len(counts) == 4 && maxCount(counts) == 1 }, "all distinct"},
		{1, 3, func(counts map[int]int) bool { return len(counts) == 1 }, "one slot"},
	} {
		conversations := newConversations(&spec.Conversation{Turns: c.turns, Concurrent: c.concurrent})
		for round := range c.turns + 1 {
			counts := map[int]int{}
			for slot := range c.concurrent {
				_, _, turn := conversations.position(round*c.concurrent + slot)
				counts[turn]++
			}
			if !c.check(counts) {
				t.Errorf("(%d, %d) round %d: turn counts %v, want %s", c.concurrent, c.turns, round, counts, c.want)
			}
		}
	}
	if _, number, turn := newConversations(&spec.Conversation{Turns: 3, Concurrent: 1}).position(0); number != 0 || turn != 0 {
		t.Errorf("slot 0 starts at conversation %d, turn %d, want 0, 0", number, turn)
	}
}

func minCount(counts map[int]int) int {
	least := -1
	for _, count := range counts {
		if least < 0 || count < least {
			least = count
		}
	}
	return least
}

func maxCount(counts map[int]int) int {
	most := 0
	for _, count := range counts {
		most = max(most, count)
	}
	return most
}

func TestEachSlotWalksItsTurnsThenRestarts(t *testing.T) {
	const concurrent, turns = 5, 3
	conversations := newConversations(&spec.Conversation{Turns: turns, Concurrent: concurrent})
	for slot := range concurrent {
		previousNumber := -1
		for round := range 7 {
			gotSlot, number, turn := conversations.position(round*concurrent + slot)
			if gotSlot != slot {
				t.Fatalf("request %d went to slot %d, want %d", round*concurrent+slot, gotSlot, slot)
			}
			if want := (slot%turns + round) % turns; turn != want {
				t.Errorf("slot %d round %d: turn %d, want %d", slot, round, turn, want)
			}
			switch {
			case round == 0 && number != 0:
				t.Errorf("slot %d starts at conversation %d, want 0", slot, number)
			case round > 0 && turn == 0 && number != previousNumber+1:
				t.Errorf("slot %d restarts at conversation %d after %d", slot, number, previousNumber)
			case round > 0 && turn != 0 && number != previousNumber:
				t.Errorf("slot %d moves to conversation %d mid-conversation", slot, number)
			}
			previousNumber = number
		}
	}
}

func TestPartialFirstConversationRepeatsItsHistory(t *testing.T) {
	generator, err := New(conversationWorkload(4, 3), "m", nil, Options{CacheSalt: "run-salt"})
	if err != nil {
		t.Fatal(err)
	}
	var requests []Request
	for range 6 {
		requests = append(requests, generator.Next())
	}
	// Slot 2 starts at turn 2: its first request (2) carries turns 0 and 1
	// and turn 2's user message; its next (5) is turn 3.
	first, next := messagesOf(t, requests[2]), messagesOf(t, requests[5])
	if len(first) != 5 || len(next) != 7 {
		t.Fatalf("message counts %d %d, want 5 7", len(first), len(next))
	}
	for i, message := range first {
		if want := []string{"user", "assistant"}[i%2]; message.Role != want {
			t.Errorf("message %d is %s, want %s", i, message.Role, want)
		}
	}
	if !reflect.DeepEqual(next[:5], first) {
		t.Error("the next turn does not repeat the partial conversation byte for byte")
	}
	if !strings.HasPrefix(first[0].Content, generator.saltPrefix) || generator.saltPrefix == "" {
		t.Error("the first user message does not start with the run salt")
	}
}

// TestCachedShareStaysLevelAcrossACycle: the history a window of concurrent
// requests resends, which earlier requests already sent, stays level. With
// every slot at the same turn it swung from nothing to every slot's whole
// history once a cycle. A round (one request per slot, in slot order) holds
// each turn equally often, so its sum varies by at most one slot's worth; a
// window across two rounds moves some slots one turn on, so it varies more,
// but still far less than the aligned swing.
func TestCachedShareStaysLevelAcrossACycle(t *testing.T) {
	const concurrent, turns = 12, 6
	workload := conversationWorkload(turns, concurrent)
	generator, err := New(workload, "m", nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	cycle := concurrent * turns
	// Skip the first cycle, as priming does: its partial first conversations
	// resend history no earlier request sent.
	var resent []int
	for index := range 3 * cycle {
		request := generator.Next()
		if index < cycle {
			continue
		}
		slot, number, turn := generator.conversations.position(index)
		own := sampleTokens(messageRNG(generator.seed, slot, number, turn, "user"), generator.input)
		resent = append(resent, request.ExpectedInputTokens-own)
	}
	spread := func(step int) int {
		least, most := -1, 0
		for start := 0; start+concurrent <= len(resent); start += step {
			sum := 0
			for _, tokens := range resent[start : start+concurrent] {
				sum += tokens
			}
			if least < 0 || sum < least {
				least = sum
			}
			most = max(most, sum)
		}
		return most - least
	}
	in, out := int(workload.Dataset.InputTokens.Mean), int(workload.Dataset.OutputTokens.Mean)
	oneSlot := (turns - 1) * (in + out)
	alignedSwing := concurrent * oneSlot
	if rounds := spread(concurrent); rounds > oneSlot {
		t.Errorf("rounds resend sums %d apart, want at most one slot's %d", rounds, oneSlot)
	}
	if windows := spread(1); windows*5 > alignedSwing {
		t.Errorf("windows resend sums %d apart, want at most a fifth of the aligned swing %d", windows, alignedSwing)
	}
}

func TestInfoRecordsTheConversationLayout(t *testing.T) {
	info := newTestGenerator(t, conversationWorkload(3, 2), nil, Options{}).Info()
	if info.ConversationLayout == nil || *info.ConversationLayout != spec.WorkloadInfoConversationLayoutStaggered {
		t.Errorf("conversation layout %v, want staggered", info.ConversationLayout)
	}
	if layout := newTestGenerator(t, testWorkload(spec.WorkloadApiChat, false), nil, Options{}).Info().ConversationLayout; layout != nil {
		t.Errorf("a plain workload records conversation layout %v", *layout)
	}
}
