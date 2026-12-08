package web

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type appMetrics struct {
	registry *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func newAppMetrics(app *App) *appMetrics {
	m := &appMetrics{
		registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "multisender_http_requests_total", Help: "Completed HTTP requests.",
		}, []string{"route", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "multisender_http_request_duration_seconds", Help: "HTTP request duration by route.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2, 5, 10, 20},
		}, []string{"route"}),
	}
	m.registry.MustRegister(prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}), m.requests, m.duration, newStoreMetrics(app))
	return m
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(data)
}

func (m *appMetrics) observe(handler http.Handler, w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	wrapped := &statusWriter{ResponseWriter: w}
	handler.ServeHTTP(wrapped, r)
	route := r.Pattern
	if route == "" {
		route = "unmatched"
	}
	if wrapped.status == 0 {
		wrapped.status = http.StatusOK
	}
	m.requests.WithLabelValues(route, strconv.Itoa(wrapped.status)).Inc()
	m.duration.WithLabelValues(route).Observe(time.Since(start).Seconds())
}

func (a *App) MetricsHandler() http.Handler {
	if a.metrics == nil {
		return http.NotFoundHandler()
	}
	return promhttp.HandlerFor(a.metrics.registry, promhttp.HandlerOpts{MaxRequestsInFlight: 4, Timeout: 4 * time.Second})
}

func (a *App) adminMetrics(w http.ResponseWriter, r *http.Request, _ session) {
	a.MetricsHandler().ServeHTTP(w, r)
}

type storeMetrics struct {
	app                                 *App
	delivery, scrapeOK, postgres, redis *prometheus.Desc
	mu                                  sync.Mutex
	nextScrape                          time.Time
	deliveryMetrics                     []prometheus.Metric
	lastOK                              float64
}

func newStoreMetrics(app *App) *storeMetrics {
	return &storeMetrics{
		app:      app,
		delivery: prometheus.NewDesc("multisender_mail_deliveries", "Stored delivery statuses by gateway, configured sender and domain.", []string{"gateway", "sender", "sender_domain", "mode", "status", "exclusion"}, nil),
		scrapeOK: prometheus.NewDesc("multisender_delivery_snapshot_success", "Whether the last delivery snapshot was read successfully.", nil, nil),
		postgres: prometheus.NewDesc("multisender_postgres_pool_connections", "PostgreSQL connection pool by state.", []string{"state"}, nil),
		redis:    prometheus.NewDesc("multisender_redis_pool_connections", "Redis connection pool by state.", []string{"state"}, nil),
	}
}

func (m *storeMetrics) Describe(ch chan<- *prometheus.Desc) {
	ch <- m.delivery
	ch <- m.scrapeOK
	ch <- m.postgres
	ch <- m.redis
}

func (m *storeMetrics) Collect(ch chan<- prometheus.Metric) {
	if m.app.Store.DB != nil {
		stat := m.app.Store.DB.Stat()
		for state, amount := range map[string]int32{"idle": stat.IdleConns(), "acquired": stat.AcquiredConns(), "total": stat.TotalConns(), "max": stat.MaxConns()} {
			ch <- prometheus.MustNewConstMetric(m.postgres, prometheus.GaugeValue, float64(amount), state)
		}
	}
	if m.app.Redis != nil {
		stat := m.app.Redis.PoolStats()
		for state, amount := range map[string]uint32{"idle": stat.IdleConns, "total": stat.TotalConns} {
			ch <- prometheus.MustNewConstMetric(m.redis, prometheus.GaugeValue, float64(amount), state)
		}
	}
	snapshot, success := m.deliverySnapshot()
	ch <- prometheus.MustNewConstMetric(m.scrapeOK, prometheus.GaugeValue, success)
	for _, metric := range snapshot {
		ch <- metric
	}
}

func (m *storeMetrics) deliverySnapshot() ([]prometheus.Metric, float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.app.Store.DB == nil || time.Now().Before(m.nextScrape) {
		return m.deliveryMetrics, m.lastOK
	}
	m.nextScrape = time.Now().Add(30 * time.Second)
	m.lastOK = 0

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows, err := m.app.Store.DB.Query(ctx, `
		SELECT c.gateway, CASE WHEN c.sender_address = ANY($1) THEN c.sender_address ELSE '' END,
			lower(split_part(c.sender_address, '@', 2)), c.mode, d.status, d.exclusion_reason, sum(d.amount)
		FROM campaign_delivery_counts d JOIN campaigns c ON c.id = d.campaign_id
		WHERE d.amount > 0
		GROUP BY 1, 2, 3, 4, 5, 6`, m.app.allSenderAddresses())
	if err != nil {
		return m.deliveryMetrics, m.lastOK
	}
	defer rows.Close()
	var result []prometheus.Metric
	for rows.Next() {
		var gateway, sender, domain, mode, status, exclusion string
		var amount int64
		if err := rows.Scan(&gateway, &sender, &domain, &mode, &status, &exclusion, &amount); err != nil {
			return m.deliveryMetrics, m.lastOK
		}
		result = append(result, prometheus.MustNewConstMetric(m.delivery, prometheus.GaugeValue, float64(amount), gateway, sender, domain, mode, status, exclusion))
	}
	if rows.Err() == nil {
		m.deliveryMetrics, m.lastOK = result, 1
	}
	return m.deliveryMetrics, m.lastOK
}
