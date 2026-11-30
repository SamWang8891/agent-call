// Package metrics defines the Prometheus metrics (plan §16).
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Metrics struct {
	Registry  *prometheus.Registry
	Calls     *prometheus.CounterVec   // mode, priority, end_reason
	PushSecs  prometheus.Histogram     // push sent → hello
	AnswerSec prometheus.Histogram     // hello → answered
	STTSecs   *prometheus.HistogramVec // provider
	TTSSecs   *prometheus.HistogramVec // provider
	TurnGap   prometheus.Histogram     // user stopped talking → next audio starts
}

func New() *Metrics {
	r := prometheus.NewRegistry()
	r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := &Metrics{
		Registry: r,
		Calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "agentcall_calls_total", Help: "Finished calls.",
		}, []string{"mode", "priority", "end_reason"}),
		PushSecs: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "agentcall_push_seconds", Help: "Push sent until the app said hello.",
			Buckets: []float64{.25, .5, 1, 2, 3, 5, 8, 13},
		}),
		AnswerSec: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "agentcall_answer_seconds", Help: "Hello until answered.",
			Buckets: []float64{1, 2, 4, 8, 15, 30, 45, 60},
		}),
		STTSecs: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "agentcall_stt_seconds", Help: "STT request latency.",
			Buckets: []float64{.1, .25, .5, 1, 2, 4, 8},
		}, []string{"provider"}),
		TTSSecs: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "agentcall_tts_seconds", Help: "TTS request latency (one sentence or clip).",
			Buckets: []float64{.1, .25, .5, 1, 2, 4, 8},
		}, []string{"provider"}),
		TurnGap: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "agentcall_turn_gap_seconds", Help: "User finished speaking until the next audio started (how long the processing sound played).",
			Buckets: []float64{.25, .5, 1, 2, 4, 8, 15, 30, 60, 90},
		}),
	}
	r.MustRegister(m.Calls, m.PushSecs, m.AnswerSec, m.STTSecs, m.TTSSecs, m.TurnGap)
	return m
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}
