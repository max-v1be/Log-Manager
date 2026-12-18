package bot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Discord shares bucket hashes across routes, but counts major resources separately
type route struct {
	template, major string
	interaction     bool
}

func discordRoute(method, path string) route {
	parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(path, "/api/v10"), "/"), "/")
	result := route{}
	if len(parts) > 1 {
		switch parts[0] {
		case "channels", "guilds":
			result.major = parts[0] + ":" + parts[1]
		case "interactions", "webhooks":
			result.major = parts[1]
			if len(parts) > 2 {
				// A token is a major parameter. Never retain its plaintext or log it
				result.major += fmt.Sprintf(":%x", sha256.Sum256([]byte(parts[2])))
				parts[2] = ":token"
				result.interaction = true
			}
		}
	}

	for index, part := range parts {
		if id(part) {
			parts[index] = ":id"
		}
	}
	result.template = method + " /" + strings.Join(parts, "/")
	return result
}

type rateTransport struct {
	mu                    sync.Mutex
	hashes                map[string]string
	running               map[string]chan struct{}
	resets                map[string]time.Time
	next, global, pruneAt time.Time
	spacing               time.Duration
}

func newDiscordClient(spacing time.Duration) *http.Client {
	return &http.Client{
		Timeout:       25 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &rateTransport{
			spacing: spacing,
			hashes:  make(map[string]string),
			running: make(map[string]chan struct{}),
			resets:  make(map[string]time.Time),
		},
	}
}

func (limits *rateTransport) bucket(endpoint route) string {
	key := limits.hashes[endpoint.template]
	if key == "" {
		key = endpoint.template
	}

	return key + "|" + endpoint.major
}

// Recheck after every wakeup. A concurrent response can extend the global
// cooldown or assign the route to a different bucket while a request waits
func (limits *rateTransport) acquire(ctx context.Context, endpoint route) (string, error) {
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		limits.mu.Lock()
		now := time.Now()
		if !now.Before(limits.pruneAt) {
			for key, until := range limits.resets {
				if !until.After(now) {
					delete(limits.resets, key)
				}
			}
			limits.pruneAt = now.Add(time.Minute)
		}

		key := limits.bucket(endpoint)
		until := limits.resets[key]
		if !endpoint.interaction {
			if limits.global.After(until) {
				until = limits.global
			}

			if limits.next.After(until) {
				until = limits.next
			}
		}

		pending := limits.running[key]
		if pending == nil && !until.After(now) {
			limits.running[key] = make(chan struct{})
			if !endpoint.interaction {
				limits.next = now.Add(limits.spacing)
			}
			limits.mu.Unlock()
			return key, nil
		}
		limits.mu.Unlock()

		if pending == nil {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Until(until)):
			}
		} else {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-pending:
			}
		}
	}
}

func seconds(value string) time.Duration {
	duration, err := time.ParseDuration(value + "s")
	if err != nil || duration < 0 {
		return 0
	}

	return duration
}

// Honor the longer delay when the header and body disagree
func retryDelay(headers http.Header, bodySeconds float64) time.Duration {
	value := headers.Get("Retry-After")
	delay := seconds(value)
	if date, err := http.ParseTime(value); err == nil {
		delay = time.Until(date)
	}
	delay = max(delay, time.Duration(bodySeconds*float64(time.Second)))
	if delay <= 0 {
		return max(resetDelay(headers), time.Second)
	}

	return delay
}

// Use Discord's clock for absolute reset times
func resetDelay(headers http.Header) time.Duration {
	if delay := seconds(headers.Get("X-RateLimit-Reset-After")); delay > 0 {
		return delay
	}

	epoch, err := strconv.ParseFloat(headers.Get("X-RateLimit-Reset"), 64)
	if err != nil {
		return 0
	}

	now, err := http.ParseTime(headers.Get("Date"))
	if err != nil {
		now = time.Now()
	}

	return max(0, time.Unix(0, int64(epoch*1e9)).Sub(now))
}

// Publish the cooldown before waking waiting requests
func (limits *rateTransport) release(key string, endpoint route, headers http.Header, delay time.Duration, global bool) {
	limits.mu.Lock()
	defer limits.mu.Unlock()
	close(limits.running[key])
	delete(limits.running, key)
	if hash := headers.Get("X-RateLimit-Bucket"); hash != "" {
		limits.hashes[endpoint.template] = hash
	}

	bucket := limits.bucket(endpoint)
	now := time.Now()
	if headers.Get("X-RateLimit-Remaining") == "0" {
		delay = max(delay, resetDelay(headers))
	}

	if delay <= 0 {
		return
	}

	until := now.Add(delay)
	if global && !endpoint.interaction && until.After(limits.global) {
		limits.global = until
	}

	if until.After(limits.resets[bucket]) {
		limits.resets[bucket] = until
	}
}

// Only replay explicit 429s. A transport error can follow a successful mutation
func (limits *rateTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	endpoint := discordRoute(request.Method, request.URL.Path)
	for attempt := 0; ; attempt++ {
		key, err := limits.acquire(request.Context(), endpoint)
		if err != nil {
			if request.Body != nil {
				request.Body.Close()
			}

			return nil, err
		}

		response, err := http.DefaultTransport.RoundTrip(request)
		if err != nil {
			limits.release(key, endpoint, nil, 0, false)
			return nil, err
		}

		headers := response.Header
		if response.StatusCode != http.StatusTooManyRequests {
			limits.release(key, endpoint, headers, 0, false)
			return response, nil
		}

		body, readErr := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		response.Body.Close()
		var retry struct {
			After  float64 `json:"retry_after"`
			Global bool
		}
		_ = json.Unmarshal(body, &retry)
		global := retry.Global || headers.Get("X-RateLimit-Global") == "true" || headers.Get("X-RateLimit-Scope") == "global"
		delay := retryDelay(headers, retry.After)
		limits.release(key, endpoint, headers, delay, global)
		slog.Warn("Discord rate limit", "route", endpoint.template, "global", global, "retry_after", delay, "attempt", attempt+1)
		deadline, timed := request.Context().Deadline()
		if attempt >= 3 || readErr != nil || request.Body != nil && request.GetBody == nil || timed && time.Until(deadline) <= delay {
			response.Body = io.NopCloser(bytes.NewReader(body))
			return response, nil
		}

		if request.Body != nil {
			request = request.Clone(request.Context())
			request.Body, err = request.GetBody()
			if err != nil {
				return nil, err
			}
		}
	}
}
