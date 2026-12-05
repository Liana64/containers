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
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	maxBody = 32 << 20
	idle    = 10 * time.Minute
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

type flight struct {
	done chan struct{}
	err  error
}

type server struct {
	base        string
	key         string
	catbox      *http.Client
	models      atomic.Pointer[[]byte]
	wol         func(context.Context) error
	wakeTimeout time.Duration
	lastWol     time.Time
	mu          sync.Mutex
	flight      *flight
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

func wol(host, user, pass, uuid string) func(context.Context) error {
	c := &http.Client{Transport: pinned("/certs/opnsense.crt"), Timeout: 5 * time.Second}
	body, _ := json.Marshal(map[string]string{"uuid": uuid})
	return func(ctx context.Context) error {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/api/wol/wol/set", bytes.NewReader(body))
		req.SetBasicAuth(user, pass)
		req.Header.Set("Content-Type", "application/json")
		res, err := c.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode/100 != 2 {
			msg, _ := io.ReadAll(io.LimitReader(res.Body, 200))
			return fmt.Errorf("OPNsense WoL HTTP %d: %s", res.StatusCode, msg)
		}
		return nil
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
		Data []json.RawMessage `json:"data"`
	}
	if err == nil && status == http.StatusOK && json.Unmarshal(b, &list) == nil && len(list.Data) > 0 {
		s.models.Store(&b)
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
	if time.Since(s.lastWol) >= 30*time.Second {
		log.Print("waking catbox")
		if err := s.wol(context.Background()); err != nil {
			return err
		}
		s.lastWol = time.Now()
	}
	for deadline := time.Now().Add(s.wakeTimeout); time.Now().Before(deadline); {
		time.Sleep(time.Second)
		err := s.healthy()
		if err == nil {
			log.Print("catbox inference ready")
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

func fail(w http.ResponseWriter, err error) {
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
}

func main() {
	log.SetFlags(0)
	host, port := env("CATBOX_HOST", ""), env("CATBOX_PORT", "9292")
	key := env("CATBOX_LLM_API_KEY", "")
	wakeTimeout, err := time.ParseDuration(env("WAKE_TIMEOUT", "35s"))
	if err != nil {
		log.Fatal(err)
	}
	opnsense := env("OPNSENSE_HOST", "")
	transport := pinned("/certs/catbox.crt")
	target := &url.URL{Scheme: "https", Host: net.JoinHostPort(host, port)}
	s := &server{
		base:        target.String(),
		key:         key,
		catbox:      &http.Client{Transport: transport},
		wol:         wol(opnsense, env("CATBOX_WOL_KEY", ""), env("CATBOX_WOL_SECRET", ""), env("CATBOX_WOL_UUID", "")),
		wakeTimeout: wakeTimeout,
	}
	if mac := os.Getenv("CATBOX_MAC"); mac != "" {
		s.wol = magic(mac, net.JoinHostPort(host, "9"))
	}

	var models []map[string]any
	for _, id := range strings.FieldsFunc(env("MODELS", ""), func(r rune) bool { return r == ',' || r == ' ' }) {
		models = append(models, map[string]any{"id": id, "object": "model", "created": 1767225600, "owned_by": "catbox"})
	}
	if len(models) == 0 {
		log.Fatal("MODELS lists no model ids")
	}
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
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if reset(err) {
				err = errPreempted
			}
			fail(w, err)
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
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err == nil {
			err = s.awake(r.Context())
		}
		if err != nil {
			fail(w, err)
			return
		}
		r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
		proxy.ServeHTTP(w, r)
	})

	addr := ":" + env("PORT", "8080")
	log.Printf("catbox-proxy listening on %s -> %s (WoL via %s)", addr, target, opnsense)
	log.Fatal((&http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe())
}
