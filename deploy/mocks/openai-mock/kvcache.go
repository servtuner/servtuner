package main

// The mock's prefix caches, so a shared-prefix workload sees hits that follow the workload: vLLM's own
// prefix cache on the GPU and, with --kv-transfer-config naming LMCache, LMCache's memory tier behind it.
// Both are deterministic LRUs over hashed blocks of prompt tokens; a token is a word (whitespace-separated),
// as everywhere in the mock. What the mock leaves out on purpose: the KV of requests still running (a prompt
// counts as cached as soon as its request is admitted, so concurrent identical cold requests hit each other),
// storage tiers, and partial blocks.
//
// A request first takes the longest run of its blocks the GPU cache holds, then the longest run of whole
// LMCache chunks the memory tier holds beyond that; every other token is computed. Afterwards every whole
// block goes into the GPU cache and, with LMCache, every whole chunk is stored. TTFT then grows with the
// tokens computed (prefillPerToken) and the tokens loaded from LMCache (loadPerToken), so a cache that
// holds the pool lowers TTFT, and loading more slowly than computing raises it, as on a real GPU.

import (
	"container/list"
	"hash/fnv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// lruBlocks is an LRU set of block hashes with a capacity in blocks.
type lruBlocks struct {
	capacity int
	order    *list.List // front is the most recently used
	entries  map[uint64]*list.Element
	evicted  int
}

func newLRUBlocks(capacity int) *lruBlocks {
	return &lruBlocks{capacity: capacity, order: list.New(), entries: map[uint64]*list.Element{}}
}

func (l *lruBlocks) has(hash uint64) bool {
	_, ok := l.entries[hash]
	return ok
}

// touch marks a block used, adding it when absent; it reports whether it was added.
func (l *lruBlocks) touch(hash uint64) bool {
	if element, ok := l.entries[hash]; ok {
		l.order.MoveToFront(element)
		return false
	}
	if l.capacity <= 0 {
		return false
	}
	l.entries[hash] = l.order.PushFront(hash)
	for l.order.Len() > l.capacity {
		oldest := l.order.Back()
		l.order.Remove(oldest)
		delete(l.entries, oldest.Value.(uint64))
		l.evicted++
	}
	return true
}

func (l *lruBlocks) size() int { return l.order.Len() }

// blockHashes returns the chained hash of every whole block of size tokens: block i's hash covers every
// token before its end, so two prompts share block i only when they share all of it and everything before.
func blockHashes(tokens []string, size int) []uint64 {
	if size <= 0 {
		return nil
	}
	hashes := make([]uint64, 0, len(tokens)/size)
	hasher := fnv.New64a()
	for end := size; end <= len(tokens); end += size {
		for _, token := range tokens[end-size : end] {
			_, _ = hasher.Write([]byte(token))
			_, _ = hasher.Write([]byte{0})
		}
		hashes = append(hashes, hasher.Sum64())
	}
	return hashes
}

// offloadEmulation is the LMCache side: the memory tier, its chunks and how fast it loads.
type offloadEmulation struct {
	ChunkTokens   int
	MemoryBytes   int64
	BytesPerToken int64
	LoadPerToken  time.Duration
	ListenAddress string
	TransferMode  string
	// APIKey, when set, is the bearer key every frontend route but /healthcheck requires.
	APIKey string
}

func (o offloadEmulation) capacityChunks() int {
	if o.ChunkTokens <= 0 || o.BytesPerToken <= 0 {
		return 0
	}
	return int(o.MemoryBytes / (o.BytesPerToken * int64(o.ChunkTokens)))
}

// cacheLookup is how one request's prompt was served.
type cacheLookup struct {
	promptTokens  int
	gpuHitTokens  int
	offloadTokens int
	// loadDelay is what loading offloadTokens from the memory tier adds to TTFT.
	loadDelay time.Duration
}

func (c cacheLookup) cachedTokens() int   { return c.gpuHitTokens + c.offloadTokens }
func (c cacheLookup) computedTokens() int { return c.promptTokens - c.cachedTokens() }

// kvCacheCounters are the cumulative counts the metrics read.
type kvCacheCounters struct {
	queries, gpuHits                                  int
	lookupPrompt, lookupRequested, lookupHit, lookups int
	chunksWritten, chunksRead, stores, retrieves      int
	storeBytes, loadBytes                             int64
}

// kvCacheModel is the mock's prefix caches; safe for concurrent use.
type kvCacheModel struct {
	mutex     sync.Mutex
	blockSize int
	gpu       *lruBlocks
	offload   *lruBlocks // nil without LMCache in this process
	emulation *offloadEmulation
	// remote is the LMCache server in another process (lmcache_server.go), nil when the memory tier
	// is this process's own or there is none.
	remote     *lmcacheClient
	counters   kvCacheCounters
	prefillPer time.Duration
	// storeSpeed and loadSpeed are LMCache's transfer histograms (lmcache.go), nil until registered.
	storeSpeed, loadSpeed prometheus.Histogram
}

func newKVCacheModel(gpuBlocks, blockSize int, prefillPerToken time.Duration, offload *offloadEmulation) *kvCacheModel {
	model := &kvCacheModel{blockSize: blockSize, gpu: newLRUBlocks(gpuBlocks), prefillPer: prefillPerToken, emulation: offload}
	if offload != nil {
		model.offload = newLRUBlocks(offload.capacityChunks())
	}
	return model
}

// serve looks a prompt up, records the lookup, then caches its blocks and stores its chunks.
func (k *kvCacheModel) serve(tokens []string) cacheLookup {
	// Hash before taking the lock, so long prompts at a high rate do not queue on it.
	blocks := blockHashes(tokens, k.blockSize)
	var chunks []uint64
	if k.offload != nil {
		chunks = blockHashes(tokens, k.emulation.ChunkTokens)
	}
	k.mutex.Lock()
	lookup := cacheLookup{promptTokens: len(tokens)}
	for _, hash := range blocks {
		if !k.gpu.has(hash) {
			break
		}
		lookup.gpuHitTokens += k.blockSize
	}
	k.counters.queries += len(tokens)
	k.counters.gpuHits += lookup.gpuHitTokens
	k.offloadLocked(chunks, &lookup)
	// Tail first, so a prompt's head is its most recently used part and the last to go: lookups stop at the
	// first miss, so a cache that kept a tail without its head could never hit it (vLLM frees blocks this way).
	for i := len(blocks) - 1; i >= 0; i-- {
		k.gpu.touch(blocks[i])
	}
	k.mutex.Unlock()
	if k.remote != nil {
		// Outside the lock, as vLLM's connector asks the server while other requests go on.
		served, err := k.remote.lookup(tokens, lookup.gpuHitTokens)
		if err != nil {
			k.remote.reportError(err) // a lookup that fails is a miss, as LMCache's connector treats it
			return lookup
		}
		lookup.offloadTokens, lookup.loadDelay = served.OffloadTokens, time.Duration(served.LoadDelayNanos)
		k.mutex.Lock()
		k.counters.lookupHit += lookup.offloadTokens
		k.mutex.Unlock()
	}
	return lookup
}

// serveOffload is the LMCache server's side of a lookup (lmcache_server.go): vLLM's GPU cache held
// gpuHitTokens of the prompt; the memory tier serves whole chunks beyond them, then stores the prompt.
func (k *kvCacheModel) serveOffload(tokens []string, gpuHitTokens int) cacheLookup {
	chunks := blockHashes(tokens, k.emulation.ChunkTokens)
	k.mutex.Lock()
	defer k.mutex.Unlock()
	lookup := cacheLookup{promptTokens: len(tokens), gpuHitTokens: min(gpuHitTokens, len(tokens))}
	k.counters.queries += len(tokens)
	k.counters.gpuHits += lookup.gpuHitTokens
	k.offloadLocked(chunks, &lookup)
	return lookup
}

// offloadLocked looks the prompt's chunks up in the memory tier, records the lookup, then stores them;
// nothing without a memory tier in this process. The caller holds the mutex.
func (k *kvCacheModel) offloadLocked(chunks []uint64, lookup *cacheLookup) {
	if k.offload == nil {
		return
	}
	chunkTokens := k.emulation.ChunkTokens
	heldTokens := 0
	for _, hash := range chunks {
		if !k.offload.has(hash) {
			break
		}
		heldTokens += chunkTokens
	}
	if heldTokens > lookup.gpuHitTokens {
		lookup.offloadTokens = heldTokens - lookup.gpuHitTokens
		lookup.loadDelay = time.Duration(lookup.offloadTokens) * k.emulation.LoadPerToken
	}
	k.counters.lookups++
	k.counters.lookupPrompt += lookup.promptTokens
	// Asked for: the whole chunks past what the GPU cache held.
	k.counters.lookupRequested += len(chunks)*chunkTokens - min(lookup.gpuHitTokens/chunkTokens*chunkTokens, len(chunks)*chunkTokens)
	k.counters.lookupHit += lookup.offloadTokens
	if lookup.offloadTokens > 0 {
		if k.loadSpeed != nil {
			k.loadSpeed.Observe(k.emulation.transferGBps())
		}
		k.counters.retrieves++
		k.counters.chunksRead += (lookup.offloadTokens + chunkTokens - 1) / chunkTokens
		k.counters.loadBytes += int64(lookup.offloadTokens) * k.emulation.BytesPerToken
	}

	// Tail first, as for the GPU cache.
	written := 0
	for i := len(chunks) - 1; i >= 0; i-- {
		if k.offload.touch(chunks[i]) {
			written++
		}
	}
	if written > 0 {
		if k.storeSpeed != nil {
			k.storeSpeed.Observe(k.emulation.transferGBps())
		}
		k.counters.stores++
		k.counters.chunksWritten += written
		k.counters.storeBytes += int64(written*k.emulation.ChunkTokens) * k.emulation.BytesPerToken
	}
}

// prefillDelay is the TTFT a lookup adds: the tokens computed and the tokens loaded from LMCache.
func (k *kvCacheModel) prefillDelay(lookup cacheLookup) time.Duration {
	return time.Duration(lookup.computedTokens())*k.prefillPer + lookup.loadDelay
}

// snapshot returns the counters and the occupancy for the metrics.
func (k *kvCacheModel) snapshot() (counters kvCacheCounters, offloadChunks, offloadEvicted int) {
	k.mutex.Lock()
	defer k.mutex.Unlock()
	if k.offload != nil {
		offloadChunks, offloadEvicted = k.offload.size(), k.offload.evicted
	}
	return k.counters, offloadChunks, offloadEvicted
}
