package pipeline

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/streamcoreai/streamcore-server/internal/audio"
	"github.com/streamcoreai/streamcore-server/internal/llm"
	"github.com/streamcoreai/streamcore-server/internal/procstat"
	"github.com/streamcoreai/streamcore-server/internal/rag"
	"github.com/streamcoreai/streamcore-server/internal/tts"
	"github.com/streamcoreai/streamcore-server/internal/vad"
)

// runAgent is the central orchestrator goroutine. It receives transcript
// events from STT, calls the LLM for responses, synthesizes TTS audio,
// and pushes PCM frames to the outbound sender. It handles barge-in
// interruption by cancelling in-progress responses.
func (p *Pipeline) runAgent() {
	for {
		select {
		case <-p.ctx.Done():
			return

		case ev := <-p.transcriptCh:
			// Forward all transcripts to client for display
			p.sendEvent(transcriptMsg{
				Type:  "transcript",
				Text:  ev.Text,
				Final: ev.Final,
			})

			if !ev.Final {
				continue
			}

			if p.isPassiveAcknowledgement(ev) {
				log.Printf("[agent] acknowledgement ignored (caller talking over agent): %q", ev.Text)
				continue
			}

			log.Printf("[agent] user: %s", ev.Text)
			p.turnCommittedAt.Store(time.Now().UnixNano())
			gen := p.supersedeResponse()
			p.sendEvent(stateMsg{Type: "state", State: "thinking"})
			go func() { defer p.recoverPanic("respond"); p.respond(gen, ev.Text, ev.TurnStart, ev.SpeechEndAt) }()

		case <-p.interruptCh:
			// Capture what agent was saying for interruption context
			if txt, _ := p.lastAgentText.Load().(string); txt != "" {
				p.interruptedText.Store(txt)
			}
			p.Metrics.BargeIn()
			log.Println("[agent] interrupted (barge-in)")
			p.supersedeResponse()
		}
	}
}

// isPassiveAcknowledgement reports whether a completed turn is just the caller
// signalling "I'm still with you" over the agent's voice, rather than a turn
// that wants an answer.
//
// These arrive as ordinary finals, and the backchannel suppression in
// runInbound only guards the VAD barge-in path — it never sees them. So
// without this check an "okay" dropped mid-explanation starts a full LLM turn
// whose audio lands on top of the sentences still in flight.
func (p *Pipeline) isPassiveAcknowledgement(ev TranscriptEvent) bool {
	// Said into silence, an acknowledgement is a real (if minimal) turn — the
	// caller is handing the floor back and deserves a reply. Only one spoken
	// over the agent is passive.
	if !ev.OverAgentSpeech || !isAcknowledgementOnly(ev.Text) {
		return false
	}

	// A confirmed barge-in already cut the agent off mid-sentence. Swallowing
	// the turn now would leave the caller in dead air, so answer it even
	// though the words themselves carry nothing.
	if interrupted, _ := p.interruptedText.Load().(string); interrupted != "" {
		return false
	}

	return true
}

// respond runs the LLM → TTS → outbound flow for a single user utterance.
// gen is the response generation issued by supersedeResponse; it scopes every
// mutation of shared speaking state to this response, so a barge-in or a newer
// turn cleanly takes ownership of the audio path.
func (p *Pipeline) respond(gen uint64, userText string, turnStart, speechEnd time.Time) {
	respCtx, cancel := context.WithCancel(p.ctx)

	// Superseded between the turn being dispatched and this goroutine getting
	// scheduled — a newer turn already owns the audio path, and synthesizing
	// now would put two responses on outPCMCh at once.
	if !p.registerResponse(gen, cancel) {
		cancel()
		return
	}

	defer func() {
		cancel()
		p.finishResponse(gen)
	}()

	// NOTE: speaking flag is set in synthesizeSentences when first TTS audio
	// is actually produced, not here. This prevents false barge-in triggers
	// during LLM thinking time.

	// Build LLM input with interruption context if the user barged in.
	// For short redirections ("no", "wait", "stop") we focus the LLM on the
	// user's intent without dumping the previous response — like a human would.
	// For longer interruptions we include brief prior context so the LLM can
	// pick up naturally.
	// turn.Text stays the caller's words throughout; turn.Prompt accumulates the
	// same context inline for providers that can only read one message.
	turn := llm.Turn{Text: userText, Prompt: userText}
	if interrupted, _ := p.interruptedText.Load().(string); interrupted != "" {
		p.interruptedText.Store("")
		trimmedUser := strings.TrimSpace(strings.ToLower(userText))
		words := strings.Fields(trimmedUser)
		if len(words) <= 2 {
			// Short interruption — user is redirecting, not adding new info.
			// Just let the LLM know it was cut off so it doesn't repeat itself.
			turn.Prompt = fmt.Sprintf("[You were interrupted mid-response. The user said: '%s'. Respond to what they said — do not continue or repeat your previous answer.]", userText)
		} else {
			// Longer interruption — include brief context of what agent was saying.
			if len(interrupted) > 150 {
				interrupted = "..." + interrupted[len(interrupted)-150:]
			}
			turn.Prompt = fmt.Sprintf("[You were interrupted while saying: '%s'. The user said: '%s'. Address what the user said.]", interrupted, userText)
		}
		turn.InterruptedText = interrupted
	}

	timing := &procstat.TurnTiming{}
	if !turnStart.IsZero() {
		// From the first final to here is the turn buffer's hold.
		timing.MergeWaitMs = time.Since(turnStart).Milliseconds()
		if !speechEnd.IsZero() && speechEnd.Before(turnStart) {
			timing.EndpointMs = turnStart.Sub(speechEnd).Milliseconds()
		}
	}
	if timing.EndpointMs > 0 {
		p.Metrics.Turn("endpoint", timing.EndpointMs)
		if p.cfg.Pipeline.Debug {
			p.sendEvent(timingMsg{Type: "timing", Stage: "stt", Ms: timing.EndpointMs})
		}
	}
	if p.ragClient == nil {
		timing.RAGSkipped, timing.RAGSkipReason = true, "off"
	}

	// Retrieve relevant context via RAG before calling the LLM. Turns with no
	// content-bearing words ("okay, sure, thanks") can't anchor a vector
	// search, so skipping them removes a network round trip from the turn.
	if p.ragClient != nil {
		if skip, reason := shouldSkipRAG(p, userText); skip {
			timing.RAGSkipped, timing.RAGSkipReason = true, reason
			log.Printf("[agent] RAG skipped: %s", reason)
		} else {
			query := p.ragSearchQuery(userText)
			var chunks []string
			var err error

			// A prefetch started during the turn-merge window has already paid
			// the embedding + vector-search latency.
			if st := p.takeRAGPrefetch(query); st != nil {
				chunks, err = st.await(respCtx)
				timing.RAGPrefetched = true
				timing.EmbeddingMs, timing.VectorSearchMs = st.timing.EmbedMs, st.timing.QueryMs
			} else {
				rt := &rag.Timing{}
				chunks, err = p.ragClient.Search(rag.WithTiming(respCtx, rt), query, 0)
				timing.EmbeddingMs, timing.VectorSearchMs = rt.EmbedMs, rt.QueryMs
			}

			if err != nil {
				log.Printf("[agent] RAG search error: %v", err)
			} else if len(chunks) > 0 {
				timing.RAGChunks = len(chunks)
				turn.Context = chunks
				turn.Prompt = fmt.Sprintf("[Context:\n%s]\n\nUser: %s", strings.Join(chunks, "\n---\n"), turn.Prompt)
			}
		}
	}

	// Prepend the rolling summary so facts from early in a long call survive
	// after the LLM's own history window has dropped them.
	if summary := p.currentRollingSummary(); summary != "" {
		turn.Summary = summary
		if block := summaryContextBlock(summary); block != "" {
			turn.Prompt = block + turn.Prompt
		}
	}

	// When the caller's speech came through garbled, tell the model to ask
	// rather than guess. Escalates with consecutive low-confidence turns.
	if note := p.misunderstandingNote(userText); note != "" {
		turn.Note = note
		turn.Prompt += note
	}

	p.lastAgentText.Store("")
	if p.transcriptLog != nil {
		p.transcriptLog.Add("user", userText)
	}
	p.maybeRefreshRollingSummary()

	// Channel decouples LLM sentence production from TTS synthesis so the
	// LLM stream isn't blocked while waiting for audio.
	sentences := make(chan string, 8)
	var responseText strings.Builder

	heard := false // set by the synthesis goroutine, read after wg.Wait
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer p.recoverPanic("synthesizeSentences")
		first, quietWait := p.synthesizeSentences(respCtx, sentences, turnStart, timing.EndpointMs)
		heard = !first.IsZero()
		timing.QuietWaitMs = quietWait.Milliseconds()
		if !first.IsZero() && !turnStart.IsZero() {
			timing.TTSFirstByteMs = first.Sub(turnStart).Milliseconds()
		}
	}()

	llmFirstToken := true
	firstSentence := true
	var shown tts.VoiceTagFilter
	done := p.Metrics.Request("llm", p.cfg.LLM.Provider)
	_, err := p.llmClient.Chat(respCtx, turn,
		func(chunk string) {
			if llmFirstToken && !turnStart.IsZero() {
				llmFirstToken = false
				timing.LLMTTFTMs = time.Since(turnStart).Milliseconds()
				p.Metrics.Turn("llm_first_token", timing.LLMTTFTMs)
				if p.cfg.Pipeline.Debug {
					p.sendEvent(timingMsg{
						Type:  "timing",
						Stage: "llm_first_token",
						Ms:    timing.LLMTTFTMs,
					})
				}
			}
			// Accumulate response text for interruption context. Delivery tags
			// are stripped: this text is quoted back to the LLM verbatim when
			// the user barges in, and feeding it "[warm] ..." would teach the
			// model that tags are part of normal prose.
			acc := chunk
			if prev, _ := p.lastAgentText.Load().(string); prev != "" {
				acc = prev + chunk
			}
			p.lastAgentText.Store(tts.StripVoiceTags(acc))
			responseText.WriteString(chunk)
			if text := shown.Feed(chunk); text != "" {
				p.sendEvent(responseMsg{
					Type: "response",
					Text: text,
				})
			}
		},
		func(sentence string) {
			if firstSentence && !turnStart.IsZero() {
				firstSentence = false
				timing.FirstSentenceMs = time.Since(turnStart).Milliseconds()
			}
			select {
			case sentences <- sentence:
			case <-respCtx.Done():
			}
		},
	)
	done(err)
	close(sentences)
	if text := shown.Flush(); text != "" {
		p.sendEvent(responseMsg{Type: "response", Text: text})
	}

	if err != nil && respCtx.Err() == nil {
		log.Printf("[agent] LLM error: %v", err)
	}

	wg.Wait()

	// Replaced by the caller's next turn before a word played: the usual end
	// of a reply held while the caller finished their sentence. Nobody heard
	// it, so it comes out of the model's history, the transcript and the
	// plugin events rather than steering what the agent says next.
	if !heard && respCtx.Err() != nil {
		if d, ok := p.llmClient.(llm.UnheardDropper); ok && responseText.Len() > 0 && d.DropUnheardReply(responseText.String()) {
			log.Printf("[agent] dropped a reply nobody heard from history")
		}
		if p.cfg.Pipeline.Debug {
			timing.Log()
		}
		return
	}

	if p.transcriptLog != nil {
		if txt, _ := p.lastAgentText.Load().(string); txt != "" {
			p.transcriptLog.Add("agent", txt)
		}
	}
	if err == nil {
		p.emitAssistantResponseCompleted(gen, userText, tts.StripVoiceTags(responseText.String()))
	}
	if p.cfg.Pipeline.Debug {
		timing.Log()
	}
}

func (p *Pipeline) streamSentence(ctx context.Context, clean string, controls tts.VoiceControls, push func([]int16) bool) error {
	var stream <-chan tts.StreamChunk
	var err error
	if cs, ok := p.ttsClient.(tts.ControllableStreamer); ok && !controls.IsZero() {
		stream, err = cs.SynthesizeStreamWithControls(ctx, clean, controls)
	} else {
		stream, err = p.ttsClient.SynthesizeStream(ctx, clean)
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[agent] TTS stream error: %v", err)
		}
		return err
	}

	for chunk := range stream {
		if chunk.Err != nil {
			if ctx.Err() == nil {
				log.Printf("[agent] TTS error: %v", chunk.Err)
			}
			return chunk.Err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !push(audio.Linear16BytesToPCM(chunk.PCM)) {
			return ctx.Err()
		}
	}

	return ctx.Err()
}

// synthesizeSentences reads sentences from the channel, calls TTS for each,
// and pushes the resulting PCM frames into outPCMCh for the sender goroutine.
// It returns when the first frame was queued (zero if none was) and how long
// the quiet gate held the first sentence. endpointMs is the STT endpointing
// time before turnStart, 0 when it was not measured.
func (p *Pipeline) synthesizeSentences(ctx context.Context, sentences <-chan string, turnStart time.Time, endpointMs int64) (firstFrameAt time.Time, quietWait time.Duration) {
	emittedSpeaking := false
	gated := turnStart.IsZero() // the greeting answers no one

	// leftover holds samples that did not fill a complete frame. Streaming
	// chunks arrive on arbitrary byte boundaries, so the remainder carries
	// into the next chunk rather than being padded with silence mid-utterance,
	// which would insert an audible click every chunk.
	var leftover []int16
	talkspurtSent := false

	emitFrame := func(frame PCMFrame) bool {
		// Second look before the caller hears anything. The first check ran
		// before the TTS request; with short endpointing a fast reply can be
		// ready before the VAD has registered the caller starting again
		// (it needs 200ms of speech), and this catches that.
		if !emittedSpeaking && !turnStart.IsZero() {
			quietWait += p.waitCallerQuietUpTo(ctx, callerContinuedFrameMax, false)
			if ctx.Err() != nil {
				return false
			}
		}
		select {
		case p.outPCMCh <- frame:
			if firstFrameAt.IsZero() {
				firstFrameAt = time.Now()
				if !turnStart.IsZero() {
					ttfb := firstFrameAt.Sub(turnStart).Milliseconds()
					p.Metrics.Turn("tts_first_audio", ttfb)
					if p.cfg.Pipeline.Debug {
						p.sendEvent(timingMsg{
							Type:  "timing",
							Stage: "tts_first_byte",
							Ms:    ttfb,
						})
						// Without the endpointing time this would only repeat
						// tts_first_byte under a name that promises more.
						if endpointMs > 0 {
							p.sendEvent(timingMsg{Type: "timing", Stage: "total", Ms: endpointMs + ttfb})
						}
					}
				}
			}
			// Send "speaking" state when the first audio frame is actually
			// produced, not when respond() begins. This keeps the "thinking"
			// state visible while the LLM and TTS are working.
			if !emittedSpeaking {
				emittedSpeaking = true
				p.setSpeaking(true)
				p.sendEvent(stateMsg{Type: "state", State: "speaking"})
			}
			return true
		case <-ctx.Done():
			return false
		}
	}

	for sentence := range sentences {
		if ctx.Err() != nil {
			return
		}
		// Before the first TTS request rather than the first frame: holding
		// frames would back up the TTS stream, and the Cartesia socket reader
		// drops chunks it cannot hand off within 3s.
		if !gated {
			gated = true
			if quietWait = p.waitCallerQuiet(ctx); ctx.Err() != nil {
				return
			}
		}

		// The LLM may prefix a sentence with a delivery tag ([warm], [calm], …)
		// per the voice-output rules. The tag is stripped here — the caller
		// never hears it — and mapped to provider voice controls when the
		// configured TTS supports them.
		controls, clean := tts.ParseVoiceTag(sentence)

		// Stream so audio starts playing as soon as the first PCM chunk
		// arrives, instead of waiting for the whole sentence to synthesize.
		// Emit complete frames only; the partial tail waits for the next
		// chunk, or is flushed once every sentence is done.
		push := func(pcm []int16) bool {
			samples := append(leftover, pcm...)
			leftover = nil
			i := 0
			for ; i+audio.FrameSize <= len(samples); i += audio.FrameSize {
				frame := PCMFrame{
					Samples:      make([]int16, audio.FrameSize),
					NewTalkspurt: !talkspurtSent,
				}
				copy(frame.Samples, samples[i:i+audio.FrameSize])
				talkspurtSent = true
				if !emitFrame(frame) {
					return false
				}
			}
			if i < len(samples) {
				leftover = append([]int16{}, samples[i:]...)
			}
			return true
		}

		lead := newLeadTrim(!talkspurtSent)
		done := p.Metrics.Request("tts", p.cfg.TTS.Provider)
		err := p.streamSentence(ctx, clean, controls, func(pcm []int16) bool { return push(lead.feed(pcm)) })
		done(err)
		if err != nil {
			return
		}
		if !push(lead.flush()) {
			return
		}
	}

	// Flush the final partial frame, padded with silence. Only the very end of
	// the turn gets padding, so the click lands where the agent stops talking.
	if len(leftover) > 0 {
		frame := PCMFrame{
			Samples:      make([]int16, audio.FrameSize),
			NewTalkspurt: !talkspurtSent,
		}
		copy(frame.Samples, leftover)
		emitFrame(frame)
	}
	return firstFrameAt, quietWait
}

// Cartesia starts every sentence's audio with 80-600ms of near-silence (RMS
// 5-30, speech starts in the hundreds). Before a reply's first sentence it is
// time the caller waits for nothing; before a later one it stacks on the
// previous sentence's tail into a gap long enough to sound like the agent
// stopped. leadTrim keeps only the end of that silence.
const (
	leadVoiceRMS = 50
	// Enough lead-in that a soft onset ("s", "sh", "h") is not clipped.
	leadKeepFirst = 3 // frames, 60ms
	// Between sentences the lead is the natural pause; only its long tail goes.
	leadKeepLater = 10 // frames, 200ms
	// Audio that is still quiet this far in is passed on untouched.
	leadScanMax = 75 // frames, 1.5s
)

type leadTrim struct {
	keep, scanned int // samples
	held          []int16
	done          bool
}

func newLeadTrim(firstOfReply bool) *leadTrim {
	keep := leadKeepLater
	if firstOfReply {
		keep = leadKeepFirst
	}
	return &leadTrim{keep: keep * audio.FrameSize}
}

// feed takes the next PCM chunk of a sentence and returns what should be
// played now: nothing while still inside the leading silence.
func (t *leadTrim) feed(pcm []int16) []int16 {
	if t.done {
		return pcm
	}
	t.held = append(t.held, pcm...)
	for ; t.scanned+audio.FrameSize <= len(t.held); t.scanned += audio.FrameSize {
		if vad.RMSEnergy(t.held[t.scanned:t.scanned+audio.FrameSize]) >= leadVoiceRMS {
			out := t.held[max(0, t.scanned-t.keep):]
			t.held, t.done = nil, true
			return out
		}
	}
	if len(t.held) >= leadScanMax*audio.FrameSize {
		return t.flush()
	}
	return nil
}

// flush hands back whatever is still held, for a sentence that ended (or ran
// past leadScanMax) without a voiced frame.
func (t *leadTrim) flush() []int16 {
	out := t.held
	t.held, t.done = nil, true
	return out
}

// callerQuietMaxWait bounds the quiet gate. A caller who keeps talking past it
// produces another final, which supersedes this response anyway; the cap is
// for a line the VAD never hears go quiet.
const callerQuietMaxWait = 1500 * time.Millisecond

// callerContinuedQuiet and callerContinuedMaxWait replace the quiet gate's
// numbers when the caller spoke again after their turn was committed: a
// hesitation, not a finished sentence. Their next final normally lands about
// 0.8s after they stop and supersedes this reply, so it waits long enough for
// that. The cap covers a sound that never becomes a final (a cough).
const (
	callerContinuedQuiet   = 1500 * time.Millisecond
	callerContinuedMaxWait = 4 * time.Second
	continuedMargin        = 350 * time.Millisecond
	// callerContinuedFrameMax caps the second check, made just before the
	// first frame plays. TTS is already streaming then; the Cartesia reader
	// drops a chunk it cannot hand over within 3s, so this stays under that.
	callerContinuedFrameMax = 2500 * time.Millisecond
)

// waitCallerQuiet blocks until the caller has been quiet for
// pipeline.user_speech_quiet_ms and reports how long it waited. By the time a
// first sentence exists the caller has usually been quiet for well over a
// second, so this only holds when they started talking again after the final.
func (p *Pipeline) waitCallerQuiet(ctx context.Context) time.Duration {
	return p.waitCallerQuietUpTo(ctx, callerContinuedMaxWait, true)
}

// waitCallerQuietUpTo is waitCallerQuiet with its own cap for the case where
// the caller spoke again after the commit. With ordinary false it holds only
// in that case, so a second check does not make a noisy line wait twice.
func (p *Pipeline) waitCallerQuietUpTo(ctx context.Context, continuedMax time.Duration, ordinary bool) time.Duration {
	if p.cfg == nil {
		return 0
	}
	quiet := time.Duration(p.cfg.Pipeline.UserSpeechQuietMs) * time.Millisecond
	if quiet <= 0 {
		return 0
	}
	start := time.Now()
	for {
		at := p.callerVoiceAt.Load()
		need, limit := quiet, callerQuietMaxWait
		continued := false
		// The margin covers the VAD's 300ms hangover, which can still be
		// refreshing the stamp just after a commit; real speech goes past it.
		if committed := p.turnCommittedAt.Load(); at != 0 && committed != 0 && at > committed+int64(continuedMargin) {
			need, limit = max(quiet, callerContinuedQuiet), continuedMax
			continued = true
		}
		if !continued && !ordinary {
			return time.Since(start)
		}
		if at == 0 || time.Since(time.Unix(0, at)) >= need || time.Since(start) >= limit {
			return time.Since(start)
		}
		select {
		case <-ctx.Done():
			return time.Since(start)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// waitOutboundDrain waits until the outbound PCM channel is empty, meaning
// runSender has picked up all queued frames. It gives up as soon as
// generation gen is superseded — the frames it would be waiting on have been
// discarded, and the new response is already filling the channel behind them.
func (p *Pipeline) waitOutboundDrain(gen uint64) {
	p.waitOutboundEmpty(func() bool { return p.responseGen.Load() != gen })
}

// waitOutboundEmpty polls the outbound PCM channel until it is empty, meaning
// runSender has picked up all queued frames. It polls briefly with a timeout
// to avoid blocking forever, and returns early if superseded reports true.
func (p *Pipeline) waitOutboundEmpty(superseded func() bool) {
	deadline := time.After(5 * time.Second)
	for {
		if superseded() {
			return
		}
		if len(p.outPCMCh) == 0 {
			// Frames consumed by sender; add a small grace period for the
			// last few RTP packets to reach the client and be played.
			time.Sleep(300 * time.Millisecond)
			return
		}
		select {
		case <-deadline:
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// supersedeResponse retires whatever the agent is currently saying so a new
// turn can start on a clear audio path, and returns the generation that the
// incoming response owns.
//
// All three steps are load-bearing:
//
//   - bumping the generation invalidates the outgoing response, so that when
//     it finally unwinds it leaves speaking / responseCancel / the client
//     state alone — those now belong to its successor
//   - cancelling stops the LLM and TTS from producing any MORE audio
//   - draining discards audio the old response ALREADY queued; cancellation
//     does nothing about the frames sitting in outPCMCh (up to outPCMChSize,
//     ~2s worth), and leaving them there is what makes the caller hear the
//     previous answer keep playing while the new one stacks up behind it
func (p *Pipeline) supersedeResponse() uint64 {
	gen := p.responseGen.Add(1)
	p.cancelResponse()
	p.drainOutbound()
	// The queued audio is gone, so the agent is no longer speaking. The next
	// response re-raises this when its first frame actually reaches the wire.
	p.setSpeaking(false)
	return gen
}

// backchannelGrace is how long after the agent's last frame an incoming final
// still counts as having been spoken over it. STT endpointing sits on a final
// for ~600ms after the caller stops, so an "okay" landing on the agent's
// closing words reaches the agent goroutine well after speaking cleared.
const backchannelGrace = 1500 * time.Millisecond

// setSpeaking updates the speaking flag, stamping the moment agent speech
// ended so agentSpeechRecent can cover the STT endpointing lag.
func (p *Pipeline) setSpeaking(speaking bool) {
	if prev := p.speaking.Swap(speaking); prev && !speaking {
		p.speechEndedAt.Store(time.Now().UnixNano())
	}
}

// agentSpeechRecent reports whether the agent is speaking, or stopped recently
// enough that a caller utterance arriving now was plausibly spoken over it.
func (p *Pipeline) agentSpeechRecent() bool {
	if p.speaking.Load() {
		return true
	}
	endedAt := p.speechEndedAt.Load()
	return endedAt != 0 && time.Since(time.Unix(0, endedAt)) < backchannelGrace
}

// registerResponse installs cancel as the cancel func for generation gen,
// reporting false if gen has already been superseded.
func (p *Pipeline) registerResponse(gen uint64, cancel context.CancelFunc) bool {
	p.responseMu.Lock()
	defer p.responseMu.Unlock()
	if p.responseGen.Load() != gen {
		return false
	}
	if p.responseCancel != nil {
		p.responseCancel()
	}
	p.responseCancel = cancel
	p.responseCancelGen = gen
	return true
}

// finishResponse releases the shared speaking state owned by generation gen.
//
// A superseded response returns without touching anything. This guard is the
// fix for responses talking over each other: a cancelled response unwinds
// asynchronously (its LLM stream has to return first), by which point its
// successor is already registered, and the unconditional cleanup this
// replaced would nil out the successor's cancel func — leaving it immune to
// the next barge-in and audible underneath the turn after it.
func (p *Pipeline) finishResponse(gen uint64) {
	p.responseMu.Lock()
	if p.responseCancelGen == gen {
		p.responseCancel = nil
	}
	stale := p.responseGen.Load() != gen
	p.responseMu.Unlock()
	if stale {
		return
	}

	p.setSpeaking(false)

	// Wait for the outbound PCM queue to drain before signalling "listening",
	// so the sender has RTP-sent every frame before the client is told the
	// agent finished speaking.
	p.waitOutboundDrain(gen)

	// The drain can block for seconds; a new turn may have started inside it,
	// in which case "listening" would contradict the response now speaking.
	if p.responseGen.Load() != gen {
		return
	}
	p.sendEvent(stateMsg{Type: "state", State: "listening"})
}

// cancelResponse cancels any in-progress LLM/TTS response.
func (p *Pipeline) cancelResponse() {
	p.responseMu.Lock()
	if p.responseCancel != nil {
		p.responseCancel()
		p.responseCancel = nil
	}
	p.responseMu.Unlock()
}

// drainOutbound discards any queued outbound PCM frames.
func (p *Pipeline) drainOutbound() {
	for {
		select {
		case <-p.outPCMCh:
		default:
			return
		}
	}
}

// greet synthesizes the greeting text via TTS and pushes PCM to outPCMCh.
// This runs once, right after the pipeline starts.
func (p *Pipeline) greet(text string) {
	log.Printf("[agent] greeting: %s", text)
	if n, ok := p.llmClient.(llm.AssistantNoter); ok {
		n.NoteAssistant(text)
	}
	// NOTE: speaking flag and "speaking" state event are set inside
	// synthesizeSentences when TTS audio is actually produced.

	// The greeting goes through the same ownership handshake as a response so
	// that a caller who starts talking over it can actually cut it off. Run on
	// the pipeline context instead, and cancelResponse has nothing to cancel:
	// the greeting keeps synthesizing underneath the first real answer.
	gen := p.responseGen.Load()
	ctx, cancel := context.WithCancel(p.ctx)
	if !p.registerResponse(gen, cancel) {
		cancel()
		return
	}
	defer func() {
		cancel()
		p.finishResponse(gen)
	}()

	sentences := make(chan string, 1)
	sentences <- text
	close(sentences)

	p.synthesizeSentences(ctx, sentences, time.Time{}, 0)
}

// greetingText returns the appropriate greeting based on call direction.
// For outbound calls it prefers greeting_outgoing, falling back to greeting.
func (p *Pipeline) greetingText() string {
	if p.direction == "outbound" && p.cfg.Pipeline.GreetingOutgoing != "" {
		return p.cfg.Pipeline.GreetingOutgoing
	}
	return p.cfg.Pipeline.Greeting
}
