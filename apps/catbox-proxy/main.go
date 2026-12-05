package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	maxBody    = 32 << 20
	maxJSONTap = 512 << 10
	maxSSELine = 64 << 10
	idle       = 10 * time.Minute
)

var (
	modelRe  = regexp.MustCompile(`"model"\s*:\s*"([^"]{1,128})"`)
	outcomes = []string{"ok", "busy", "preempted", "wake_timeout", "client_abort", "upstream_4xx", "upstream_5xx", "error"}
	tokTypes = []string{"prompt", "completion"}
	escLabel = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
)

type idleConn struct{ net.Conn }

func (c idleConn) Read(b []byte) (int, error) {
	c.SetReadDeadline(time.Now().Add(idle))
	return c.Conn.Read(b)
}

type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

var (
	errPin       = &apiError{http.StatusBadGateway, "cert_pin_mismatch", "peer certificate mismatch or expired"}
	errBusy      = &apiError{http.StatusServiceUnavailable, "catbox_busy", "catbox is busy"}
	errPreempted = &apiError{http.StatusServiceUnavailable, "catbox_preempted", "catbox inference was preempted"}
)

type histogram struct {
	mu      sync.Mutex
	buckets []float64
	counts  []uint64
	count   uint64
	sum     float64
}

func newHistogram(buckets []float64) *histogram {
	return &histogram{buckets: buckets, counts: make([]uint64, len(buckets))}
}

func (h *histogram) observe(v float64) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return
	}
	h.mu.Lock()
	h.count++
	h.sum += v
	for i, b := range h.buckets {
		if v <= b {
			h.counts[i]++
		}
	}
	h.mu.Unlock()
}

func (h *histogram) write(w io.Writer, name, help string) {
	h.mu.Lock()
	counts := slices.Clone(h.counts)
	count, sum := h.count, h.sum
	h.mu.Unlock()
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s histogram\n", name, help, name)
	for i, b := range h.buckets {
		fmt.Fprintf(w, "%s_bucket{le=\"%s\"} %d\n", name, strconv.FormatFloat(b, 'g', -1, 64), counts[i])
	}
	fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n%s_sum %s\n%s_count %d\n",
		name, count, name, strconv.FormatFloat(sum, 'g', -1, 64), name, count)
}

type metrics struct {
	inflight atomic.Int64
	lastReq  atomic.Int64
	lastWake atomic.Int64

	wakeDur *histogram
	ttfb    *histogram
	reqDur  *histogram

	mu         sync.Mutex
	requests   map[string]uint64
	wol        map[string]uint64
	tokens     map[string]uint64
	tokenDur   map[string]float64
	lastTokSec map[string]float64
}

func newMetrics() *metrics {
	return &metrics{
		wakeDur:    newHistogram([]float64{2, 5, 10, 15, 20, 25, 30, 35, 45}),
		ttfb:       newHistogram([]float64{0.25, 0.5, 1, 2, 5, 10, 20, 40, 80, 160}),
		reqDur:     newHistogram([]float64{0.5, 1, 2, 5, 10, 20, 40, 80, 160, 320, 600}),
		requests:   make(map[string]uint64),
		wol:        map[string]uint64{`result="ok"`: 0, `result="error"`: 0},
		tokens:     make(map[string]uint64),
		tokenDur:   make(map[string]float64),
		lastTokSec: make(map[string]float64),
	}
}

func pairKey(k1, v1, k2, v2 string) string {
	return fmt.Sprintf(`%s="%s",%s="%s"`, k1, escLabel.Replace(v1), k2, escLabel.Replace(v2))
}

func (m *metrics) seedModel(model string) {
	m.mu.Lock()
	for _, o := range outcomes {
		k := pairKey("model", model, "outcome", o)
		if _, ok := m.requests[k]; !ok {
			m.requests[k] = 0
		}
	}
	for _, t := range tokTypes {
		k := pairKey("model", model, "type", t)
		if _, ok := m.tokens[k]; !ok {
			m.tokens[k] = 0
		}
		if _, ok := m.tokenDur[k]; !ok {
			m.tokenDur[k] = 0
		}
	}
	m.mu.Unlock()
}

func (m *metrics) incWol(result string) {
	k := fmt.Sprintf(`result="%s"`, escLabel.Replace(result))
	m.mu.Lock()
	m.wol[k]++
	m.mu.Unlock()
}

func (m *metrics) recordRequest(st *reqState, outcome string, status int) {
	var dur time.Duration
	if !st.upStart.IsZero() {
		dur = time.Since(st.upStart)
	}
	if outcome == "ok" && !st.upStart.IsZero() {
		m.reqDur.observe(dur.Seconds())
		if st.hasTTFB {
			m.ttfb.observe(st.ttfb.Seconds())
		}
	}
	promptTPS, compTPS := st.promptTPS, st.compTPS
	if promptTPS == 0 && st.promptTok > 0 && st.promptSec > 0 {
		promptTPS = float64(st.promptTok) / st.promptSec
	}
	if compTPS == 0 && st.compTok > 0 && st.compSec > 0 {
		compTPS = float64(st.compTok) / st.compSec
	}

	m.mu.Lock()
	m.requests[pairKey("model", st.model, "outcome", outcome)]++
	if st.promptTok > 0 {
		m.tokens[pairKey("model", st.model, "type", "prompt")] += uint64(st.promptTok)
	}
	if st.compTok > 0 {
		m.tokens[pairKey("model", st.model, "type", "completion")] += uint64(st.compTok)
	}
	if validPos(st.promptSec) {
		m.tokenDur[pairKey("model", st.model, "type", "prompt")] += st.promptSec
	}
	if validPos(st.compSec) {
		m.tokenDur[pairKey("model", st.model, "type", "completion")] += st.compSec
	}
	if validPos(promptTPS) {
		m.lastTokSec[pairKey("model", st.model, "type", "prompt")] = promptTPS
	}
	if validPos(compTPS) {
		m.lastTokSec[pairKey("model", st.model, "type", "completion")] = compTPS
	}
	m.mu.Unlock()

	var b strings.Builder
	fmt.Fprintf(&b, "req model=%s status=%d outcome=%s dur=%.2fs", st.model, status, outcome, dur.Seconds())
	if st.hasTTFB {
		fmt.Fprintf(&b, " ttfb=%.2fs", st.ttfb.Seconds())
	}
	if st.promptTok > 0 || st.compTok > 0 {
		fmt.Fprintf(&b, " prompt=%d gen=%d", st.promptTok, st.compTok)
	}
	if validPos(compTPS) {
		fmt.Fprintf(&b, " tps=%.1f", compTPS)
	}
	log.Print(b.String())
}

func validPos(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
}

func writeUintMap(w io.Writer, name, kind, help string, src map[string]uint64) {
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	for _, k := range keys {
		fmt.Fprintf(w, "%s{%s} %d\n", name, k, src[k])
	}
}

func writeFloatMap(w io.Writer, name, kind, help string, src map[string]float64) {
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	for _, k := range keys {
		fmt.Fprintf(w, "%s{%s} %s\n", name, k, strconv.FormatFloat(src[k], 'g', -1, 64))
	}
}

func (m *metrics) serveHTTP(w http.ResponseWriter, _ *http.Request) {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# HELP catbox_proxy_inflight_requests Active proxied inference requests\n# TYPE catbox_proxy_inflight_requests gauge\ncatbox_proxy_inflight_requests %d\n", m.inflight.Load())

	m.mu.Lock()
	requests := copyMap(m.requests)
	wol := copyMap(m.wol)
	tokens := copyMap(m.tokens)
	tokenDur := copyMap(m.tokenDur)
	lastTokSec := copyMap(m.lastTokSec)
	m.mu.Unlock()

	writeUintMap(&buf, "catbox_proxy_requests_total", "counter", "Proxied inference requests by model and outcome", requests)
	writeUintMap(&buf, "catbox_proxy_wol_total", "counter", "Wake-on-LAN magic packets sent by result", wol)
	m.wakeDur.write(&buf, "catbox_proxy_wake_duration_seconds", "Seconds from WoL trigger to catbox ready")
	m.ttfb.write(&buf, "catbox_proxy_ttfb_seconds", "Upstream seconds to first payload token or byte")
	m.reqDur.write(&buf, "catbox_proxy_request_duration_seconds", "Upstream inference request duration in seconds")
	writeUintMap(&buf, "catbox_proxy_tokens_total", "counter", "Inference tokens reported by llama-server", tokens)
	writeFloatMap(&buf, "catbox_proxy_token_duration_seconds_total", "counter", "Prompt and completion eval duration in seconds reported by llama-server", tokenDur)
	if len(lastTokSec) > 0 {
		writeFloatMap(&buf, "catbox_proxy_last_tokens_per_second", "gauge", "Most recent observed tokens per second", lastTokSec)
	}
	if ts := m.lastReq.Load(); ts > 0 {
		fmt.Fprintf(&buf, "# HELP catbox_proxy_last_request_timestamp_seconds Unix timestamp of last inference request\n# TYPE catbox_proxy_last_request_timestamp_seconds gauge\ncatbox_proxy_last_request_timestamp_seconds %d\n", ts)
	}
	if ts := m.lastWake.Load(); ts > 0 {
		fmt.Fprintf(&buf, "# HELP catbox_proxy_last_wake_timestamp_seconds Unix timestamp of last WoL wake\n# TYPE catbox_proxy_last_wake_timestamp_seconds gauge\ncatbox_proxy_last_wake_timestamp_seconds %d\n", ts)
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Write(buf.Bytes())
}

func copyMap[K comparable, V any](src map[K]V) map[K]V {
	dst := make(map[K]V, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

type reqKey struct{}

type reqState struct {
	model      string
	upStart    time.Time
	ttfb       time.Duration
	hasTTFB    bool
	status     int
	completed  bool
	readErr    error
	promptTok  int64
	compTok    int64
	promptSec  float64
	compSec    float64
	promptTPS  float64
	compTPS    float64
	finishOnce sync.Once
	onFinish   func(outcome string, status int)
}

func (st *reqState) finish(outcome string, status int) {
	st.finishOnce.Do(func() {
		st.onFinish(outcome, status)
	})
}

func (st *reqState) markTTFB() {
	if !st.hasTTFB && !st.upStart.IsZero() {
		st.hasTTFB = true
		st.ttfb = time.Since(st.upStart)
	}
}

type streamPayload struct {
	Usage *struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
	Timings *struct {
		PromptN            int64   `json:"prompt_n"`
		PredictedN         int64   `json:"predicted_n"`
		PromptMS           float64 `json:"prompt_ms"`
		PredictedMS        float64 `json:"predicted_ms"`
		PromptPerSecond    float64 `json:"prompt_per_second"`
		PredictedPerSecond float64 `json:"predicted_per_second"`
	} `json:"timings"`
}

func (st *reqState) tapJSON(b []byte) {
	var p streamPayload
	if json.Unmarshal(b, &p) != nil {
		return
	}
	if p.Usage != nil {
		if p.Usage.PromptTokens > 0 {
			st.promptTok = p.Usage.PromptTokens
		}
		if p.Usage.CompletionTokens > 0 {
			st.compTok = p.Usage.CompletionTokens
		}
	}
	if p.Timings != nil {
		if st.promptTok == 0 && p.Timings.PromptN > 0 {
			st.promptTok = p.Timings.PromptN
		}
		if st.compTok == 0 && p.Timings.PredictedN > 0 {
			st.compTok = p.Timings.PredictedN
		}
		if p.Timings.PromptMS > 0 {
			st.promptSec = p.Timings.PromptMS / 1000
		}
		if p.Timings.PredictedMS > 0 {
			st.compSec = p.Timings.PredictedMS / 1000
		}
		if p.Timings.PromptPerSecond > 0 {
			st.promptTPS = p.Timings.PromptPerSecond
		}
		if p.Timings.PredictedPerSecond > 0 {
			st.compTPS = p.Timings.PredictedPerSecond
		}
	}
}

type tapReader struct {
	rc       io.ReadCloser
	st       *reqState
	sse      bool
	line     []byte
	dropLine bool
	buf      []byte
	overflow bool
}

func (t *tapReader) processLine(raw []byte) {
	line := bytes.TrimSuffix(raw, []byte("\r"))
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	payload := bytes.TrimSpace(line[5:])
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return
	}
	t.st.markTTFB()
	if bytes.Contains(payload, []byte(`"usage"`)) || bytes.Contains(payload, []byte(`"timings"`)) {
		t.st.tapJSON(payload)
	}
}

func (t *tapReader) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if n > 0 {
		chunk := p[:n]
		if !t.sse {
			t.st.markTTFB()
			if !t.overflow {
				if len(t.buf)+n <= maxJSONTap {
					t.buf = append(t.buf, chunk...)
				} else {
					t.overflow = true
					t.buf = nil
				}
			}
		} else {
			for len(chunk) > 0 {
				if i := bytes.IndexByte(chunk, '\n'); i >= 0 {
					if !t.dropLine && len(t.line)+i <= maxSSELine {
						t.line = append(t.line, chunk[:i]...)
						t.processLine(t.line)
					}
					t.line = t.line[:0]
					t.dropLine = false
					chunk = chunk[i+1:]
				} else {
					if !t.dropLine && len(t.line)+len(chunk) <= maxSSELine {
						t.line = append(t.line, chunk...)
					} else {
						t.line = t.line[:0]
						t.dropLine = true
					}
					break
				}
			}
		}
	}
	if err == io.EOF {
		if t.sse && !t.dropLine && len(t.line) > 0 {
			t.processLine(t.line)
			t.line = nil
		} else if !t.sse && !t.overflow && len(t.buf) > 0 {
			t.st.tapJSON(t.buf)
			t.buf = nil
		}
		t.st.completed = true
	} else if err != nil {
		t.st.readErr = err
	}
	return n, err
}

func (t *tapReader) Close() error { return t.rc.Close() }

type flight struct {
	done chan struct{}
	err  error
}

type server struct {
	base        string
	key         string
	catbox      *http.Client
	models      atomic.Pointer[[]byte]
	knownMu     sync.RWMutex
	knownModels map[string]struct{}
	metrics     *metrics
	wol         func(context.Context) error
	wakeTimeout time.Duration
	lastWol     time.Time
	mu          sync.Mutex
	flight      *flight
}

func (s *server) addModels(ids []string) {
	s.knownMu.Lock()
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, exists := s.knownModels[id]; !exists {
			s.knownModels[id] = struct{}{}
			s.metrics.seedModel(id)
		}
	}
	s.knownMu.Unlock()
}

func (s *server) isKnownModel(id string) bool {
	if id == "" {
		return false
	}
	s.knownMu.RLock()
	_, ok := s.knownModels[id]
	s.knownMu.RUnlock()
	return ok
}

func (s *server) extractModel(body []byte, contentType string) string {
	if len(body) == 0 || !strings.Contains(contentType, "json") {
		return "unknown"
	}
	if len(body) <= 256<<10 {
		var req struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(body, &req) == nil && s.isKnownModel(req.Model) {
			return req.Model
		}
		return "unknown"
	}
	head := body[:min(len(body), 4096)]
	if m := modelRe.FindSubmatch(head); len(m) == 2 && s.isKnownModel(string(m[1])) {
		return string(m[1])
	}
	if len(body) > 4096 {
		tail := body[len(body)-4096:]
		if m := modelRe.FindSubmatch(tail); len(m) == 2 && s.isKnownModel(string(m[1])) {
			return string(m[1])
		}
	}
	return "unknown"
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	if def == "" {
		log.Fatalf("missing required env: %s", k)
	}
	return def
}

func pinned(path string) *http.Transport {
	b, err := os.ReadFile(path)
	if err != nil {
		log.Fatal(err)
	}
	p, _ := pem.Decode(b)
	if p == nil {
		log.Fatalf("%s: no PEM block", path)
	}
	want, err := x509.ParseCertificate(p.Bytes)
	if err != nil {
		log.Fatalf("%s: %v", path, err)
	}
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return idleConn{c}, nil
		},
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true,
			VerifyConnection: func(cs tls.ConnectionState) error {
				now := time.Now()
				if len(cs.PeerCertificates) == 0 || !cs.PeerCertificates[0].Equal(want) ||
					now.Before(want.NotBefore) || now.After(want.NotAfter) {
					return errPin
				}
				return nil
			},
		},
	}
}

func magic(mac, addr string) func(context.Context) error {
	hw, err := net.ParseMAC(mac)
	if err != nil {
		log.Fatal(err)
	}
	pkt := append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(hw, 16)...)
	return func(ctx context.Context) error {
		c, err := (&net.Dialer{}).DialContext(ctx, "udp", addr)
		if err != nil {
			return err
		}
		defer c.Close()
		_, err = c.Write(pkt)
		return err
	}
}

func reset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func terminal(err error) error {
	if reset(err) {
		return errBusy
	}
	if errors.Is(err, errPin) {
		return errPin
	}
	return nil
}

func outcomeForCode(code string) string {
	switch code {
	case "catbox_busy":
		return "busy"
	case "catbox_wake_timeout":
		return "wake_timeout"
	case "catbox_preempted":
		return "preempted"
	default:
		return "error"
	}
}

func outcomeForStatus(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "ok"
	case status >= 400 && status < 500:
		return "upstream_4xx"
	case status >= 500:
		return "upstream_5xx"
	default:
		return "error"
	}
}

func (s *server) get(path string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	req.Header.Set("Authorization", "Bearer "+s.key)
	res, err := s.catbox.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, b, err
}

func (s *server) healthy() error {
	status, _, err := s.get("/health")
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("health status %d", status)
	}
	return err
}

func (s *server) refresh() {
	status, b, err := s.get("/v1/models")
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err == nil && status == http.StatusOK && json.Unmarshal(b, &list) == nil && len(list.Data) > 0 {
		s.models.Store(&b)
		ids := make([]string, 0, len(list.Data))
		for _, m := range list.Data {
			ids = append(ids, m.ID)
		}
		s.addModels(ids)
		return
	}
	log.Printf("models refresh ignored: status=%d models=%d err=%v", status, len(list.Data), err)
}

func (s *server) wake() error {
	err := s.healthy()
	if err == nil {
		return nil
	}
	if err := terminal(err); err != nil {
		return err
	}
	start := time.Now()
	if time.Since(s.lastWol) >= 30*time.Second {
		log.Print("waking catbox")
		if err := s.wol(context.Background()); err != nil {
			s.metrics.incWol("error")
			return err
		}
		s.metrics.incWol("ok")
		s.metrics.lastWake.Store(time.Now().Unix())
		s.lastWol = time.Now()
	}
	for deadline := time.Now().Add(s.wakeTimeout); time.Now().Before(deadline); {
		time.Sleep(time.Second)
		err := s.healthy()
		if err == nil {
			dur := time.Since(start).Seconds()
			s.metrics.wakeDur.observe(dur)
			log.Printf("catbox inference ready (%.1fs)", dur)
			return nil
		}
		if err := terminal(err); err != nil {
			return err
		}
	}
	return &apiError{http.StatusGatewayTimeout, "catbox_wake_timeout", fmt.Sprintf("catbox did not become ready within %v", s.wakeTimeout)}
}

func (s *server) awake(ctx context.Context) error {
	s.mu.Lock()
	f := s.flight
	if f == nil {
		f = &flight{done: make(chan struct{})}
		s.flight = f
		go func() {
			f.err = s.wake()
			if f.err == nil {
				go s.refresh()
			}
			s.mu.Lock()
			s.flight = nil
			s.mu.Unlock()
			close(f.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func fail(w http.ResponseWriter, err error) (int, string) {
	e := &apiError{http.StatusBadGateway, "proxy_error", "catbox request failed"}
	var mb *http.MaxBytesError
	if errors.As(err, &mb) {
		e.status, e.msg = http.StatusRequestEntityTooLarge, "request body too large"
	}
	errors.As(err, &e)
	log.Printf("%d %s: %v", e.status, e.code, err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": e.msg, "type": "server_error", "code": e.code}})
	return e.status, e.code
}

func main() {
	log.SetFlags(0)
	host, port := env("CATBOX_HOST", ""), env("CATBOX_PORT", "9292")
	key := env("CATBOX_LLM_API_KEY", "")
	wakeTimeout, err := time.ParseDuration(env("WAKE_TIMEOUT", "35s"))
	if err != nil {
		log.Fatal(err)
	}
	transport := pinned("/certs/catbox.crt")
	target := &url.URL{Scheme: "https", Host: net.JoinHostPort(host, port)}
	s := &server{
		base:        target.String(),
		key:         key,
		catbox:      &http.Client{Transport: transport},
		knownModels: make(map[string]struct{}),
		metrics:     newMetrics(),
		wol:         magic(env("CATBOX_MAC", ""), net.JoinHostPort(host, "9")),
		wakeTimeout: wakeTimeout,
	}

	var models []map[string]any
	var seedIDs []string
	for _, id := range strings.FieldsFunc(env("MODELS", ""), func(r rune) bool { return r == ',' || r == ' ' }) {
		models = append(models, map[string]any{"id": id, "object": "model", "created": 1767225600, "owned_by": "catbox"})
		seedIDs = append(seedIDs, id)
	}
	if len(models) == 0 {
		log.Fatal("MODELS lists no model ids")
	}
	s.addModels(seedIDs)
	seed, _ := json.Marshal(map[string]any{"object": "list", "data": models})
	s.models.Store(&seed)
	go s.refresh()

	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Del("X-Api-Key")
			pr.Out.Header.Set("Authorization", "Bearer "+key)
		},
		ModifyResponse: func(resp *http.Response) error {
			if st, ok := resp.Request.Context().Value(reqKey{}).(*reqState); ok {
				st.status = resp.StatusCode
				isSSE := strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream")
				resp.Body = &tapReader{rc: resp.Body, st: st, sse: isSSE}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				if st, ok := r.Context().Value(reqKey{}).(*reqState); ok {
					st.finish("client_abort", 499)
				}
				return
			}
			if reset(err) {
				err = errPreempted
			}
			status, code := fail(w, err)
			if st, ok := r.Context().Value(reqKey{}).(*reqState); ok {
				st.finish(outcomeForCode(code), status)
			}
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	listModels := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(*s.models.Load())
	}
	mux.HandleFunc("GET /v1/models", listModels)
	mux.HandleFunc("GET /models", listModels)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.metrics.inflight.Add(1)
		s.metrics.lastReq.Store(time.Now().Unix())
		st := &reqState{model: "unknown"}
		st.onFinish = func(outcome string, status int) {
			s.metrics.inflight.Add(-1)
			s.metrics.recordRequest(st, outcome, status)
		}
		defer func() {
			if st.completed {
				st.finish(outcomeForStatus(st.status), st.status)
				return
			}
			if r.Context().Err() != nil {
				st.finish("client_abort", 499)
				return
			}
			if reset(st.readErr) {
				st.finish("preempted", http.StatusServiceUnavailable)
				return
			}
			if st.status != 0 {
				st.finish("error", st.status)
				return
			}
			st.finish("error", http.StatusBadGateway)
		}()

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err == nil {
			st.model = s.extractModel(body, r.Header.Get("Content-Type"))
			err = s.awake(r.Context())
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				st.finish("client_abort", 499)
				return
			}
			status, code := fail(w, err)
			st.finish(outcomeForCode(code), status)
			return
		}
		st.upStart = time.Now()
		r = r.WithContext(context.WithValue(r.Context(), reqKey{}, st))
		r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
		proxy.ServeHTTP(w, r)
	})

	metricsAddr := ":" + env("METRICS_PORT", "9090")
	metricsMux := http.NewServeMux()
	metricsMux.HandleFunc("GET /metrics", s.metrics.serveHTTP)
	go func() {
		log.Printf("catbox-proxy metrics listening on %s/metrics", metricsAddr)
		log.Fatal((&http.Server{Addr: metricsAddr, Handler: metricsMux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe())
	}()

	addr := ":" + env("PORT", "8080")
	log.Printf("catbox-proxy listening on %s -> %s", addr, target)
	log.Fatal((&http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe())
}
