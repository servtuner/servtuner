package workload

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// defaultConcurrentConversations is the schema default of
// workload.conversation.concurrent.
const defaultConcurrentConversations = 64

// ConcurrentConversations is how many conversations interleave: the RunSpec's
// concurrent, or its schema default for a spec built without decoding.
func ConcurrentConversations(config *spec.Conversation) int {
	if config.Concurrent <= 0 {
		return defaultConcurrentConversations
	}
	return config.Concurrent
}

// conversations builds multi-turn chat requests (workload.conversation). A
// conversation's messages are generated once and kept, so every turn repeats
// the earlier ones byte for byte even if the chars-per-token calibration
// moves during the run: the server must see the same prefix. Only each
// slot's current conversation is kept. Slots start at staggered turns
// (SlotOffset), so conversations are at mixed depths rather than in step.
type conversations struct {
	turns, concurrent int
	mutex             sync.Mutex
	// current is, per slot, the conversation number and its messages so far.
	current map[int]*conversation
}

type conversation struct {
	number   int
	messages []chatMessage
	// tokens are each message's sampled token count, for the expected input.
	tokens []int
}

func newConversations(config *spec.Conversation) *conversations {
	if config == nil {
		return nil
	}
	return &conversations{turns: config.Turns, concurrent: ConcurrentConversations(config), current: map[int]*conversation{}}
}

// conversationLayout marks how slots line up, in the workload hash
// (hash.go) and in environment.json (generator.go): "staggered" starts slot
// s at turn SlotOffset(s, turns).
const conversationLayout = spec.WorkloadInfoConversationLayoutStaggered

// SlotOffset is the turn a slot's first conversation starts at. Slot s
// starts its first conversation s mod turns turns in, so a constant share of
// slots is at each depth (within one slot when concurrent is not a multiple
// of turns), and the cache's fill and hit share stay level instead of rising
// and falling together with every slot's turn.
func SlotOffset(slot, turns int) int { return slot % turns }

// position maps a request index to its slot, conversation number and turn.
// Request i goes to slot i mod concurrent, in round i / concurrent; the
// round, shifted by the slot's offset, counts the slot's turns. So each
// slot's first conversation (number 0) starts partway through, at turn
// SlotOffset(slot, turns), and its first request carries the turns before it as
// history the server has not seen.
func (c *conversations) position(index int) (slot, number, turn int) {
	slot = index % c.concurrent
	shifted := index/c.concurrent + SlotOffset(slot, c.turns)
	return slot, shifted / c.turns, shifted % c.turns
}

// messageRNG seeds one message from the run seed and its place, so a
// conversation's text never depends on the order requests were generated in.
func messageRNG(seed uint64, slot, number, turn int, role string) *rand.Rand {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d/%d/%d/%s", slot, number, turn, role))
	return rand.New(rand.NewPCG(seed, binary.BigEndian.Uint64(sum[:8])))
}

// history returns the messages of a turn: every earlier user message and
// assistant reply, then this turn's user message, with their token counts.
func (g *Generator) history(index int) (messages []chatMessage, inputTokens int, outputTokens int) {
	c := g.conversations
	slot, number, turn := c.position(index)
	c.mutex.Lock()
	defer c.mutex.Unlock()
	current := c.current[slot]
	if current == nil || current.number != number {
		current = &conversation{number: number}
		c.current[slot] = current
	}
	ratio := g.calibrator.CharsPerToken(g.model)
	text := func(rng *rand.Rand, tokens int, prefix string) string {
		chars := int(math.Round(float64(tokens) * ratio))
		return prefix + randomText(rng, max(chars-len(prefix), 0))
	}
	// Messages 2j and 2j+1 are turn j's user message and assistant reply.
	for len(current.messages) < 2*turn+1 {
		next := len(current.messages)
		at := next / 2
		if next%2 == 0 {
			rng := messageRNG(g.seed, slot, number, at, "user")
			tokens := sampleTokens(rng, g.input)
			prefix := ""
			if at == 0 {
				prefix = g.saltPrefix
			}
			current.messages = append(current.messages, chatMessage{Role: "user", Content: text(rng, tokens, prefix)})
			current.tokens = append(current.tokens, tokens)
			continue
		}
		rng := messageRNG(g.seed, slot, number, at, "assistant")
		tokens := sampleTokens(rng, g.output)
		current.messages = append(current.messages, chatMessage{Role: "assistant", Content: text(rng, tokens, "")})
		current.tokens = append(current.tokens, tokens)
	}
	count := 2*turn + 1
	for _, tokens := range current.tokens[:count] {
		inputTokens += tokens
	}
	// This turn's reply length: the assistant message the next turn replays.
	outputTokens = sampleTokens(messageRNG(g.seed, slot, number, turn, "assistant"), g.output)
	return append([]chatMessage(nil), current.messages[:count]...), inputTokens, outputTokens
}
