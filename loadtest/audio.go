package main

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/godeps/opus"
)

const (
	sampleRate = 48000
	frameTime  = 20 * time.Millisecond
	frameSize  = sampleRate / 50

	// quietRMS separates speech from the pauses inside it.
	quietRMS = 300
)

//go:embed testdata/speech.wav
var speechWAV []byte

// speech is what every caller says. It is encoded once and shared, so the
// callers cost little next to the server they are measuring.
type speech struct {
	pcm     []int16
	packets [][]byte
	silence []byte
}

func loadSpeech() (*speech, error) {
	pcm, err := readWAV(speechWAV)
	if err != nil {
		return nil, fmt.Errorf("speech.wav: %w", err)
	}
	enc, err := opus.NewEncoder(sampleRate, 1, opus.AppVoIP)
	if err != nil {
		return nil, err
	}
	encode := func(frame []int16) ([]byte, error) {
		buf := make([]byte, 1500)
		n, err := enc.Encode(frame, buf)
		return buf[:n], err
	}

	s := &speech{pcm: pcm}
	for i := 0; i+frameSize <= len(pcm); i += frameSize {
		packet, err := encode(pcm[i : i+frameSize])
		if err != nil {
			return nil, err
		}
		s.packets = append(s.packets, packet)
	}
	// The first silent packets still carry the end of the speech.
	for range 10 {
		if s.silence, err = encode(make([]int16, frameSize)); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// readWAV returns the samples of a 48 kHz mono 16-bit WAV file.
func readWAV(data []byte) ([]int16, error) {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, errors.New("not a WAV file")
	}
	formatOK := false
	for rest := data[12:]; len(rest) >= 8; {
		id, size := string(rest[:4]), int(binary.LittleEndian.Uint32(rest[4:8]))
		if size > len(rest)-8 {
			return nil, errors.New("truncated")
		}
		body := rest[8 : 8+size]
		switch id {
		case "fmt ":
			formatOK = size >= 16 &&
				binary.LittleEndian.Uint16(body) == 1 &&
				binary.LittleEndian.Uint16(body[2:]) == 1 &&
				binary.LittleEndian.Uint32(body[4:]) == sampleRate &&
				binary.LittleEndian.Uint16(body[14:]) == 16
		case "data":
			if !formatOK {
				return nil, errors.New("want 48 kHz mono 16-bit PCM")
			}
			pcm := make([]int16, size/2)
			return pcm, binary.Read(bytes.NewReader(body), binary.LittleEndian, pcm)
		}
		rest = rest[min(8+size+size%2, len(rest)):]
	}
	return nil, errors.New("no audio data")
}

func rms(pcm []int16) float64 {
	if len(pcm) == 0 {
		return 0
	}
	var sum float64
	for _, v := range pcm {
		sum += float64(v) * float64(v)
	}
	return math.Sqrt(sum / float64(len(pcm)))
}

// longestPause is the longest quiet stretch inside the speech. An STT that
// finalised any sooner would split one sentence into two turns.
func (s *speech) longestPause() time.Duration {
	var longest, current time.Duration
	for i := 0; i+frameSize <= len(s.pcm); i += frameSize {
		if rms(s.pcm[i:i+frameSize]) > quietRMS {
			current = 0
			continue
		}
		current += frameTime
		longest = max(longest, current)
	}
	return longest
}

// reply is the agent's audio as the TTS sends it: the same speech at 16 kHz,
// repeated to the wanted length.
func (s *speech) reply(length time.Duration) []byte {
	out := make([]byte, 0, int(length.Seconds()*16000)*2)
	for i := 0; len(out) < cap(out); i += 3 {
		out = binary.LittleEndian.AppendUint16(out, uint16(s.pcm[i%len(s.pcm)]))
	}
	return out
}
