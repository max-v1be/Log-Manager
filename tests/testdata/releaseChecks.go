package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestGatewayModalLabel(test *testing.T) {
	raw := []byte(`{
  "id": "123",
  "type": 5,
  "application_id": "200",
  "data": {
    "custom_id": "lm1:submit",
    "components": [
      {
        "type": 18,
        "component": {
          "type": 4,
          "custom_id": "name",
          "value": "audit-log"
        }
      }
    ]
  }
}`)
	update := &discordgo.InteractionCreate{}
	// The Gateway publishes the raw event even if typed decoding is incomplete
	_ = json.Unmarshal(raw, update)
	interaction := gatewayInteraction(&discordgo.Event{Struct: update, RawData: raw})
	if interaction == nil || interaction.AppID != botID {
		test.Fatal("missing interaction envelope")
	}

	data := interaction.ModalSubmitData()
	if data.CustomID != "lm1:submit" || nameFrom(data) != "audit-log" {
		test.Fatal("invalid label")
	}
}

func TestCommandAccess(test *testing.T) {
	server := mock(test)
	interaction := server.interaction(mainID, viewerID)
	interaction.Data = discordgo.ApplicationCommandInteractionData{Name: "ping"}
	server.interact(test.Context(), interaction)
	if len(server.calls) != 2 || !strings.Contains(server.payloads[1]["content"].(string), "Response time") {
		test.Fatal("ping requires extra permissions or requests", server.calls)
	}

	interaction.Data = discordgo.ApplicationCommandInteractionData{Name: "setup"}
	server.interact(test.Context(), interaction)
	if len(server.calls) != 3 || !strings.Contains(server.payloads[2]["data"].(map[string]any)["content"].(string), "Administrator") {
		test.Fatal("non-admin interaction reached setup", server.calls)
	}
	interaction.Member.Permissions = administrator
	server.interact(test.Context(), interaction)
	if len(server.messages) != 0 {
		test.Fatal("stale interaction privileges were trusted")
	}

	interaction.Member.User.ID = "700"
	server.interact(test.Context(), interaction)
	if len(server.messages) != 1 {
		test.Fatal("administrator without guild ownership could not run setup", server.calls)
	}
}

func TestTopicCompatibility(test *testing.T) {
	server := mock(test)
	expected := server.setupMain()
	channel := *server.channels[mainID]
	if !strings.Contains(channel.Topic, "\nlogbot:2;") {
		test.Fatal("expected numeric version")
	}

	for _, version := range []string{"v2", "V2", "2"} {
		channel.Topic = strings.Replace(server.channels[mainID].Topic, "logbot:2;", "logbot:"+version+";", 1)
		actual, err := server.metadata(&channel, guild)
		if err != nil || actual != expected {
			test.Fatal(version, err)
		}
		server.channels[mainID].Topic = channel.Topic
		if err = server.mark(test.Context(), &channel, actual); err != nil {
			test.Fatal(err)
		}

		updated := server.channels[mainID].Topic
		if !strings.HasPrefix(updated, "Existing topic\nlogbot:2;") || strings.Count(updated, "logbot:") != 1 {
			test.Fatal("topic replacement", version)
		}
	}
	channel.Topic = strings.Replace(channel.Topic, "logbot:2;", "logbot:3;", 1)
	if _, err := server.metadata(&channel, guild); err == nil {
		test.Fatal("unknown format accepted")
	}
}

func TestCooldownCleanup(test *testing.T) {
	limits := newDiscordClient(0).Transport.(*rateTransport)
	for index := range 1000 {
		limits.resets[fmt.Sprint(index)] = time.Now().Add(-time.Second)
	}

	endpoint := discordRoute("GET", "/guilds/123")
	key, err := limits.acquire(test.Context(), endpoint)
	if err != nil {
		test.Fatal(err)
	}
	limits.release(key, endpoint, nil, 0, false)
	if len(limits.resets) != 0 || len(limits.running) != 0 {
		test.Fatal("expired buckets were retained")
	}
}

func TestRequestCounts(test *testing.T) {
	server := mock(test)
	channelID, metadata := server.provision()
	server.calls = nil
	server.setupMain()
	if len(server.calls) != 5 {
		test.Fatalf("repeat setup made %d requests: %v", len(server.calls), server.calls)
	}

	for _, call := range server.calls {
		if !strings.HasPrefix(call, "GET ") {
			test.Fatal("unnecessary write", call)
		}
	}

	server.calls = nil
	interaction := server.interaction(channelID, ownerID)
	if _, err := server.manageAction(test.Context(), interaction, "grant", ticket{panel: metadata.panel, nonce: "1"}, true, []string{viewerID, "401"}); err != nil {
		test.Fatal(err)
	}

	if len(server.calls) != 9 {
		test.Fatal("unexpected access requests", server.calls)
	}
	server.calls = nil
	if err := server.reconcileLog(test.Context(), guild, channelID, ""); err != nil {
		test.Fatal(err)
	}

	if len(server.calls) != 5 {
		test.Fatal("unexpected reconciliation requests", server.calls)
	}

	for _, call := range server.calls {
		if !strings.HasPrefix(call, "GET ") || strings.Contains(call, "webhooks") {
			test.Fatal("unnecessary request", call)
		}
	}
}

func TestEventCoalescing(test *testing.T) {
	queue := newEventQueue(1)
	job := event{guild: guild}
	queue.enqueue(job)
	queue.enqueue(job)
	queue.enqueue(event{guild: guild, channel: "1"})
	if queue.rescan.Load() {
		test.Fatal("duplicate scan filled queue")
	}
	queue.enqueue(event{guild: "2"})
	if !queue.rescan.Load() {
		test.Fatal("lost overflow recovery")
	}
	queue.start(<-queue.jobs)
	queue.enqueue(job)
	if len(queue.jobs) != 1 {
		test.Fatal("change during reconciliation lost")
	}
}

func TestSharedAndGlobalLimits(test *testing.T) {
	limits := newDiscordClient(0).Transport.(*rateTransport)
	first := discordRoute("GET", "/channels/1/messages/2")
	second := discordRoute("DELETE", "/channels/1/messages/3")
	other := discordRoute("GET", "/channels/2/messages/3")
	callback := discordRoute("POST", "/api/v10/interactions/4/secret/callback")
	if strings.Contains(fmt.Sprint(callback), "secret") || !callback.interaction {
		test.Fatal("unsafe interaction route")
	}

	headers := http.Header{}
	headers.Set("X-RateLimit-Bucket", "same")
	allow := func(endpoint route, delay time.Duration, global bool) {
		ctx, cancel := context.WithTimeout(test.Context(), time.Second)
		defer cancel()
		key, err := limits.acquire(ctx, endpoint)
		if err != nil {
			test.Fatal(endpoint, err)
		}
		limits.release(key, endpoint, headers, delay, global)
	}

	blocked := func(endpoint route) {
		ctx, cancel := context.WithTimeout(test.Context(), 10*time.Millisecond)
		defer cancel()
		if _, err := limits.acquire(ctx, endpoint); err != context.DeadlineExceeded {
			test.Fatal("expected cancellable cooldown", endpoint, err)
		}
	}
	allow(second, 0, false)
	headers.Set("X-RateLimit-Remaining", "0")
	headers.Set("X-RateLimit-Reset-After", "60.5")
	allow(first, 0, false)
	blocked(second)
	headers.Del("X-RateLimit-Remaining")
	allow(other, time.Minute, true)
	blocked(discordRoute("GET", "/guilds/5"))
	allow(callback, 0, false)
	if len(limits.running) != 0 {
		test.Fatal("leaked in-flight buckets")
	}
}

func TestRetryAfterAndReplay(test *testing.T) {
	for _, global := range []bool{true, false} {
		test.Run(fmt.Sprint(global), func(test *testing.T) {
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				body, _ := io.ReadAll(request.Body)
				if string(body) != "{\"name\":\"logs\"}" || request.Header.Get("Authorization") != "Bot test" {
					test.Error("lost body or credentials")
				}

				if hits.Add(1) == 1 {
					writer.Header().Set("Retry-After", "0.04")
					writer.WriteHeader(429)
					if global {
						fmt.Fprint(writer, `{"global":true,"retry_after":0.001}`)
					} else {
						fmt.Fprint(writer, "busy")
					}
					return
				}
				writer.WriteHeader(204)
			}))
			defer server.Close()
			client := mock(test)
			client.base = server.URL
			start := time.Now()
			err := client.call(test.Context(), "POST", "/channels/123/webhooks", object{"name": "logs"}, nil)
			if err != nil || hits.Load() != 2 || time.Since(start) < 40*time.Millisecond {
				test.Fatal("retry timing", err, hits.Load())
			}

			limits := client.session.Client.Transport.(*rateTransport)
			if limits.global.IsZero() == global {
				test.Fatal("wrong scope")
			}
		})
	}
}

func TestRetryBoundAndPrivacy(test *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "" {
			test.Error("interaction sent bot authorization")
		}
		hits.Add(1)
		writer.Header().Set("Retry-After", "0.001")
		writer.WriteHeader(429)
		_ = json.NewEncoder(writer).Encode(object{"message": "secret"})
	}))
	defer server.Close()
	client := mock(test)
	client.base = server.URL
	err := client.call(test.Context(), "PATCH", "/webhooks/123/secret/messages/@original", object{}, nil)
	if err == nil || strings.Contains(err.Error(), "secret") || hits.Load() != 4 {
		test.Fatal("unbounded retries or sensitive error", err, hits.Load())
	}
}
