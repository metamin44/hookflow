// Package observability provides process-local, low-cardinality runtime metrics.
package observability

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// MetricType identifies the Prometheus exposition type of a metric family.
type MetricType string

const (
	TypeCounter   MetricType = "counter"
	TypeGauge     MetricType = "gauge"
	TypeHistogram MetricType = "histogram"

	// maxSeriesPerMetric bounds distinct label combinations stored per metric
	// family to guarantee bounded memory regardless of caller bugs.
	maxSeriesPerMetric = 512

	metricSeriesDroppedTotal = "hookflow_metrics_series_dropped_total"
)

// DefaultHTTPDurationBuckets defines standard Prometheus latency buckets in
// seconds for HTTP request handling.
var DefaultHTTPDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// DefaultSweepDurationBuckets defines Prometheus duration buckets in seconds
// for background sweep and recovery ticks.
var DefaultSweepDurationBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// Label is a bounded, low-cardinality Prometheus label pair.
type Label struct {
	Name  string
	Value string
}

// Sample is one metric observation returned by a pull collector.
type Sample struct {
	Name    string
	Kind    MetricType
	Help    string
	Labels  []Label
	Value   float64
	IsFloat bool
}

type metricMeta struct {
	kind MetricType
	help string
}

type seriesValue struct {
	labels string
	value  atomic.Uint64 // float64 bits for float metrics; atomic.Int64 uses separate type or uint64 cast
	isInt  bool
	intVal atomic.Int64
}

type metricFamily struct {
	mu     sync.RWMutex
	kind   MetricType
	help   string
	series map[string]*seriesValue
}

type histogramSeries struct {
	labels string
	mu     sync.Mutex
	bounds []float64
	counts []uint64 // length == len(bounds); each stores cumulative or per-bucket count
	count  uint64
	sum    float64
}

type histogramFamily struct {
	mu     sync.RWMutex
	help   string
	bounds []float64
	series map[string]*histogramSeries
}

// Metrics contains only fixed labels. Entity identifiers, credentials and
// payloads must never be used as metric labels.
type Metrics struct {
	mu            sync.RWMutex
	values        map[string]*atomic.Int64
	meta          map[string]metricMeta
	families      map[string]*metricFamily
	histograms    map[string]*histogramFamily
	collectors    []func() []Sample
	seriesDropped atomic.Int64
}

// New creates an empty registry.
func New() *Metrics {
	return &Metrics{
		values:     make(map[string]*atomic.Int64),
		meta:       make(map[string]metricMeta),
		families:   make(map[string]*metricFamily),
		histograms: make(map[string]*histogramFamily),
	}
}

// Describe registers explicit TYPE and HELP metadata for a scalar metric name.
func (m *Metrics) Describe(name string, kind MetricType, help string) {
	if m == nil || !validMetricName(name) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureMapsLocked()
	m.meta[name] = metricMeta{kind: kind, help: sanitizeHelp(help)}
}

// Set records an integer gauge value.
func (m *Metrics) Set(name string, value int64) {
	if m == nil || name == metricSeriesDroppedTotal {
		return
	}
	m.counter(name).Store(value)
}

// Get returns the current integer value of a metric (0 if unset or nil).
func (m *Metrics) Get(name string) int64 {
	if m == nil {
		return 0
	}
	if name == metricSeriesDroppedTotal {
		return m.seriesDropped.Load()
	}
	m.mu.RLock()
	value, exists := m.values[name]
	m.mu.RUnlock()
	if !exists {
		return 0
	}
	return value.Load()
}

// Add adds to an integer counter or gauge.
func (m *Metrics) Add(name string, delta int64) {
	if m == nil || name == metricSeriesDroppedTotal {
		return
	}
	m.counter(name).Add(delta)
}

// AddCounter increments a labeled (or unlabeled) integer counter safely up to
// the per-metric series cap. Dropped series increment hookflow_metrics_series_dropped_total.
func (m *Metrics) AddCounter(name, help string, delta int64, labels ...Label) {
	if m == nil || name == metricSeriesDroppedTotal || !validMetricName(name) {
		return
	}
	fam := m.getOrCreateFamily(name, TypeCounter, help)
	labelKey := formatLabels(labels)
	sv := fam.getOrCreateSeries(labelKey, true)
	if sv == nil {
		m.seriesDropped.Add(1)
		return
	}
	sv.intVal.Add(delta)
}

// SetGauge records a labeled (or unlabeled) gauge value safely up to the
// per-metric series cap. NaN and Inf values are ignored; dropped series
// increment hookflow_metrics_series_dropped_total.
func (m *Metrics) SetGauge(name, help string, value float64, labels ...Label) {
	if m == nil || name == metricSeriesDroppedTotal || !validMetricName(name) || math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	fam := m.getOrCreateFamily(name, TypeGauge, help)
	labelKey := formatLabels(labels)
	sv := fam.getOrCreateSeries(labelKey, false)
	if sv == nil {
		m.seriesDropped.Add(1)
		return
	}
	sv.value.Store(math.Float64bits(value))
}

// ObserveHistogram records a latency or duration observation into a true
// cumulative Prometheus histogram family. NaN and Inf values are ignored;
// negative values are clamped to 0. Dropped series increment
// hookflow_metrics_series_dropped_total.
func (m *Metrics) ObserveHistogram(name, help string, value float64, buckets []float64, labels ...Label) {
	if m == nil || name == metricSeriesDroppedTotal || !validMetricName(name) || math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	if value < 0 {
		value = 0
	}
	hf := m.getOrCreateHistogram(name, help, buckets)
	labelKey := formatLabels(labels)
	hs := hf.getOrCreateSeries(labelKey)
	if hs == nil {
		m.seriesDropped.Add(1)
		return
	}
	hs.mu.Lock()
	for i, bound := range hs.bounds {
		if value <= bound {
			hs.counts[i]++
		}
	}
	hs.count++
	hs.sum += value
	hs.mu.Unlock()
}

// RegisterCollector registers a pull-based callback invoked synchronously on
// each /metrics scrape without spawning background goroutines.
//
// If multiple sources emit an identical (name, labels) sample in the same
// scrape, pull collectors override static metric values and later-registered
// collectors overwrite earlier ones deterministically so duplicate samples are
// never emitted.
func (m *Metrics) RegisterCollector(fn func() []Sample) {
	if m == nil || fn == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.collectors = append(m.collectors, fn)
}

func (m *Metrics) ensureMapsLocked() {
	if m.values == nil {
		m.values = make(map[string]*atomic.Int64)
	}
	if m.meta == nil {
		m.meta = make(map[string]metricMeta)
	}
	if m.families == nil {
		m.families = make(map[string]*metricFamily)
	}
	if m.histograms == nil {
		m.histograms = make(map[string]*histogramFamily)
	}
}

func (m *Metrics) counter(name string) *atomic.Int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureMapsLocked()
	value, exists := m.values[name]
	if !exists {
		value = &atomic.Int64{}
		m.values[name] = value
	}
	return value
}

func (m *Metrics) getOrCreateFamily(name string, kind MetricType, help string) *metricFamily {
	m.mu.RLock()
	fam, ok := m.families[name]
	m.mu.RUnlock()
	if ok {
		return fam
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureMapsLocked()
	if fam, ok = m.families[name]; ok {
		return fam
	}
	cleanHelp := sanitizeHelp(help)
	if cleanHelp != "" {
		m.meta[name] = metricMeta{kind: kind, help: cleanHelp}
	}
	fam = &metricFamily{
		kind:   kind,
		help:   cleanHelp,
		series: make(map[string]*seriesValue),
	}
	m.families[name] = fam
	return fam
}

func (f *metricFamily) getOrCreateSeries(labels string, isInt bool) *seriesValue {
	f.mu.RLock()
	sv, ok := f.series[labels]
	f.mu.RUnlock()
	if ok {
		return sv
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if sv, ok = f.series[labels]; ok {
		return sv
	}
	if len(f.series) >= maxSeriesPerMetric {
		return nil
	}
	sv = &seriesValue{labels: labels, isInt: isInt}
	f.series[labels] = sv
	return sv
}

func (m *Metrics) getOrCreateHistogram(name, help string, buckets []float64) *histogramFamily {
	m.mu.RLock()
	hf, ok := m.histograms[name]
	m.mu.RUnlock()
	if ok {
		return hf
	}
	bounds := normalizeBuckets(buckets)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureMapsLocked()
	if hf, ok = m.histograms[name]; ok {
		return hf
	}
	cleanHelp := sanitizeHelp(help)
	if cleanHelp != "" {
		m.meta[name] = metricMeta{kind: TypeHistogram, help: cleanHelp}
	}
	hf = &histogramFamily{
		help:   cleanHelp,
		bounds: bounds,
		series: make(map[string]*histogramSeries),
	}
	m.histograms[name] = hf
	return hf
}

func (hf *histogramFamily) getOrCreateSeries(labels string) *histogramSeries {
	hf.mu.RLock()
	hs, ok := hf.series[labels]
	hf.mu.RUnlock()
	if ok {
		return hs
	}
	hf.mu.Lock()
	defer hf.mu.Unlock()
	if hs, ok = hf.series[labels]; ok {
		return hs
	}
	if len(hf.series) >= maxSeriesPerMetric {
		return nil
	}
	hs = &histogramSeries{
		labels: labels,
		bounds: hf.bounds,
		counts: make([]uint64, len(hf.bounds)),
	}
	hf.series[labels] = hs
	return hs
}

// Handler returns a Prometheus text exposition handler bound strictly to GET
// /metrics without entity labels.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = io.WriteString(w, m.render())
	})
}

type renderedSample struct {
	labels string
	isInt  bool
	intVal int64
	floatV float64
}

type renderedFamily struct {
	kind    MetricType
	help    string
	byLabel map[string]renderedSample
	hist    *histogramFamily
}

func (m *Metrics) render() string {
	if m == nil {
		return ""
	}
	m.mu.RLock()
	valuesSnap := make(map[string]*atomic.Int64, len(m.values))
	for name, value := range m.values {
		valuesSnap[name] = value
	}
	metaSnap := make(map[string]metricMeta, len(m.meta))
	for name, meta := range m.meta {
		metaSnap[name] = meta
	}
	familiesSnap := make(map[string]*metricFamily, len(m.families))
	for name, fam := range m.families {
		familiesSnap[name] = fam
	}
	histSnap := make(map[string]*histogramFamily, len(m.histograms))
	for name, hf := range m.histograms {
		histSnap[name] = hf
	}
	collectorsSnap := make([]func() []Sample, len(m.collectors))
	copy(collectorsSnap, m.collectors)
	m.mu.RUnlock()

	outMap := make(map[string]*renderedFamily, len(valuesSnap)+len(familiesSnap)+len(histSnap)+1)
	ensureFamily := func(name string, defaultKind MetricType, defaultHelp string) *renderedFamily {
		rf, ok := outMap[name]
		if !ok {
			kind := defaultKind
			help := defaultHelp
			if meta, hasMeta := metaSnap[name]; hasMeta {
				if meta.kind != "" {
					kind = meta.kind
				}
				if meta.help != "" {
					help = meta.help
				}
			}
			if kind == "" {
				kind = inferMetricType(name)
			}
			if help == "" {
				help = name + " runtime metric."
			}
			rf = &renderedFamily{
				kind:    kind,
				help:    help,
				byLabel: make(map[string]renderedSample),
			}
			outMap[name] = rf
		} else {
			if rf.help == "" && defaultHelp != "" {
				rf.help = defaultHelp
			}
			if rf.kind == "" && defaultKind != "" {
				rf.kind = defaultKind
			}
		}
		return rf
	}

	for name, atomicVal := range valuesSnap {
		rf := ensureFamily(name, inferMetricType(name), "")
		rf.byLabel[""] = renderedSample{
			labels: "",
			isInt:  true,
			intVal: atomicVal.Load(),
		}
	}

	for name, fam := range familiesSnap {
		rf := ensureFamily(name, fam.kind, fam.help)
		fam.mu.RLock()
		for _, sv := range fam.series {
			if sv.isInt {
				rf.byLabel[sv.labels] = renderedSample{
					labels: sv.labels,
					isInt:  true,
					intVal: sv.intVal.Load(),
				}
			} else {
				rf.byLabel[sv.labels] = renderedSample{
					labels: sv.labels,
					floatV: math.Float64frombits(sv.value.Load()),
				}
			}
		}
		fam.mu.RUnlock()
	}

	for name, hf := range histSnap {
		rf := ensureFamily(name, TypeHistogram, hf.help)
		rf.hist = hf
	}

	// Invoke pull collectors outside m.mu to guarantee zero lock-inversion/deadlock.
	// Deterministic conflict resolution: pull collectors override static entries
	// on identical (name, labels) keys, and later collectors override earlier ones.
	for _, fn := range collectorsSnap {
		if fn == nil {
			continue
		}
		for _, sample := range fn() {
			if sample.Name == metricSeriesDroppedTotal || !validMetricName(sample.Name) || math.IsNaN(sample.Value) || math.IsInf(sample.Value, 0) {
				continue
			}
			if existing, exists := outMap[sample.Name]; exists && existing.kind == TypeHistogram && existing.hist != nil {
				continue
			}
			rf := ensureFamily(sample.Name, sample.Kind, sanitizeHelp(sample.Help))
			labelKey := formatLabels(sample.Labels)
			if _, exists := rf.byLabel[labelKey]; !exists && len(rf.byLabel) >= maxSeriesPerMetric {
				m.seriesDropped.Add(1)
				continue
			}
			rs := renderedSample{
				labels: labelKey,
				isInt:  !sample.IsFloat,
			}
			if rs.isInt {
				rs.intVal = int64(sample.Value)
			} else {
				rs.floatV = sample.Value
			}
			rf.byLabel[labelKey] = rs
		}
	}

	// Always expose the internal overflow counter directly from atomic state so
	// cardinality drops remain visible without risk of recursive cap eviction.
	outMap[metricSeriesDroppedTotal] = &renderedFamily{
		kind: TypeCounter,
		help: "Total metric series dropped after reaching the per-metric cardinality cap.",
		byLabel: map[string]renderedSample{
			"": {
				labels: "",
				isInt:  true,
				intVal: m.seriesDropped.Load(),
			},
		},
	}

	names := make([]string, 0, len(outMap))
	for name := range outMap {
		names = append(names, name)
	}
	sort.Strings(names)

	var out strings.Builder
	for _, name := range names {
		rf := outMap[name]
		if rf.kind == TypeHistogram && rf.hist != nil {
			renderHistogram(&out, name, rf.help, rf.hist)
			continue
		}
		if len(rf.byLabel) == 0 {
			continue
		}
		samples := make([]renderedSample, 0, len(rf.byLabel))
		for _, sample := range rf.byLabel {
			samples = append(samples, sample)
		}
		sort.Slice(samples, func(i, j int) bool {
			return samples[i].labels < samples[j].labels
		})
		fmt.Fprintf(&out, "# HELP %s %s\n# TYPE %s %s\n", name, rf.help, name, rf.kind)
		for _, sample := range samples {
			if sample.isInt {
				fmt.Fprintf(&out, "%s%s %d\n", name, sample.labels, sample.intVal)
			} else {
				fmt.Fprintf(&out, "%s%s %s\n", name, sample.labels, strconv.FormatFloat(sample.floatV, 'g', -1, 64))
			}
		}
	}
	return out.String()
}

func renderHistogram(out *strings.Builder, name, help string, hf *histogramFamily) {
	hf.mu.RLock()
	series := make([]*histogramSeries, 0, len(hf.series))
	for _, hs := range hf.series {
		series = append(series, hs)
	}
	hf.mu.RUnlock()
	if len(series) == 0 {
		return
	}
	sort.Slice(series, func(i, j int) bool {
		return series[i].labels < series[j].labels
	})

	fmt.Fprintf(out, "# HELP %s %s\n# TYPE %s histogram\n", name, help, name)
	for _, hs := range series {
		hs.mu.Lock()
		bounds := hs.bounds
		counts := make([]uint64, len(hs.counts))
		copy(counts, hs.counts)
		totalCount := hs.count
		totalSum := hs.sum
		hs.mu.Unlock()

		for i, bound := range bounds {
			le := strconv.FormatFloat(bound, 'g', -1, 64)
			fmt.Fprintf(out, "%s_bucket%s %d\n", name, appendHistogramLE(hs.labels, le), counts[i])
		}
		fmt.Fprintf(out, "%s_bucket%s %d\n", name, appendHistogramLE(hs.labels, "+Inf"), totalCount)
		fmt.Fprintf(out, "%s_sum%s %s\n", name, hs.labels, strconv.FormatFloat(totalSum, 'g', -1, 64))
		fmt.Fprintf(out, "%s_count%s %d\n", name, hs.labels, totalCount)
	}
}

func inferMetricType(name string) MetricType {
	if strings.HasSuffix(name, "_in_flight") || strings.HasSuffix(name, "_ready") ||
		strings.HasSuffix(name, "_depth") || strings.HasSuffix(name, "_conns") {
		return TypeGauge
	}
	return TypeCounter
}

func sanitizeHelp(help string) string {
	trimmed := strings.TrimSpace(help)
	trimmed = strings.ReplaceAll(trimmed, "{", "(")
	trimmed = strings.ReplaceAll(trimmed, "}", ")")
	trimmed = strings.ReplaceAll(trimmed, "\r", " ")
	trimmed = strings.ReplaceAll(trimmed, "\n", " ")
	return trimmed
}

func validMetricName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		isLetter := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == ':'
		isDigit := b >= '0' && b <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func validLabelName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		isLetter := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
		isDigit := b >= '0' && b <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func formatLabels(labels []Label) string {
	if len(labels) == 0 {
		return ""
	}
	clean := make([]Label, 0, len(labels))
	for _, l := range labels {
		if !validLabelName(l.Name) {
			continue
		}
		clean = append(clean, l)
	}
	if len(clean) == 0 {
		return ""
	}
	sort.Slice(clean, func(i, j int) bool {
		return clean[i].Name < clean[j].Name
	})
	var b strings.Builder
	b.WriteByte('{')
	for i, l := range clean {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(l.Name)
		b.WriteString(`="`)
		b.WriteString(escapeLabelValue(l.Value))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

func escapeLabelValue(v string) string {
	var b strings.Builder
	b.Grow(len(v))
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteByte(' ')
		default:
			if v[i] < 0x20 || v[i] == 0x7f {
				b.WriteByte(' ')
			} else {
				b.WriteByte(v[i])
			}
		}
	}
	return b.String()
}

func appendHistogramLE(existingLabels, le string) string {
	if existingLabels == "" {
		return `{le="` + le + `"}`
	}
	return existingLabels[:len(existingLabels)-1] + `,le="` + le + `"}`
}

func normalizeBuckets(buckets []float64) []float64 {
	src := buckets
	if len(src) == 0 {
		src = DefaultHTTPDurationBuckets
	}
	out := make([]float64, 0, len(src))
	for _, b := range src {
		if math.IsNaN(b) || math.IsInf(b, 0) || b < 0 {
			continue
		}
		out = append(out, b)
	}
	sort.Float64s(out)
	dedup := out[:0]
	for i, b := range out {
		if i == 0 || b != out[i-1] {
			dedup = append(dedup, b)
		}
	}
	return dedup
}
