package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

const (
	guild      = "100"
	botID      = "200"
	ownerID    = "300"
	viewerID   = "400"
	mainID     = "500"
	categoryID = "600"
)

type fixture struct {
	*Bot
	test     *testing.T
	mu       sync.Mutex
	channels map[string]*discordgo.Channel
	messages map[string]object
	hooks    map[string]*discordgo.Webhook
	pins     map[string]bool
	missing  map[string]int
	fail     map[string]int
	calls    []string
	payloads []object
	seq      int
}

// Use local endpoints and synthetic credentials
func mock(test *testing.T) *fixture {
	test.Helper()
	session, err := discordgo.New("Bot test")
	if err != nil {
		test.Fatal(err)
	}
	session.Client = newDiscordClient(0)
	fixtureData := &fixture{
		Bot: &Bot{
			api: api{session: session, key: []byte("test signing key"), meta: []byte("0123456789abcdef0123456789abcdef")},
			id:  botID, locks: map[string]*entry{}, expiry: map[string]time.Time{}, slots: make(chan struct{}, 2),
		},
		test:     test,
		channels: map[string]*discordgo.Channel{},
		messages: map[string]object{},
		hooks:    map[string]*discordgo.Webhook{},
		pins:     map[string]bool{},
		missing:  map[string]int{},
		fail:     map[string]int{},
		seq:      1000,
	}
	fixtureData.channels[mainID] = &discordgo.Channel{ID: mainID, GuildID: guild, Name: "main", Topic: "Existing topic"}
	fixtureData.channels[categoryID] = &discordgo.Channel{ID: categoryID, GuildID: guild, Type: 4}
	server := httptest.NewServer(http.HandlerFunc(fixtureData.serve))
	test.Cleanup(server.Close)
	fixtureData.base = server.URL
	return fixtureData
}

func (fixtureData *fixture) next() string { fixtureData.seq++; return strconv.Itoa(fixtureData.seq) }

func (fixtureData *fixture) serve(writer http.ResponseWriter, request *http.Request) {
	fixtureData.mu.Lock()
	defer fixtureData.mu.Unlock()
	parts := strings.Split(strings.Trim(request.URL.Path, "/"), "/")
	key := request.Method + " " + request.URL.Path
	fixtureData.calls = append(fixtureData.calls, key)
	var body object
	if request.Body != nil {
		_ = json.NewDecoder(request.Body).Decode(&body)
	}
	fixtureData.payloads = append(fixtureData.payloads, body)
	emit := func(response any) {
		if err := json.NewEncoder(writer).Encode(response); err != nil {
			fixtureData.test.Error(err)
		}
	}

	fail := func(status, code int) {
		writer.WriteHeader(status)
		emit(object{
			"message": "private-test-value",
			"code":    code,
		})
	}

	if status := fixtureData.fail[key]; status != 0 {
		fail(status, 50013)
		return
	}

	switch parts[0] {
	case "interactions":
		writer.WriteHeader(204)
		return
	case "guilds":
		if parts[1] != guild {
			fail(404, 10004)
			return
		}

		if len(parts) == 2 {
			emit(&discordgo.Guild{ID: guild, OwnerID: ownerID, Roles: []*discordgo.Role{{ID: guild, Permissions: view}, {ID: botID, Permissions: provisionPermissions}, {ID: "700", Permissions: administrator}}})
			return
		}

		if parts[2] == "members" {
			userID := parts[3]
			if code := fixtureData.missing[userID]; code != 0 {
				fail(404, code)
				return
			}
			emit(&discordgo.Member{User: &discordgo.User{ID: userID, Bot: userID == botID}, Roles: []string{userID}})
			return
		}

		if parts[2] == "channels" {
			if request.Method == "GET" {
				var list []*discordgo.Channel
				for _, channel := range fixtureData.channels {
					list = append(list, channel)
				}
				emit(list)
				return
			}

			var channel discordgo.Channel
			data, _ := json.Marshal(body)
			if err := json.Unmarshal(data, &channel); err != nil {
				fixtureData.test.Error(err)
			}
			channel.ID = fixtureData.next()
			channel.GuildID = guild
			fixtureData.channels[channel.ID] = &channel
			emit(&channel)
			return
		}
	case "webhooks":
		if len(parts) > 2 {
			writer.WriteHeader(200)
			return
		}

		hook := fixtureData.hooks[parts[1]]
		if hook == nil {
			fail(404, 10015)
			return
		}

		if request.Method == "DELETE" {
			delete(fixtureData.hooks, parts[1])
			writer.WriteHeader(204)
			return
		}
		emit(hook)
		return
	case "channels":
		channel := fixtureData.channels[parts[1]]
		if channel == nil {
			fail(404, 10003)
			return
		}

		if len(parts) == 2 {
			switch request.Method {
			case "DELETE":
				delete(fixtureData.channels, channel.ID)
				for hookID, hook := range fixtureData.hooks {
					if hook.ChannelID == channel.ID {
						delete(fixtureData.hooks, hookID)
					}
				}
			case "PATCH":
				channel.Topic = body["topic"].(string)
			}
			emit(channel)
			return
		}

		switch parts[2] {
		case "permissions":
			userID := parts[3]
			channel.PermissionOverwrites = slices.DeleteFunc(channel.PermissionOverwrites, func(overwrite *discordgo.PermissionOverwrite) bool { return overwrite.ID == userID })
			if request.Method == "PUT" {
				var overwrite discordgo.PermissionOverwrite
				data, _ := json.Marshal(body)
				if err := json.Unmarshal(data, &overwrite); err != nil {
					fixtureData.test.Error(err)
				}
				channel.PermissionOverwrites = append(channel.PermissionOverwrites, &overwrite)
			}
			writer.WriteHeader(204)
			return
		case "webhooks":
			if request.Method == "POST" {
				hook := &discordgo.Webhook{ID: fixtureData.next(), Type: 1, Name: body["name"].(string), User: &discordgo.User{ID: botID}, ChannelID: channel.ID, GuildID: guild, Token: "private-mock-execution-token"}
				fixtureData.hooks[hook.ID] = hook
				emit(hook)
				return
			}

			list := []*discordgo.Webhook{}
			for _, hook := range fixtureData.hooks {
				if hook.ChannelID == channel.ID {
					list = append(list, hook)
				}
			}
			emit(list)
			return
		case "messages":
			if len(parts) > 3 && parts[3] == "pins" {
				if len(parts) == 5 {
					fixtureData.pins[parts[4]] = true
					writer.WriteHeader(204)
					return
				}

				var items []object
				for pinnedID := range fixtureData.pins {
					items = append(items, object{
						"pinned_at": "2026-01-01T00:00:00Z",
						"message":   object{"id": pinnedID},
					})
				}
				emit(object{"items": items})
				return
			}

			if len(parts) == 3 && request.Method == "POST" {
				storedMessage := fixtureData.next()
				body["id"] = storedMessage
				body["channel_id"] = channel.ID
				body["author"] = object{"id": botID}
				fixtureData.messages[storedMessage] = body
				emit(body)
				return
			}

			storedMessage := fixtureData.messages[parts[3]]
			if storedMessage == nil {
				fail(404, 10008)
				return
			}

			if request.Method == "DELETE" {
				delete(fixtureData.messages, parts[3])
			}
			storedMessage["pinned"] = fixtureData.pins[parts[3]]
			emit(storedMessage)
			return
		}
	}
	fixtureData.test.Errorf("unexpected route %s", key)
	fail(404, 0)
}

func (fixtureData *fixture) setupMain() marker {
	fixtureData.test.Helper()
	if _, err := fixtureData.setup(context.Background(), guild, ownerID, mainID, categoryID); err != nil {
		fixtureData.test.Fatal(err)
	}

	metadata, err := fixtureData.metadata(fixtureData.channels[mainID], guild)
	if err != nil {
		fixtureData.test.Fatal(err)
	}

	return metadata
}

func (fixtureData *fixture) provision() (string, marker) {
	fixtureData.test.Helper()
	metadata := fixtureData.setupMain()
	_, err := fixtureData.create(context.Background(), guild, ownerID, mainID, metadata.panel, "Project Logs")
	if err != nil {
		fixtureData.test.Fatal(err)
	}

	for _, channel := range fixtureData.channels {
		if channel.ID != mainID && channel.Type == 0 {
			value, err := fixtureData.metadata(channel, guild)
			if err != nil {
				fixtureData.test.Fatal(err)
			}

			return channel.ID, value
		}
	}
	fixtureData.test.Fatal("missing channel")
	return "", marker{}
}

func TestProvisionAndRepair(test *testing.T) {
	fixtureData := mock(test)
	channelID, metadata := fixtureData.provision()
	channel := fixtureData.channels[channelID]
	if !fixtureData.pins[metadata.panel] || metadata.state != "ready" || len(fixtureData.hooks) != 1 || channel.Name != "project-logs" {
		test.Fatal(metadata)
	}

	accessList, err := inspect(channel, botID)
	if err != nil || accessList.owner != ownerID {
		test.Fatal(accessList, err)
	}

	createIndex := slices.Index(fixtureData.calls, "POST /guilds/"+guild+"/channels")
	hook := slices.Index(fixtureData.calls, "POST /channels/"+channelID+"/webhooks")
	msg := slices.Index(fixtureData.calls, "POST /channels/"+channelID+"/messages")
	pin := slices.Index(fixtureData.calls, "PUT /channels/"+channelID+"/messages/pins/"+metadata.panel)
	if createIndex < 0 || !(createIndex < hook && hook < msg && msg < pin) {
		test.Fatal(fixtureData.calls)
	}

	if len(fixtureData.payloads[createIndex]["permission_overwrites"].([]any)) != 3 {
		test.Fatal("channel was not private at creation")
	}

	before := len(fixtureData.messages)
	delete(fixtureData.pins, metadata.panel)
	if _, err = fixtureData.syncPanel(test.Context(), channel, metadata, accessList, true); err != nil || len(fixtureData.messages) != before || !fixtureData.pins[metadata.panel] {
		test.Fatal(err)
	}
	delete(fixtureData.messages, metadata.panel)
	newM, err := fixtureData.syncPanel(test.Context(), channel, metadata, accessList, true)
	if err != nil || newM.panel == metadata.panel || !fixtureData.pins[newM.panel] {
		test.Fatal(err, newM)
	}

	main := fixtureData.setupMain()
	if len(fixtureData.messages) != before || !strings.HasPrefix(fixtureData.channels[mainID].Topic, "Existing topic\n") {
		test.Fatal("setup duplicated message or discarded topic")
	}

	if _, err = fixtureData.create(test.Context(), guild, ownerID, mainID, main.panel, "project-logs"); err == nil {
		test.Fatal("cooldown bypass")
	}

	if _, err = fixtureData.create(test.Context(), guild, viewerID, mainID, main.panel, "project-logs"); err != nil {
		test.Fatal("duplicate names should work", err)
	}
}

func TestProvisionRollback(test *testing.T) {
	for _, op := range []string{"POST /guilds/100/channels", "PATCH /channels/1002", "POST /channels/1002/webhooks", "POST /channels/1002/messages", "PUT /channels/1002/messages/pins/1004", "GET /channels/1002/messages/pins"} {
		test.Run(op, func(test *testing.T) {
			fixtureData := mock(test)
			metadata := fixtureData.setupMain()
			fixtureData.fail[op] = 403
			payload, err := fixtureData.create(test.Context(), guild, ownerID, mainID, metadata.panel, "project")
			if err == nil || payload != nil || len(fixtureData.channels) != 2 || len(fixtureData.hooks) != 0 {
				test.Fatal(payload, err, len(fixtureData.channels), fixtureData.calls)
			}
		})
	}

	fixtureData := mock(test)
	metadata := fixtureData.setupMain()
	fixtureData.fail["PUT /channels/1002/messages/pins/1004"] = 403
	fixtureData.fail["DELETE /channels/1002"] = 403
	_, err := fixtureData.create(test.Context(), guild, ownerID, mainID, metadata.panel, "project")
	if err == nil || !strings.Contains(err.Error(), "rollback was not confirmed") {
		test.Fatal(err)
	}
	delete(fixtureData.fail, "PUT /channels/1002/messages/pins/1004")
	if err = fixtureData.reconcileLog(test.Context(), guild, "1002", ""); err != nil {
		test.Fatal(err)
	}
	metadata, err = fixtureData.metadata(fixtureData.channels["1002"], guild)
	if err != nil || metadata.state != "ready" || !fixtureData.pins[metadata.panel] {
		test.Fatal(metadata, err)
	}
}

func (fixtureData *fixture) interaction(channel, userID string) *discordgo.Interaction {
	return &discordgo.Interaction{ID: "800", GuildID: guild, ChannelID: channel, AppID: botID, Token: "mock-interaction", Member: &discordgo.Member{User: &discordgo.User{ID: userID}}}
}

func TestOwnerActions(test *testing.T) {
	fixtureData := mock(test)
	channelID, metadata := fixtureData.provision()
	interaction := fixtureData.interaction(channelID, ownerID)
	ctx := test.Context()
	action := func(actionName, nonce string, vals ...string) (object, error) {
		return fixtureData.manageAction(ctx, interaction, actionName, ticket{panel: metadata.panel, nonce: nonce}, nonce != "", vals)
	}

	payload, err := action("show", "")
	if err != nil || !strings.Contains(payload["content"].(string), "private-mock-execution-token") {
		test.Fatal(err)
	}
	interaction.Member.User.ID = viewerID
	if _, err = action("show", ""); err != denied {
		test.Fatal(err)
	}
	interaction.Member.User.ID = ownerID
	payload, err = action("grant", "1", viewerID, viewerID, ownerID)
	if err != nil || !strings.Contains(payload["content"].(string), "Added.") || !strings.Contains(payload["content"].(string), "already exists") {
		test.Fatal(payload, err)
	}
	payload, err = action("revoke", "2", viewerID)
	if err != nil || !strings.Contains(payload["content"].(string), "Removed.") {
		test.Fatal(payload, err)
	}
	fixtureData.missing[viewerID] = 10007
	payload, err = action("grant", "3", viewerID)
	if err != nil || strings.Contains(payload["content"].(string), "Added.") {
		test.Fatal(payload, err)
	}
	fixtureData.hooks["900"] = &discordgo.Webhook{ID: "900", ChannelID: channelID, GuildID: guild, Type: 1, User: &discordgo.User{ID: "999"}}
	hook, err := fixtureData.hook(ctx, fixtureData.channels[channelID])
	if err != nil {
		test.Fatal(err)
	}

	key := "DELETE /webhooks/" + hook.ID
	fixtureData.fail[key] = 403
	if _, err = action("rotate", "4"); err == nil || len(fixtureData.hooks) != 2 {
		test.Fatal(err)
	}
	delete(fixtureData.fail, key)
	payload, err = action("rotate", "5")
	if err != nil || fixtureData.hooks[hook.ID] != nil || fixtureData.hooks["900"] == nil || len(fixtureData.hooks) != 2 {
		test.Fatal(payload, err)
	}
	hook, _ = fixtureData.hook(ctx, fixtureData.channels[channelID])
	delete(fixtureData.hooks, hook.ID)
	fixtureData.fail["POST /channels/"+channelID+"/webhooks"] = 403
	payload, err = action("rotate", "6")
	if err != nil || !strings.Contains(payload["content"].(string), "not confirmed") {
		test.Fatal(payload, err)
	}
	delete(fixtureData.fail, "POST /channels/"+channelID+"/webhooks")
	if _, err = action("rotate", "7"); err != nil {
		test.Fatal(err)
	}

	if _, err = action("cancel", "8"); err != nil {
		test.Fatal(err)
	}

	if _, err = action("destroy", "8"); err == nil || fixtureData.channels[channelID] == nil {
		test.Fatal("replayed cancellation")
	}

	if _, err = action("destroy", "9"); err != nil || fixtureData.channels[channelID] != nil {
		test.Fatal(err)
	}
}

func TestReconcileDeparture(test *testing.T) {
	fixtureData := mock(test)
	channelID, _ := fixtureData.provision()
	channel := fixtureData.channels[channelID]
	channel.PermissionOverwrites = append(channel.PermissionOverwrites, viewer(viewerID))
	fixtureData.missing[viewerID] = 10007
	if err := fixtureData.reconcileLog(test.Context(), guild, channelID, viewerID); err != nil {
		test.Fatal(err)
	}

	accessList, _ := inspect(channel, botID)
	if len(accessList.viewers) != 0 {
		test.Fatal(accessList)
	}

	for _, failure := range []int{10013, 10004} {
		fixtureData.missing[ownerID] = failure
		if err := fixtureData.reconcileLog(test.Context(), guild, channelID, ownerID); err == nil || fixtureData.channels[channelID] == nil {
			test.Fatal(failure, err)
		}
	}
	delete(fixtureData.missing, ownerID)
	if err := fixtureData.reconcileLog(test.Context(), guild, channelID, ownerID); err != nil || fixtureData.channels[channelID] == nil {
		test.Fatal("rejoin", err)
	}
	channel.PermissionOverwrites = channel.PermissionOverwrites[:2]
	if err := fixtureData.reconcileLog(test.Context(), guild, channelID, ""); err == nil || fixtureData.channels[channelID] == nil {
		test.Fatal("hint authorized live owner")
	}
	fixtureData.missing[ownerID] = 10007
	if err := fixtureData.reconcileLog(test.Context(), guild, channelID, ""); err != nil || fixtureData.channels[channelID] != nil {
		test.Fatal(err)
	}
}

func TestOverflowAndSimultaneousCreate(test *testing.T) {
	fixtureData := mock(test)
	metadata := fixtureData.setupMain()
	for index := range 50 {
		childID := fmt.Sprint(2000 + index)
		fixtureData.channels[childID] = &discordgo.Channel{ID: childID, GuildID: guild, ParentID: categoryID}
	}

	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := fixtureData.create(context.Background(), guild, ownerID, mainID, metadata.panel, "same")
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		test.Fatal(first, second)
	}

	cfg, err := fixtureData.metadata(fixtureData.channels[mainID], guild)
	if err != nil || len(strings.Split(cfg.categories, ",")) != 2 {
		test.Fatal(cfg, err)
	}
}

func TestEphemeralWebhookRoute(test *testing.T) {
	fixtureData := mock(test)
	channelID, metadata := fixtureData.provision()
	interaction := fixtureData.interaction(channelID, ownerID)
	interaction.Message = &discordgo.Message{ID: metadata.panel, ChannelID: channelID, Author: &discordgo.User{ID: botID}}
	interaction.Data = discordgo.MessageComponentInteractionData{CustomID: componentPrefix + "show"}
	start := len(fixtureData.calls)
	fixtureData.interact(test.Context(), interaction)
	if fixtureData.calls[start] != "POST /interactions/800/mock-interaction/callback" || fixtureData.payloads[start]["data"].(map[string]any)["flags"] != float64(64) {
		test.Fatal("missing private ack")
	}

	for index, payload := range fixtureData.payloads {
		raw, _ := json.Marshal(payload)
		if strings.Contains(string(raw), "private-mock-execution-token") && fixtureData.calls[index] != "PATCH /webhooks/200/mock-interaction/messages/@original" {
			test.Fatal("public token")
		}
	}
	interaction.Message.ID = "123"
	fixtureData.interact(test.Context(), interaction)
	payload := fixtureData.payloads[len(fixtureData.payloads)-1]
	if payload["content"] != stale.Error() {
		test.Fatal(payload)
	}
}

func TestCancelledREST(test *testing.T) {
	fixtureData := mock(test)
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	started := time.Now()
	err := fixtureData.call(ctx, "GET", "/private-token", nil, nil)
	if err == nil || strings.Contains(err.Error(), "private-token") || time.Since(started) > 2*time.Second {
		test.Fatal(err)
	}
}

func TestCreateModalRoundTrip(test *testing.T) {
	fixtureData := mock(test)
	metadata := fixtureData.setupMain()
	interaction := fixtureData.interaction(mainID, ownerID)
	interaction.Message = &discordgo.Message{ID: metadata.panel, ChannelID: mainID, Author: &discordgo.User{ID: botID}, Flags: 1 << 15}
	interaction.Data = discordgo.MessageComponentInteractionData{CustomID: componentPrefix + "create"}
	fixtureData.interact(test.Context(), interaction)
	callback := fixtureData.payloads[len(fixtureData.payloads)-1]
	if callback["type"] != float64(9) {
		test.Fatal(callback)
	}

	modalID := callback["data"].(map[string]any)["custom_id"].(string)
	interaction.ID = "801"
	interaction.Data = discordgo.ModalSubmitInteractionData{CustomID: modalID, Components: []discordgo.MessageComponent{&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "name", Value: "Ж"}}}}}
	start := len(fixtureData.calls)
	fixtureData.interact(test.Context(), interaction)
	progress := fixtureData.payloads[start]["data"].(map[string]any)
	if progress["flags"] != float64(64) || !strings.Contains(progress["content"].(string), "Creating") {
		test.Fatal(progress)
	}

	last := fixtureData.payloads[len(fixtureData.payloads)-1]
	if !strings.Contains(last["content"].(string), "Created <#") || len(fixtureData.hooks) != 1 {
		test.Fatal(last)
	}
	delete(fixtureData.expiry, "create:"+guild+":"+ownerID)
	fixtureData.interact(test.Context(), interaction)
	if len(fixtureData.hooks) != 1 || fixtureData.payloads[len(fixtureData.payloads)-1]["content"] != stale.Error() {
		test.Fatal("modal replay")
	}
}

func TestSetupMoveAndPermissionDrift(test *testing.T) {
	fixtureData := mock(test)
	channelID, metadata := fixtureData.provision()
	fixtureData.channels["750"] = &discordgo.Channel{ID: "750", GuildID: guild, Topic: "Other topic"}
	if _, err := fixtureData.setup(test.Context(), guild, viewerID, "750", categoryID); err == nil {
		test.Fatal("nonadministrator reconfigured guild")
	}

	if _, err := fixtureData.setup(test.Context(), guild, ownerID, "750", categoryID); err != nil {
		test.Fatal(err)
	}

	if fixtureData.channels[mainID].Topic != "Existing topic" || len(fixtureData.hooks) != 1 || fixtureData.channels[channelID] == nil {
		test.Fatal("reconfiguration damaged existing resources")
	}

	cfg, err := fixtureData.metadata(fixtureData.channels["750"], guild)
	if err != nil || cfg.kind != "main" {
		test.Fatal(err)
	}
	fixtureData.channels[channelID].PermissionOverwrites = append(fixtureData.channels[channelID].PermissionOverwrites, &discordgo.PermissionOverwrite{ID: "321", Allow: view})
	fixtureData.missing[ownerID] = 10007
	if err = fixtureData.reconcileLog(test.Context(), guild, channelID, ownerID); err != drift || fixtureData.channels[channelID] == nil {
		test.Fatal("unsafe cleanup", err)
	}

	last := len(fixtureData.calls) - 1
	if fixtureData.calls[last] != "PATCH /channels/"+channelID+"/messages/"+metadata.panel {
		test.Fatal("missing privacy warning", fixtureData.calls[last])
	}
}
