package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestConsoleStop(test *testing.T) {
	for _, command := range []string{"stop\nstop\n", "  StOp \r\n", "shutdown", "quit", "exit", "^C"} {
		calls := 0
		watchConsole(strings.NewReader("status\n"+command), func() { calls++ })
		if calls != 1 {
			test.Fatalf("%q triggered %d stops", command, calls)
		}
	}
}

func TestConsoleIgnoresOtherInput(test *testing.T) {
	for _, input := range []string{"", "\n", "restart\n", "please stop\n", "stop now\n", strings.Repeat("x", 4096) + "stop\n"} {
		watchConsole(strings.NewReader(input), func() { test.Fatal("unexpected stop") })
	}
}

func TestStopWithOpenConsole(test *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()

	ctx, stop := context.WithCancel(test.Context())
	defer stop()
	go watchConsole(reader, stop)

	if _, err := io.WriteString(writer, strings.Repeat("x", 70000)+"\nstop\r\n"); err != nil {
		test.Fatal(err)
	}

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		test.Fatal("stop waited for stdin to close")
	}
}

func TestShutdownWaitsForCleanup(test *testing.T) {
	ctx, stop := context.WithCancel(test.Context())
	defer stop()
	cleaned := make(chan struct{})

	err := runUntilStopped(ctx, time.Second, func() error {
		stop()
		<-ctx.Done()
		close(cleaned)
		return ctx.Err()
	})
	if err != nil {
		test.Fatal(err)
	}

	select {
	case <-cleaned:
	default:
		test.Fatal("process returned before cleanup")
	}
}

func TestShutdownTimeout(test *testing.T) {
	ctx, stop := context.WithCancel(test.Context())
	defer stop()
	release := make(chan struct{})
	defer close(release)

	done := make(chan error, 1)
	go func() {
		done <- runUntilStopped(ctx, 20*time.Millisecond, func() error {
			stop()
			<-release
			return nil
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			test.Fatal(err)
		}
	case <-time.After(time.Second):
		test.Fatal("blocked Gateway prevented process exit")
	}
}

func TestStartupFailure(test *testing.T) {
	failure := errors.New("startup failed")
	if err := runUntilStopped(test.Context(), time.Second, func() error { return failure }); err != failure {
		test.Fatal("startup error lost", err)
	}
}
