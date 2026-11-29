package messaging

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/metamin44/hookflow/internal/platform/config"
)

// Dial opens an application-managed AMQP(S) connection. Library recovery is
// deliberately disabled: callers own reconnect, topology re-verification, and
// publisher channel generations.
func Dial(ctx context.Context, cfg config.RabbitMQ) (*amqp.Connection, error) {
	if ctx == nil {
		return nil, errors.New("dial rabbitmq: context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("dial rabbitmq: %w", err)
	}
	if cfg.Heartbeat <= 0 {
		return nil, errors.New("dial rabbitmq: heartbeat must be positive")
	}
	if cfg.ConnectTimeout <= 0 {
		return nil, errors.New("dial rabbitmq: connect timeout must be positive")
	}
	uri, err := parseRabbitURI(cfg.URI)
	if err != nil {
		return nil, err
	}
	if cfg.Mode == config.ModeProduction && uri.Scheme != "amqps" {
		return nil, errors.New("dial rabbitmq: production requires amqps")
	}

	var tlsConfig *tls.Config
	if uri.Scheme == "amqps" {
		tlsConfig, err = buildTLSConfig(uri.Host, cfg.CACertPath)
		if err != nil {
			return nil, fmt.Errorf("dial rabbitmq: %w", err)
		}
	}

	dialer := &net.Dialer{Timeout: cfg.ConnectTimeout}
	var handshakeDone chan struct{}
	dial := func(network, address string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		deadline := time.Now().Add(cfg.ConnectTimeout)
		if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
			deadline = contextDeadline
		}
		if err := conn.SetDeadline(deadline); err != nil {
			_ = conn.Close()
			return nil, err
		}

		handshakeDone = make(chan struct{})
		done := handshakeDone
		go func() {
			select {
			case <-ctx.Done():
				_ = conn.Close()
			case <-done:
			}
		}()
		return conn, nil
	}

	properties := amqp.NewConnectionProperties()
	if cfg.ConnectionName != "" {
		properties["connection_name"] = cfg.ConnectionName
	}
	conn, err := amqp.DialConfig(cfg.URI, amqp.Config{
		Heartbeat:       cfg.Heartbeat,
		TLSClientConfig: tlsConfig,
		Dial:            dial,
		Recovery:        nil,
		Properties:      properties,
	})
	if handshakeDone != nil {
		close(handshakeDone)
	}
	if err != nil {
		if contextErr := dialContextError(ctx); contextErr != nil {
			return nil, fmt.Errorf("dial rabbitmq: %w", contextErr)
		}
		return nil, errors.New("dial rabbitmq: connection or handshake failed")
	}
	if err := dialContextError(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("dial rabbitmq: %w", err)
	}
	return conn, nil
}

// buildTLSConfig returns a TLS >= 1.2 client config with certificate
// verification enabled (never InsecureSkipVerify) and an optional custom PEM CA
// bundle.
func buildTLSConfig(serverName, caCertPath string) (*tls.Config, error) {
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: serverName,
	}
	if strings.TrimSpace(caCertPath) == "" {
		return tlsConfig, nil
	}
	if strings.ContainsAny(caCertPath, "\x00\r\n") {
		return nil, errors.New("invalid CA certificate path")
	}
	// #nosec G304 -- operator-configured CA certificate path from HOOKFLOW_RABBITMQ_CA_CERT.
	pemBytes, err := os.ReadFile(caCertPath)
	if err != nil {
		return nil, errors.New("read CA certificate file failed")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, errors.New("parse CA certificate PEM failed")
	}
	tlsConfig.RootCAs = pool
	return tlsConfig, nil
}

// dialContextError reports the context error that ended a dial attempt. The
// socket deadline may equal the context deadline, so a reached deadline is
// authoritative even when the context timer has not yet published Err.
func dialContextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// ConnectAndEnsure dials, actively declares and verifies the topology, and
// ensures/verifies the management-visible dead-letter policy. Intended for
// privileged broker bootstrap (cmd/broker-bootstrap apply) and test harnesses;
// runtime processes must use ConnectAndVerifyPassive.
func ConnectAndEnsure(ctx context.Context, cfg config.RabbitMQ) (*amqp.Connection, error) {
	setupCtx, cancel := context.WithTimeout(ctx, cfg.ConnectTimeout)
	defer cancel()
	conn, err := Dial(setupCtx, cfg)
	if err != nil {
		return nil, err
	}
	stopWatch := WatchConnectionContext(setupCtx, conn)
	defer stopWatch()
	if err := EnsureTopology(setupCtx, conn, cfg); err != nil {
		_ = CloseChannelAndConnection(conn, nil, cfg.ConnectTimeout)
		return nil, fmt.Errorf("ensure rabbitmq topology: %w", err)
	}
	if err := EnsurePolicy(setupCtx, cfg); err != nil {
		_ = CloseChannelAndConnection(conn, nil, cfg.ConnectTimeout)
		return nil, fmt.Errorf("ensure rabbitmq policy: %w", err)
	}
	if err := setupCtx.Err(); err != nil {
		_ = CloseChannelAndConnection(conn, nil, cfg.ConnectTimeout)
		return nil, fmt.Errorf("ensure rabbitmq setup: %w", err)
	}
	return conn, nil
}

// ConnectAndVerifyPassive dials and performs AMQP-only passive existence checks
// for HookFlow's exchanges and queues without requiring configure permission or
// Management HTTP API access. Any failure closes the connection.
func ConnectAndVerifyPassive(ctx context.Context, cfg config.RabbitMQ) (*amqp.Connection, error) {
	setupCtx, cancel := context.WithTimeout(ctx, cfg.ConnectTimeout)
	defer cancel()
	conn, err := Dial(setupCtx, cfg)
	if err != nil {
		return nil, err
	}
	stopWatch := WatchConnectionContext(setupCtx, conn)
	defer stopWatch()
	if err := VerifyTopologyPassive(setupCtx, conn); err != nil {
		_ = CloseChannelAndConnection(conn, nil, cfg.ConnectTimeout)
		return nil, fmt.Errorf("verify rabbitmq topology: %w", err)
	}
	if err := setupCtx.Err(); err != nil {
		_ = CloseChannelAndConnection(conn, nil, cfg.ConnectTimeout)
		return nil, fmt.Errorf("verify rabbitmq setup: %w", err)
	}
	return conn, nil
}

// ConnectAndVerifyBootstrap dials, performs passive AMQP topology checks, and
// runs a read-only management API audit of the policy, queues, and exchanges
// without mutating broker state.
func ConnectAndVerifyBootstrap(ctx context.Context, cfg config.RabbitMQ) error {
	setupCtx, cancel := context.WithTimeout(ctx, cfg.ConnectTimeout)
	defer cancel()
	conn, err := Dial(setupCtx, cfg)
	if err != nil {
		return err
	}
	stopWatch := WatchConnectionContext(setupCtx, conn)
	defer stopWatch()
	if err := VerifyTopologyPassive(setupCtx, conn); err != nil {
		_ = CloseChannelAndConnection(conn, nil, cfg.ConnectTimeout)
		return fmt.Errorf("verify rabbitmq topology: %w", err)
	}
	if err := CloseChannelAndConnection(conn, nil, cfg.ConnectTimeout); err != nil {
		return fmt.Errorf("close rabbitmq connection: %w", err)
	}
	if err := VerifyPolicy(setupCtx, cfg); err != nil {
		return fmt.Errorf("verify rabbitmq policy: %w", err)
	}
	if err := setupCtx.Err(); err != nil {
		return fmt.Errorf("verify rabbitmq bootstrap: %w", err)
	}
	return nil
}

// WatchConnectionContext interrupts AMQP I/O on cancellation independently of
// application/channel ownership mutexes. The library's context-taking publish
// API does not interrupt an already-blocked socket write. Stop the watch after
// the guarded operation completes; an interrupted connection is never reused.
func WatchConnectionContext(ctx context.Context, conn *amqp.Connection) func() {
	if conn == nil {
		return func() {}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.CloseDeadline(time.Now()) })
	return func() { stop() }
}

// CloseChannelAndConnection closes the channel first on the normal path, but
// independently aborts the connection if channel RPC or settlement stalls. Both
// phases share one absolute deadline, including waiting for ownership locks.
func CloseChannelAndConnection(conn *amqp.Connection, channel *amqp.Channel, budget time.Duration) error {
	if conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	stopWatch := WatchConnectionContext(ctx, conn)
	defer stopWatch()
	var closeErr error
	if channel != nil {
		if err := channel.Close(); err != nil && !errors.Is(err, amqp.ErrClosed) {
			closeErr = errors.New("close rabbitmq channel failed")
		}
	}
	deadline, _ := ctx.Deadline()
	if err := conn.CloseDeadline(deadline); err != nil && !errors.Is(err, amqp.ErrClosed) {
		closeErr = errors.New("close rabbitmq connection failed")
	}
	return closeErr
}

func parseRabbitURI(raw string) (amqp.URI, error) {
	const invalid = "dial rabbitmq: invalid AMQP URI"
	if raw == "" || strings.TrimSpace(raw) != raw {
		return amqp.URI{}, errors.New(invalid)
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.Hostname() == "" {
		return amqp.URI{}, errors.New(invalid)
	}
	if parsed.Scheme != "amqp" && parsed.Scheme != "amqps" {
		return amqp.URI{}, errors.New(invalid)
	}
	if parsed.Opaque != "" || parsed.User == nil || parsed.User.Username() == "" {
		return amqp.URI{}, errors.New(invalid)
	}
	if password, present := parsed.User.Password(); !present || password == "" {
		return amqp.URI{}, errors.New(invalid)
	}
	if parsed.Fragment != "" || strings.Contains(raw, "#") {
		return amqp.URI{}, errors.New(invalid)
	}
	if port := parsed.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return amqp.URI{}, errors.New(invalid)
		}
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return amqp.URI{}, errors.New(invalid)
	}
	for key := range query {
		if strings.EqualFold(key, "heartbeat") || strings.EqualFold(key, "connection_timeout") {
			return amqp.URI{}, errors.New(invalid)
		}
	}
	for _, character := range parsed.Path {
		if unicode.IsControl(character) {
			return amqp.URI{}, errors.New(invalid)
		}
	}

	uri, err := amqp.ParseURI(raw)
	if err != nil || uri.Host == "" || uri.Port <= 0 || uri.Port > 65535 {
		return amqp.URI{}, errors.New(invalid)
	}
	return uri, nil
}

func parseManagementURL(raw string) (*url.URL, error) {
	const invalid = "ensure rabbitmq policy: invalid management URL"
	if raw == "" || strings.TrimSpace(raw) != raw {
		return nil, errors.New(invalid)
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.Hostname() == "" {
		return nil, errors.New(invalid)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New(invalid)
	}
	if parsed.Opaque != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return nil, errors.New(invalid)
	}
	if port := parsed.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return nil, errors.New(invalid)
		}
	}
	return parsed, nil
}
