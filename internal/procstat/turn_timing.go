package procstat

import "log/slog"

// TurnTiming is the per-turn latency breakdown for one user→agent exchange.
// EndpointMs runs from the caller's last voiced frame to the first final
// transcript; everything after it is measured from that final (the turn
// boundary). It is the baseline measuring stick for latency work: it
// separates the embedding network hop from the vector query and from LLM/TTS
// time so regressions and wins are attributable to a single stage.
//
// A zero field means "not measured this turn" (e.g. RAG was skipped, or the
// turn was cancelled before that stage ran).
type TurnTiming struct {
	RAGSkipped      bool
	RAGSkipReason   string
	RAGPrefetched   bool  // retrieval overlapped the turn-merge window
	EndpointMs      int64 // caller's last VAD speech → first STT final (provider endpointing)
	MergeWaitMs     int64 // first STT final → turn fired (turn-buffer debounce)
	QuietWaitMs     int64 // pre-LLM quiet grace
	EmbeddingMs     int64 // embedding provider round-trip (public-internet hop)
	VectorSearchMs  int64 // vector store query
	RAGChunks       int
	MaxSimilarity   float64 // best chunk similarity this turn (0 if skipped/miss)
	LLMTTFTMs       int64   // turn boundary → first LLM token
	FirstSentenceMs int64   // turn boundary → first sentence handed to TTS
	TTSFirstByteMs  int64   // turn boundary → first audio frame queued
}

// Log emits a single structured line per turn. Cheap and allocation-light so it
// is safe to call on every turn from the agent goroutine.
func (t *TurnTiming) Log(logger *slog.Logger) {
	if t == nil {
		return
	}
	rag := "hit"
	if t.RAGSkipped {
		rag = "skip:" + t.RAGSkipReason
	} else if t.RAGPrefetched {
		rag = "prefetch"
	}
	if logger == nil {
		logger = slog.Default()
	}
	// TTSFirstByteMs is measured from the turn boundary (first STT final),
	// which already includes the merge-window hold, so the caller-perceived
	// silence is endpointing + turn-boundary→first-audio.
	logger.With("component", "turn-timing").Info("turn timing",
		"rag", rag,
		"endpoint_ms", t.EndpointMs,
		"merge_wait_ms", t.MergeWaitMs,
		"quiet_wait_ms", t.QuietWaitMs,
		"embed_ms", t.EmbeddingMs,
		"vsearch_ms", t.VectorSearchMs,
		"rag_chunks", t.RAGChunks,
		"max_sim", t.MaxSimilarity,
		"llm_ttft_ms", t.LLMTTFTMs,
		"first_sentence_ms", t.FirstSentenceMs,
		"tts_ttfb_ms", t.TTSFirstByteMs,
		"total_user_to_speech_ms", t.EndpointMs+t.TTSFirstByteMs,
	)
}
