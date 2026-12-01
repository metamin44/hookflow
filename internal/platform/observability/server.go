package observability

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// Server exposes process-local metrics. It has no entity-ID labels.
type Server struct {
	http      *http.Server
	ln        net.Listener
	done      chan struct{}
	watchDone chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// StartServer binds and serves the process-local /metrics endpoint strictly
// on the exact /metrics path. A bind failure is returned rather than silently
// disabling observability.
func StartServer(ctx context.Context, address string, metrics *Metrics, logger *slog.Logger) (*Server, error) {
	if metrics == nil {
		metrics = New()
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics.Handler())
	return startHTTPServer(ctx, address, mux, logger)
}

// StartOperationalServer binds an internal operational HTTP server exposing:
//   - GET /metrics: Prometheus text exposition
//   - GET /health/live: process liveness (always 200 while serving)
//   - GET /health/ready: dependency readiness (200 if readiness check returns nil, 503 otherwise)
func StartOperationalServer(ctx context.Context, address string, metrics *Metrics, readiness func(context.Context) error, logger *slog.Logger) (*Server, error) {
	if metrics == nil {
		metrics = New()
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics.Handler())
	mux.HandleFunc("/health/live", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health/live" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeProbeJSON(w, http.StatusMethodNotAllowed, `{"error":"method_not_allowed"}`+"\n")
			return
		}
		writeProbeJSON(w, http.StatusOK, `{"status":"ok"}`+"\n")
	})
	mux.HandleFunc("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health/ready" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeProbeJSON(w, http.StatusMethodNotAllowed, `{"error":"method_not_allowed"}`+"\n")
			return
		}
		if readiness != nil {
			probeCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			err := readiness(probeCtx)
			cancel()
			if err != nil {
				writeProbeJSON(w, http.StatusServiceUnavailable, `{"status":"unavailable"}`+"\n")
				return
			}
		}
		writeProbeJSON(w, http.StatusOK, `{"status":"ready"}`+"\n")
	})
	return startHTTPServer(ctx, address, mux, logger)
}

func startHTTPServer(ctx context.Context, address string, mux *http.ServeMux, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen metrics: %w", err)
	}
	if tcpAddr, ok := listener.Addr().(*net.TCPAddr); !ok || tcpAddr.IP.IsUnspecified() {
		_ = listener.Close()
		return nil, errors.New("metrics listener must not bind an unspecified address")
	}

	server := &http.Server{
		Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second,
	}
	result := &Server{
		http:      server,
		ln:        listener,
		done:      make(chan struct{}),
		watchDone: make(chan struct{}),
	}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server failed", "error_class", "internal")
		}
	}()
	// #nosec G118 -- shutdown must use a fresh bounded context after the parent run context is canceled.
	go func() {
		defer close(result.watchDone)
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = result.Close(shutdownCtx)
		case <-result.done:
		}
	}()
	logger.Info("metrics server listening", "addr", listener.Addr().String())
	return result, nil
}

// Addr returns the bound listener address for diagnostics and tests.
func (s *Server) Addr() string {
	if s == nil || s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Close gracefully stops the metrics listener and releases the context-watcher
// goroutine even when called before the startup context is canceled.
func (s *Server) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.closeOnce.Do(func() {
		close(s.done)
		s.closeErr = s.http.Shutdown(ctx)
	})
	return s.closeErr
}

func writeProbeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
