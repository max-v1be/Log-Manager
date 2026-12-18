package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestOwnerAndPrivacy(test *testing.T) {
	for _, testCase := range []struct {
		name   string
		change func(*discordgo.Channel)
		owner  string
		fail   bool
	}{
		{"owner and viewer", func(channel *discordgo.Channel) {
			channel.PermissionOverwrites = append(channel.PermissionOverwrites, viewer(viewerID))
		}, ownerID, false},
		{"missing owner", func(channel *discordgo.Channel) { channel.PermissionOverwrites = channel.PermissionOverwrites[:2] }, "", false},
		{"two owners", func(channel *discordgo.Channel) {
			overwriteCopy := *channel.PermissionOverwrites[2]
			overwriteCopy.ID = viewerID
			channel.PermissionOverwrites = append(channel.PermissionOverwrites, &overwriteCopy)
		}, "", true},
		{"role access", func(channel *discordgo.Channel) {
			channel.PermissionOverwrites = append(channel.PermissionOverwrites, &discordgo.PermissionOverwrite{ID: "77", Allow: view})
		}, "", true},
		{"role pin", func(channel *discordgo.Channel) { channel.PermissionOverwrites[2].Type = 0 }, "", true},
		{"owner writes", func(channel *discordgo.Channel) { channel.PermissionOverwrites[2].Deny &^= 1 << 11 }, "", true},
		{"everyone exposed", func(channel *discordgo.Channel) { channel.PermissionOverwrites[0].Deny &^= view }, "", true},
		{"viewer inherits pin", func(channel *discordgo.Channel) {
			overwriteCopy := viewer(viewerID)
			overwriteCopy.Deny &^= pin
			channel.PermissionOverwrites = append(channel.PermissionOverwrites, overwriteCopy)
		}, "", true},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			channel := &discordgo.Channel{GuildID: guild, PermissionOverwrites: overwrites(guild, botID, ownerID)}
			testCase.change(channel)
			accessList, err := inspect(channel, botID)
			if (err != nil) != testCase.fail || !testCase.fail && accessList.owner != testCase.owner {
				test.Fatal(accessList, err)
			}
		})
	}
}

func TestMetadataScope(test *testing.T) {
	fixtureData := mock(test)
	metadata := fixtureData.setupMain()
	original := *fixtureData.channels[mainID]
	for _, change := range []func(*discordgo.Channel){func(channel *discordgo.Channel) { channel.ID = "42" }, func(channel *discordgo.Channel) { channel.GuildID = "42" }, func(channel *discordgo.Channel) { channel.Type = 4 }, func(channel *discordgo.Channel) { channel.Topic += "\n" + prefix + "AAAA" }, func(channel *discordgo.Channel) { channel.Topic = tamper(channel.Topic) }, func(channel *discordgo.Channel) { channel.Topic = metadata.line() }} {
		channelInfo := original
		change(&channelInfo)
		if _, err := fixtureData.metadata(&channelInfo, guild); err == nil {
			test.Fatal(channelInfo.Topic)
		}
	}

	if _, err := topic(strings.Repeat("😀", 512), metadata.line()); err == nil {
		test.Fatal("topic overflow")
	}
}

func TestNames(test *testing.T) {
	for _, bad := range []string{"", "DIsCoRd-server", "xcLYdex", "hi/@everyone", strings.Repeat("a", 81)} {
		if _, err := channelName(bad); err == nil {
			test.Fatal(bad)
		}
	}

	text, err := channelName("  My  Project  ")
	if text != "my-project" || err != nil {
		test.Fatal(text, err)
	}
}

func TestBindings(test *testing.T) {
	fixtureData := mock(test)
	interaction := fixtureData.interaction(mainID, ownerID)
	signed := fixtureData.bind(interaction, "rotate", "900", 0)
	if len(componentPrefix+signed) > 100 {
		test.Fatal(signed)
	}

	if _, err := fixtureData.ticket(interaction, signed); err != nil {
		test.Fatal(err)
	}

	for _, bad := range []string{signed + "x", strings.Replace(signed, "rotate", "destroy", 1), signed[:4]} {
		if _, err := fixtureData.ticket(interaction, bad); err == nil {
			test.Fatal(bad)
		}
	}

	for _, pair := range [][2]string{{mainID, viewerID}, {categoryID, ownerID}} {
		if _, err := fixtureData.ticket(fixtureData.interaction(pair[0], pair[1]), signed); err == nil {
			test.Fatal(pair)
		}
	}

	fields := "rotate.900.0." + strconv.FormatInt(time.Now().Add(-time.Second).Unix(), 36) + ".800"
	if _, err := fixtureData.ticket(interaction, fields+"."+signature(fixtureData.ticketKey, guild, mainID, ownerID, fields)); err == nil {
		test.Fatal("expired")
	}
}

func TestSettingsPanel(test *testing.T) {
	payload := panel(marker{kind: "log"}, access{owner: ownerID, viewers: []string{"987654321"}})
	raw, err := json.Marshal(payload)
	if err != nil {
		test.Fatal(err)
	}

	var rendered message
	if err := json.Unmarshal(raw, &rendered); err != nil {
		test.Fatal(err)
	}

	if !matchesPanel(&rendered, payload) || len(rendered.Components) != 1 {
		test.Fatal("unchanged settings panel would be rewritten")
	}

	container := rendered.Components[0]
	parts := container.Components
	var layout []int
	for _, part := range parts {
		layout = append(layout, part.Type)
	}

	if container.AccentColor != 0xe0474c || !slices.Equal(layout, []int{10, 14, 10, 1, 14, 10, 1, 14, 1}) {
		test.Fatal("unexpected panel appearance", layout)
	}

	if !strings.Contains(parts[0].Content, "<@"+ownerID+">") || !strings.Contains(parts[2].Content, webhookWarning) ||
		!strings.Contains(parts[5].Content, "Viewers") || strings.Contains(string(raw), "987654321") || strings.Contains(string(raw), "/api/webhooks/") {
		test.Fatal("incorrect public panel text")
	}

	for index, actions := range map[int][]string{
		3: {"show", "regen"},
		6: {"add", "remove", "members"},
		8: {"delete"},
	} {
		buttons := parts[index].Components
		if len(buttons) != len(actions) {
			test.Fatal("unexpected button count", index)
		}

		for position, action := range actions {
			if buttons[position].CustomID != componentPrefix+action {
				test.Fatal("unexpected button", action)
			}
		}
	}

	remove := &parts[8].Components[0]
	if remove.Style != 4 || remove.Emoji == nil {
		test.Fatal("missing destructive action styling")
	}

	remove.Emoji = nil
	if matchesPanel(&rendered, payload) {
		test.Fatal("missing button icon should trigger a panel update")
	}
}

func TestPanelsPagination(test *testing.T) {
	fixtureData := mock(test)
	accessList := access{owner: ownerID}
	for index := range 51 {
		accessList.viewers = append(accessList.viewers, fmt.Sprint(10000+index))
	}

	for _, kind := range []string{"main", "log"} {
		payload := panel(marker{kind: kind}, accessList)
		raw, _ := json.Marshal(payload)
		var msg discordgo.Message
		if err := json.Unmarshal(raw, &msg); err != nil {
			test.Fatal("DiscordGo component decoding", err)
		}

		if msg.Flags != 1<<15 || len(msg.Components) != 1 || msg.Components[0].Type() != 17 || !strings.Contains(string(raw), `"parse":[]`) || payload["content"] != nil || payload["embeds"] != nil {
			test.Fatal(string(raw))
		}
	}

	interaction := fixtureData.interaction(mainID, ownerID)
	bind := func(text string, index int) string { return fixtureData.bind(interaction, text, "123", index) }
	for _, index := range []int{0, 1, 2, 99} {
		payload := page(accessList, index, true, bind)
		rows := payload["components"].([]object)
		options := rows[0]["components"].([]object)[0]["options"].([]object)
		if len(options) > 25 || len(options) == 0 {
			test.Fatal(index)
		}

		if index >= 2 && len(options) != 1 {
			test.Fatal(options)
		}
	}

	if page(access{}, 1, false, bind)["content"] != "No viewers yet." {
		test.Fatal("empty state")
	}
}

func TestPinsPaginationAndRateLimit(test *testing.T) {
	fixtureData := mock(test)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch hits.Add(1) {
		case 1:
			writer.WriteHeader(429)
			fmt.Fprint(writer, `{"retry_after":0.001,"global":false}`)
		case 2:
			fmt.Fprint(writer, `{
  "items": [
    {
      "message": {
        "id": "2"
      },
      "pinned_at": "2026-01-01T01:00:00Z"
    }
  ],
  "has_more": true
}`)
		case 3:
			if request.URL.Query().Get("before") == "" {
				test.Error("cursor missing")
			}
			fmt.Fprint(writer, `{"items":[{"message":{"id":"3"}}],"has_more":false}`)
		}
	}))
	defer server.Close()
	fixtureData.base = server.URL
	ok, err := fixtureData.pinned(test.Context(), "1", "3")
	if err != nil || !ok || hits.Load() != 3 {
		test.Fatal(ok, err, hits.Load())
	}
}

func TestWebhookIdentityAndFallback(test *testing.T) {
	fixtureData := mock(test)
	channelID, _ := fixtureData.provision()
	channel := fixtureData.channels[channelID]
	hook, _ := fixtureData.hook(test.Context(), channel)
	stub := *hook
	stub.Token = ""
	payload, err := fixtureData.credential(test.Context(), channel, &stub)
	if err != nil || !strings.Contains(payload["content"].(string), hook.Token) {
		test.Fatal(err)
	}
	fixtureData.hooks[hook.ID].Token = ""
	if _, err = fixtureData.credential(test.Context(), channel, &stub); err == nil {
		test.Fatal("blank URL")
	}

	second := *hook
	second.ID = "432"
	fixtureData.hooks[second.ID] = &second
	if _, err = fixtureData.hook(test.Context(), channel); !errors.Is(err, ambiguous) {
		test.Fatal(err)
	}

	for _, alter := range []func(*discordgo.Webhook){func(overwrite *discordgo.Webhook) { overwrite.GuildID = "42" }, func(overwrite *discordgo.Webhook) { overwrite.ChannelID = "42" }, func(overwrite *discordgo.Webhook) { overwrite.Type = 2 }, func(overwrite *discordgo.Webhook) { overwrite.ApplicationID = "42" }, func(overwrite *discordgo.Webhook) { overwrite.User = nil }} {
		value := *hook
		alter(&value)
		if fixtureData.hookMatch(&value, channel) {
			test.Fatal("unverified hook")
		}
	}
}

func TestConcurrentAccessAndMultipleDepartures(test *testing.T) {
	fixtureData := mock(test)
	channelID, metadata := fixtureData.provision()
	results := make(chan error, 2)
	for index := range 2 {
		go func() {
			interaction := fixtureData.interaction(channelID, ownerID)
			_, err := fixtureData.manageAction(test.Context(), interaction, "grant", ticket{nonce: fmt.Sprint(index), panel: metadata.panel}, true, []string{fmt.Sprint(8000 + index)})
			results <- err
		}()
	}

	for range 2 {
		if err := <-results; err != nil {
			test.Fatal(err)
		}
	}

	accessList, _ := inspect(fixtureData.channels[channelID], botID)
	if len(accessList.viewers) != 2 {
		test.Fatal(accessList)
	}
	delete(fixtureData.expiry, "create:"+guild+":"+ownerID)
	main, _ := fixtureData.metadata(fixtureData.channels[mainID], guild)
	if _, err := fixtureData.create(test.Context(), guild, ownerID, mainID, main.panel, "another"); err != nil {
		test.Fatal(err)
	}
	fixtureData.missing[ownerID] = 10007
	fixtureData.reconcile(test.Context(), event{guild: guild, user: ownerID})
	if len(fixtureData.channels) != 2 {
		test.Fatal("orphan remains")
	}
}

func TestTransientStateAndCancellation(test *testing.T) {
	fixtureData := mock(test)
	release, ok := fixtureData.tryLock("a")
	if !ok {
		test.Fatal()
	}

	if _, ok = fixtureData.tryLock("a"); ok {
		test.Fatal("double lock")
	}

	other := fixtureData.lock("b")
	other()
	release()
	if len(fixtureData.locks) != 0 {
		test.Fatal(fixtureData.locks)
	}
	fixtureData.expiry["expired"] = time.Now().Add(-time.Second)
	if !fixtureData.reserve("expired", 1) {
		test.Fatal("expired reservation")
	}

	for index := range 4096 {
		fixtureData.expiry[fmt.Sprint(index)] = time.Now().Add(time.Minute)
	}

	if fixtureData.reserve("overflow", 60) {
		test.Fatal("unbounded reservations")
	}

	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	before := len(fixtureData.calls)
	fixtureData.reconcile(ctx, event{guild: guild})
	if slices.Contains(fixtureData.calls[before:], "DELETE") {
		test.Fatal("cancelled worker mutated state")
	}
}

// tamper flips one bit in the middle of an encrypted topic line
func tamper(original string) string {
	data := []byte(original)
	data[len(data)/2] ^= 0x01
	return string(data)
}
