package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

// delays is how long each mock provider takes to answer.
type delays struct {
	stt time.Duration // from the end of speech to the final transcript
	llm time.Duration // to the first token
	tts time.Duration // to the first audio
}

// startMocks serves all three providers on one local port, in the protocols
// the server already speaks: the Moonshine sidecars for STT and TTS, and the
// HTTP agent for the LLM. The server runs its real adapters against them.
func startMocks(d delays, reply []byte) (addr string, stop func(), err error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/stt", func(w http.ResponseWriter, r *http.Request) { serveSTT(w, r, d.stt) })
	mux.HandleFunc("/agent", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !wait(r.Context(), d.llm) {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// One sentence, so one TTS request with the whole reply in it.
		for _, word := range []string{"This", " is", " the", " reply."} {
			_, _ = fmt.Fprintf(w, "data: {\"delta\": %q}\n\n", word)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	mux.HandleFunc("/v1/speak", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !wait(r.Context(), d.tts) {
			return
		}
		_, _ = w.Write(reply)
	})

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(listener) }()
	return listener.Addr().String(), func() { _ = srv.Close() }, nil
}

func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

// serveSTT listens for speech and, once it has been followed by delay of
// quiet, sends a final transcript. Partials go out along the way, as they do
// from a streaming provider.
func serveSTT(w http.ResponseWriter, r *http.Request, delay time.Duration) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()

	const partialEvery = 500 * time.Millisecond
	var spoken, quiet, nextPartial time.Duration
	turn := 0
	send := func(final bool) error {
		// The turn number matters: the server drops a repeated final.
		text := fmt.Sprintf("this is what the caller said in turn %d", turn)
		if final {
			text += "."
		} else {
			text += fmt.Sprintf(" up to part %d", nextPartial/partialEvery)
		}
		return conn.WriteJSON(map[string]any{
			"type": "Results", "is_final": final, "speech_final": final,
			"channel": map[string]any{"alternatives": []any{map[string]any{"transcript": text}}},
		})
	}

	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if kind != websocket.BinaryMessage {
			continue
		}
		pcm := make([]int16, len(data)/2)
		for i := range pcm {
			pcm[i] = int16(binary.LittleEndian.Uint16(data[2*i:]))
		}
		length := time.Duration(len(pcm)) * time.Second / 16000

		if rms(pcm) > quietRMS {
			spoken += length
			quiet = 0
		} else if spoken > 0 {
			quiet += length
		}
		switch {
		case spoken > 0 && quiet >= delay:
			turn++
			err = send(true)
			spoken, quiet, nextPartial = 0, 0, 0
		case spoken >= nextPartial+partialEvery:
			nextPartial += partialEvery
			err = send(false)
		}
		if err != nil {
			return
		}
	}
}
