// Command broker-bootstrap performs privileged RabbitMQ topology and
// dead-letter policy setup or read-only audit outside the runtime data plane.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/messaging"
)

const (
	commandApply  = "apply"
	commandVerify = "verify"
)

const (
	exitSuccess = 0
	exitFailure = 1
	exitUsage   = 2
)

type dependencies struct {
	loadConfig func() (config.RabbitMQ, error)
	apply      func(context.Context, config.RabbitMQ) error
	verify     func(context.Context, config.RabbitMQ) error
}

func defaultDependencies() dependencies {
	return dependencies{
		loadConfig: config.LoadRabbitMQBootstrap,
		apply: func(ctx context.Context, cfg config.RabbitMQ) error {
			conn, err := messaging.ConnectAndEnsure(ctx, cfg)
			if err != nil {
				return err
			}
			return messaging.CloseChannelAndConnection(conn, nil, cfg.ConnectTimeout)
		},
		verify: messaging.ConnectAndVerifyBootstrap,
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, defaultDependencies()))
}

func run(args []string, stdout, stderr io.Writer, deps dependencies) int {
	out := &reportWriter{w: stdout}
	errOut := &reportWriter{w: stderr}
	return finalizeExitCode(execute(args, out, errOut, deps), out, errOut)
}

type reportWriter struct {
	w   io.Writer
	err error
}

func (r *reportWriter) Write(p []byte) (int, error) {
	n, err := r.w.Write(p)
	if err != nil && r.err == nil {
		r.err = err
	}
	return n, err
}

func (r *reportWriter) printf(format string, args ...any) {
	if r.err != nil {
		return
	}
	if _, err := fmt.Fprintf(r.w, format, args...); err != nil && r.err == nil {
		r.err = err
	}
}

func (r *reportWriter) println(text string) {
	r.printf("%s\n", text)
}

func finalizeExitCode(code int, out, errOut *reportWriter) int {
	switch {
	case out.err != nil && errOut.err != nil:
	case out.err != nil:
		errOut.printf("error: bootstrap result could not be reported: %v\n", out.err)
	case errOut.err != nil:
		out.printf("warning: bootstrap diagnostics could not be reported: %v\n", errOut.err)
	}
	if code == exitSuccess && (out.err != nil || errOut.err != nil) {
		return exitFailure
	}
	return code
}

func execute(args []string, out, errOut *reportWriter, deps dependencies) int {
	fs := flag.NewFlagSet("broker-bootstrap", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() {
		errOut.println("usage: broker-bootstrap <apply|verify>")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	command, err := parseArgs(fs.Args())
	if err != nil {
		errOut.printf("error: %v\n", err)
		fs.Usage()
		return exitUsage
	}

	cfg, err := deps.loadConfig()
	if err != nil {
		errOut.printf("error: %v\n", err)
		return exitFailure
	}
	cfg.ConnectionName = "hookflow-broker-bootstrap-" + command

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch command {
	case commandApply:
		if err := deps.apply(ctx, cfg); err != nil {
			errOut.printf("error: %v\n", err)
			return exitFailure
		}
		out.println("broker topology and policy applied")
	case commandVerify:
		if err := deps.verify(ctx, cfg); err != nil {
			errOut.printf("error: %v\n", err)
			return exitFailure
		}
		out.println("broker topology and policy verified")
	}
	return exitSuccess
}

func parseArgs(args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("a subcommand is required: apply or verify")
	}
	if len(args) != 1 {
		return "", fmt.Errorf("expected exactly one subcommand, got %d", len(args))
	}
	switch args[0] {
	case commandApply, commandVerify:
		return args[0], nil
	default:
		return "", fmt.Errorf("unknown subcommand %q (expected apply or verify)", args[0])
	}
}
