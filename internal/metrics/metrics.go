// Package metrics defines the observations made by the media runtime.
package metrics

import "time"

type Recorder interface {
	Session(outcome string, duration time.Duration)
	Turn(stage string, ms int64)
	BargeIn()
	Provider(kind, provider, outcome string, duration time.Duration)
	WHIP(result string)
}

// Sink makes the zero value a no-op for embedded servers and test pipelines.
type Sink struct{ Recorder }

func (s Sink) Session(outcome string, duration time.Duration) {
	if s.Recorder != nil {
		s.Recorder.Session(outcome, duration)
	}
}

func (s Sink) Turn(stage string, ms int64) {
	if s.Recorder != nil {
		s.Recorder.Turn(stage, ms)
	}
}

func (s Sink) BargeIn() {
	if s.Recorder != nil {
		s.Recorder.BargeIn()
	}
}

func (s Sink) WHIP(result string) {
	if s.Recorder != nil {
		s.Recorder.WHIP(result)
	}
}

// Request measures a provider operation through completion, including streaming.
func (s Sink) Request(kind, provider string) func(error) {
	if s.Recorder == nil {
		return func(error) {}
	}
	start := time.Now()
	return func(err error) {
		outcome := "ok"
		if err != nil {
			outcome = "error"
		}
		s.Recorder.Provider(kind, provider, outcome, time.Since(start))
	}
}
