package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"logmanager/internal/bot"
)

// Process variables take precedence over local configuration
func main() {
	_ = godotenv.Load()

	level := slog.LevelInfo
	if configuredLevel := strings.TrimSpace(os.Getenv("LOG_LEVEL")); configuredLevel != "" {
		if err := level.UnmarshalText([]byte(configuredLevel)); err != nil {
			slog.Error("Invalid LOG_LEVEL")
			os.Exit(2)
		}
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Wings can send a console command instead of a process signal
	go watchConsole(os.Stdin, stop)

	token := strings.TrimSpace(os.Getenv("DISCORD_TOKEN"))
	if err := runUntilStopped(ctx, 5*time.Second, func() error {
		return bot.Run(ctx, token)
	}); err != nil {
		slog.Error("Log Manager stopped", "reason", err)
		os.Exit(1)
	}
}

// Ignore closed stdin and discard oversized lines without treating a suffix as a command
func watchConsole(input io.Reader, stop context.CancelFunc) {
	reader := bufio.NewReader(input)
	for {
		line, continued, err := reader.ReadLine()
		if err != nil {
			return
		}

		if continued {
			for continued && err == nil {
				_, continued, err = reader.ReadLine()
			}
			continue
		}

		switch strings.ToLower(strings.TrimSpace(string(line))) {
		case "stop", "shutdown", "quit", "exit", "^c":
			stop()
			return
		}
	}
}

// DiscordGo can block inside the Gateway handshake before the session can be closed
// Only the process entry point may abandon cleanup after the grace period
func runUntilStopped(ctx context.Context, grace time.Duration, run func() error) error {
	done := make(chan error, 1)
	go func() { done <- run() }()

	select {
	case err := <-done:
		if ctx.Err() == nil {
			return err
		}
	case <-ctx.Done():
		slog.Info("Stopping Log Manager")
		select {
		case <-done:
		case <-time.After(grace):
			slog.Warn("Shutdown timed out, exiting", "timeout", grace)
			return nil
		}
	}

	slog.Info("Log Manager stopped")
	return nil
}
