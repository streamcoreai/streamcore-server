package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	streamcoreai "github.com/streamcoreai/go-sdk"
)

const (
	connectTimeout = 15 * time.Second
	replyTimeout   = 10 * time.Second

	// playoutBuffer is how late a packet may be before the caller hears a
	// gap: a typical jitter buffer.
	playoutBuffer = 60 * time.Millisecond

	pauseAfterReply = time.Second
)

// turnResult is one question and answer, as the caller heard it.
type turnResult struct {
	started    time.Time
	firstAudio time.Duration // from the end of the caller's speech
	gaps       int           // times the reply ran dry while playing
	err        error
}

type caller struct {
	speech      *speech
	replyFrames int
	client      *streamcoreai.Client
	speak       chan struct{}
	spoke       chan time.Time
	arrivals    chan time.Time
}

// separateIPs gives each new session its own client address, which the
// server's limit of 30 sessions per minute and address needs. The addresses
// are from the range reserved for benchmarks (RFC 2544).
type separateIPs struct {
	next  http.RoundTripper
	count atomic.Uint32
}

func (s *separateIPs) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		n := s.count.Add(1)
		r = r.Clone(r.Context())
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("198.18.%d.%d", byte(n>>8), byte(n)))
	}
	return s.next.RoundTrip(r)
}

// dial opens a WHIP session and waits until audio can flow.
func dial(ctx context.Context, endpoint string, s *speech, replyFrames int) (*caller, error) {
	connected := make(chan struct{})
	var once atomic.Bool
	c := &caller{
		speech:      s,
		replyFrames: replyFrames,
		speak:       make(chan struct{}),
		spoke:       make(chan time.Time, 1),
		arrivals:    make(chan time.Time, 4096),
	}
	c.client = streamcoreai.NewClient(streamcoreai.Config{
		WHIPEndpoint: endpoint,
		// One entry without URLs: local calls need no STUN server.
		ICEServers: []webrtc.ICEServer{{}},
		// A dropped call must count as dropped, not come back.
		ReconnectAttempts: -1,
		ResumeAttempts:    -1,
	}, streamcoreai.EventHandler{
		OnStatusChange: func(status streamcoreai.ConnectionStatus) {
			if status == streamcoreai.StatusConnected && once.CompareAndSwap(false, true) {
				close(connected)
			}
		},
	})

	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := c.client.Connect(ctx); err != nil {
		c.client.Disconnect()
		return nil, err
	}
	select {
	case <-connected:
		return c, nil
	case <-ctx.Done():
		c.client.Disconnect()
		return nil, fmt.Errorf("not connected: %w", ctx.Err())
	}
}

// talk holds the conversation, reporting every finished turn. It starts none
// after until, but sees the last one through, so a reply that never comes is
// reported rather than cut off.
func (c *caller) talk(ctx context.Context, until time.Time, report func(turnResult)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go c.send(ctx)
	go c.receive(ctx)
	for time.Now().Before(until) {
		result := c.turn(ctx)
		if ctx.Err() != nil {
			return
		}
		report(result)
		wait(ctx, pauseAfterReply)
	}
}

func (c *caller) turn(ctx context.Context) turnResult {
	// Leftovers of a reply that was given up on.
	for len(c.arrivals) > 0 {
		<-c.arrivals
	}
	result := turnResult{started: time.Now()}

	var end time.Time
	select {
	case c.speak <- struct{}{}:
	case <-ctx.Done():
		return result
	}
	select {
	case end = <-c.spoke:
	case <-ctx.Done():
		return result
	}

	var arrivals []time.Time
	for len(arrivals) < c.replyFrames {
		select {
		case at := <-c.arrivals:
			arrivals = append(arrivals, at)
		case <-time.After(replyTimeout):
			if len(arrivals) == 0 {
				result.err = errors.New("no reply")
			} else {
				result.err = fmt.Errorf("reply stopped after %d of %d packets", len(arrivals), c.replyFrames)
			}
			return result
		case <-ctx.Done():
			return result
		}
	}
	result.firstAudio = arrivals[0].Sub(end)
	if result.firstAudio < 0 {
		result.err = errors.New("the reply started before the caller finished")
	}
	result.gaps = countGaps(arrivals)
	return result
}

// countGaps plays the packets back behind a jitter buffer and counts how often
// the next one had not arrived when it was due. Playback resumes, buffered
// again, once it does.
func countGaps(arrivals []time.Time) int {
	gaps := 0
	var due time.Time
	for i, at := range arrivals {
		if i > 0 && at.After(due) {
			gaps++
		}
		if i == 0 || at.After(due) {
			due = at.Add(playoutBuffer)
		}
		due = due.Add(frameTime)
	}
	return gaps
}

// send is the caller's microphone: a packet every 20 ms, speech when asked
// for and silence otherwise.
func (c *caller) send(ctx context.Context) {
	ticker := time.NewTicker(frameTime)
	defer ticker.Stop()
	packet := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 111}}
	next := len(c.speech.packets)
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.speak:
			next = 0
			continue
		case <-ticker.C:
		}
		speaking := next < len(c.speech.packets)
		packet.Payload = c.speech.silence
		if speaking {
			packet.Payload = c.speech.packets[next]
			next++
		}
		packet.SequenceNumber++
		packet.Timestamp += frameSize
		if err := c.client.LocalTrack.WriteRTP(&packet); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			return
		}
		if speaking && next == len(c.speech.packets) {
			c.spoke <- time.Now()
		}
	}
}

// receive notes when each packet of agent audio arrives. The server sends
// none between replies.
func (c *caller) receive(ctx context.Context) {
	var track *webrtc.TrackRemote
	select {
	case track = <-c.client.RemoteTrackCh:
	case <-ctx.Done():
		return
	}
	for {
		if _, _, err := track.ReadRTP(); err != nil {
			return
		}
		select {
		case c.arrivals <- time.Now():
		case <-ctx.Done():
			return
		}
	}
}
