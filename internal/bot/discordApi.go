package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/bwmarrin/discordgo"
)

type object = map[string]any

type api struct {
	session *discordgo.Session
	base    string
	key     []byte
	meta    []byte
}

type apiError struct{ status, code int }

func (failure apiError) Error() string {
	return fmt.Sprintf("Discord request failed (HTTP %d, code %d).", failure.status, failure.code)
}

func unknown(err error, code int) bool {
	var failure apiError
	return errors.As(err, &failure) && failure.status == 404 && failure.code == code
}

// The shared HTTP transport also covers DiscordGo's Gateway discovery request
func (client api) call(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return errors.New("Cannot encode Discord request.")
		}
	}

	request, err := http.NewRequestWithContext(ctx, method, client.base+path, bytes.NewReader(payload))
	if err != nil {
		return errors.New("Invalid Discord request.")
	}

	endpoint := discordRoute(method, request.URL.Path)
	request.Header.Set("User-Agent", client.session.UserAgent)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	if !endpoint.interaction {
		request.Header.Set("Authorization", client.session.Token)
		if method != "GET" && (strings.HasPrefix(path, "/channels/") || strings.HasPrefix(path, "/guilds/") || strings.HasPrefix(path, "/webhooks/")) {
			request.Header.Set("X-Audit-Log-Reason", "Log%20Manager")
		}
	}

	response, err := client.session.Client.Do(request)
	if err != nil {
		if ctx.Err() == context.Canceled {
			return context.Canceled
		}

		// Transport errors can include a private interaction URL
		slog.Warn("Discord request not confirmed", "route", endpoint.template, "error_type", fmt.Sprintf("%T", err))
		return errors.New("Discord did not confirm the request. Check the current state before retrying.")
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return errors.New("Could not read the Discord response.")
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure struct{ Code int }
		_ = json.Unmarshal(data, &failure)
		return apiError{response.StatusCode, failure.Code}
	}

	if out != nil && json.Unmarshal(data, out) != nil {
		return errors.New("Discord returned an unreadable response.")
	}

	return nil
}

func (client api) channel(ctx context.Context, guildID, channelID string) (*discordgo.Channel, error) {
	var channel discordgo.Channel
	err := client.call(ctx, "GET", "/channels/"+channelID, nil, &channel)
	if err == nil && (channel.GuildID != guildID || channel.ID != channelID) {
		err = drift
	}

	return &channel, err
}

func (client api) member(ctx context.Context, guildID, userID string) (*discordgo.Member, error) {
	var member discordgo.Member
	err := client.call(ctx, "GET", "/guilds/"+guildID+"/members/"+userID, nil, &member)
	if err == nil && (member.User == nil || member.User.ID != userID) {
		err = drift
	}

	return &member, err
}

func (client api) channels(ctx context.Context, guildID string) ([]*discordgo.Channel, error) {
	var list []*discordgo.Channel
	err := client.call(ctx, "GET", "/guilds/"+guildID+"/channels", nil, &list)
	return list, err
}

// Preserve unrelated topic lines and reject concurrent edits
func (client api) mark(ctx context.Context, channel *discordgo.Channel, metadata marker) error {
	current, err := client.channel(ctx, channel.GuildID, channel.ID)
	if err != nil {
		return err
	}

	if current.Topic != channel.Topic {
		return drift
	}

	line, err := client.topicLine(metadata)
	if err != nil {
		return err
	}

	updatedTopic, err := topic(channel.Topic, line)
	if err != nil {
		return err
	}
	err = client.call(ctx, "PATCH", "/channels/"+channel.ID, object{"topic": updatedTopic}, nil)
	if err == nil {
		channel.Topic = updatedTopic
	}

	return err
}

type pinPage struct {
	Items []struct {
		PinnedAt string              `json:"pinned_at"`
		Message  struct{ ID string } `json:"message"`
	}
	More bool `json:"has_more"`
}

// Follow Discord's pin cursor until the panel is found
func (client api) pinned(ctx context.Context, channelID, messageID string) (bool, error) {
	path := "/channels/" + channelID + "/messages/pins?limit=50"
	cursor := ""
	for {
		var page pinPage
		pageURL := path
		if cursor != "" {
			pageURL += "&before=" + url.QueryEscape(cursor)
		}

		if err := client.call(ctx, http.MethodGet, pageURL, nil, &page); err != nil {
			return false, err
		}

		for _, item := range page.Items {
			if item.Message.ID == messageID {
				return true, nil
			}
		}

		if !page.More {
			return false, nil
		}

		if len(page.Items) == 0 {
			return false, drift
		}

		next := page.Items[len(page.Items)-1].PinnedAt
		if next == "" || next == cursor {
			return false, drift
		}
		cursor = next
	}
}
