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

// StartServer binds and serves metrics. A bind failure is returned rather than
// silently disabling observability.
func StartServer(ctx context.Context, address string, metrics *Metrics, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if metrics == nil {
		metrics = New()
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
		Handler: metrics.Handler(), ReadHeaderTimeout: 5 * time.Second,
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
