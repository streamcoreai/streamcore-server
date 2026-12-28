package streamcore

import (
	"context"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/streamcoreai/streamcore-server/internal/metrics"
	"github.com/streamcoreai/streamcore-server/internal/procstat"
)

type collectors struct {
	sessions, whip, requests *prometheus.CounterVec
	duration                 prometheus.Histogram
	turns, latency           *prometheus.HistogramVec
	bargeIns                 prometheus.Counter
}

func newCollectors(reg *prometheus.Registry, active func() int, cpu func() float64) *collectors {
	buckets := []float64{.05, .1, .2, .3, .4, .5, .6, .75, 1, 1.25, 1.5, 1.75, 2, 2.25, 2.5, 2.75, 3, 4, 5, 10, 30, 60}
	c := &collectors{
		sessions: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "streamcore_sessions_total", Help: "Completed sessions by outcome."}, []string{"outcome"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{Name: "streamcore_session_duration_seconds", Help: "Session duration through last connection.", Buckets: []float64{1, 5, 10, 30, 60, 120, 300, 600, 1800, 3600, 7200}}),
		turns:    prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "streamcore_turn_latency_seconds", Help: "Time to each turn milestone.", Buckets: buckets}, []string{"stage"}),
		bargeIns: prometheus.NewCounter(prometheus.CounterOpts{Name: "streamcore_barge_ins_total", Help: "Confirmed caller interruptions."}),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "streamcore_provider_requests_total", Help: "Completed provider operations by outcome."}, []string{"kind", "provider", "outcome"}),
		latency:  prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "streamcore_provider_latency_seconds", Help: "Provider operation duration including streaming.", Buckets: buckets}, []string{"kind", "provider"}),
		whip:     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "streamcore_whip_requests_total", Help: "WHIP session requests by result."}, []string{"result"}),
	}
	reg.MustRegister(c.sessions, c.duration, c.turns, c.bargeIns, c.requests, c.latency, c.whip,
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "streamcore_sessions_active", Help: "Live sessions including those awaiting resume."}, func() float64 { return float64(active()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "streamcore_process_cpu_percent", Help: "Process CPU usage averaged across cores."}, cpu))
	return c
}

func (c *collectors) Session(outcome string, duration time.Duration) {
	c.sessions.WithLabelValues(outcome).Inc()
	c.duration.Observe(duration.Seconds())
}
func (c *collectors) Turn(stage string, ms int64) {
	c.turns.WithLabelValues(stage).Observe(float64(ms) / 1000)
}
func (c *collectors) BargeIn()           { c.bargeIns.Inc() }
func (c *collectors) WHIP(result string) { c.whip.WithLabelValues(result).Inc() }
func (c *collectors) Provider(kind, provider, outcome string, duration time.Duration) {
	// Session hooks may override provider names with arbitrary input.
	switch kind {
	case "stt":
		provider = knownProvider(sttProviders, provider)
	case "llm":
		provider = knownProvider(llmProviders, provider)
	case "tts":
		provider = knownProvider(ttsProviders, provider)
	}
	if provider == "" {
		provider = "unknown"
	}
	c.requests.WithLabelValues(kind, provider, outcome).Inc()
	c.latency.WithLabelValues(kind, provider).Observe(duration.Seconds())
}

func (s *Server) startMetrics(bind string) error {
	if bind == "" {
		return nil
	}
	ln, err := net.Listen("tcp", bind)
	if err != nil {
		return err
	}
	reg := prometheus.NewRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	sampler := procstat.New(ctx)
	s.sessions.Metrics = metrics.Sink{Recorder: newCollectors(reg, s.sessions.Count, sampler.CPUPercent)}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	s.metrics = &http.Server{Addr: ln.Addr().String(), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func(srv *http.Server) {
		defer cancel()
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("metrics server: %v", err)
		}
	}(s.metrics)
	return nil
}
