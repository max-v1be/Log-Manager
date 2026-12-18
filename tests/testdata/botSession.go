package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestGatewayStartupAndShutdown(test *testing.T) {
	scanned := make(chan struct{}, 1)
	replied := make(chan struct{}, 1)
	closed := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/users/@me", func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewEncoder(writer).Encode(object{
			"id":  botID,
			"bot": true,
		})
	})
	mux.HandleFunc("/applications/"+botID+"/commands", func(writer http.ResponseWriter, request *http.Request) {
		var cmds []object
		if request.Method != "PUT" || json.NewDecoder(request.Body).Decode(&cmds) != nil || len(cmds) != 3 {
			test.Error("command registration")
		}

		for _, command := range cmds {
			if (command["name"] == "setup" && command["default_member_permissions"] != "8") || (command["name"] != "setup" && command["default_member_permissions"] != nil) {
				test.Error("unexpected permission", command["name"])
			}

			if command["contexts"].([]any)[0] != float64(0) {
				test.Error("non-guild command")
			}
		}
		writer.WriteHeader(200)
	})
	mux.HandleFunc("/gateway", func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewEncoder(writer).Encode(object{"url": "ws://" + request.Host + "/ws/"})
	})
	mux.HandleFunc("/ws/", func(writer http.ResponseWriter, request *http.Request) {
		defer close(closed)
		if request.URL.Query().Get("v") != "10" {
			test.Error("Gateway version")
		}

		var up websocket.Upgrader
		ws, err := up.Upgrade(writer, request, nil)
		if err != nil {
			test.Error(err)
			return
		}
		defer ws.Close()
		if err = ws.WriteJSON(object{
			"op": 10,
			"d":  object{"heartbeat_interval": 45000},
		}); err != nil {
			test.Error(err)
			return
		}

		var identify struct {
			Op   int
			Data struct{ Intents int } `json:"d"`
		}

		if err = ws.ReadJSON(&identify); err != nil || identify.Op != 2 || identify.Data.Intents != 3 {
			test.Errorf("identify intents %d, %v", identify.Data.Intents, err)
			return
		}

		if err = ws.WriteJSON(object{
			"op": 0,
			"t":  "READY",
			"s":  1,
			"d": object{
				"v":          10,
				"session_id": "mock",
				"user": object{
					"id":  botID,
					"bot": true,
				},
				"guilds": []object{{
					"id":          guild,
					"unavailable": true,
				}},
			},
		}); err != nil {
			test.Error(err)
			return
		}

		if err = ws.WriteJSON(object{
			"op": 0,
			"t":  "GUILD_CREATE",
			"s":  2,
			"d": object{
				"id":          guild,
				"unavailable": false,
			},
		}); err != nil {
			test.Error(err)
			return
		}

		ping := object{
			"id":             "123",
			"application_id": botID,
			"guild_id":       guild,
			"channel_id":     mainID,
			"type":           2,
			"token":          "mock",
			"member":         object{"user": object{"id": viewerID}},
			"data": object{
				"name": "ping",
				"type": 1,
			},
		}
		if err = ws.WriteJSON(object{
			"op": 0,
			"t":  "INTERACTION_CREATE",
			"s":  3,
			"d":  ping,
		}); err != nil {
			test.Error(err)
			return
		}

		for {
			if _, _, err = ws.ReadMessage(); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("/guilds/"+guild+"/channels", func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewEncoder(writer).Encode([]object{})
		scanned <- struct{}{}
	})
	mux.HandleFunc("POST /interactions/123/mock/callback", func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PATCH /webhooks/"+botID+"/mock/messages/@original", func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
		replied <- struct{}{}
	})
	test.Setenv("LOG_METADATA_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(test.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runAt(ctx, "synthetic-token", server.URL) }()
	select {
	case <-scanned:
	case err := <-done:
		test.Fatalf("unexpected startup exit %v", err)
	case <-ctx.Done():
		test.Fatal("guild scan timeout")
	}
	select {
	case <-replied:
	case <-ctx.Done():
		test.Fatal("Gateway interaction was not handled")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			test.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		test.Fatal("shutdown timeout")
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		test.Fatal("Gateway connection left open")
	}
}
