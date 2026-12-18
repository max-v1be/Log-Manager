package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// Require one verified creation panel per server
func (bot *Bot) mainChannel(list []*discordgo.Channel, guildID string) (*discordgo.Channel, marker, error) {
	var main *discordgo.Channel
	var cfg marker
	for _, channel := range list {
		if channel == nil || channel.GuildID != guildID || channel.Type != 0 {
			continue
		}

		metadata, err := bot.metadata(channel, guildID)
		if err != nil {
			// Namespaced channels with unverifiable metadata block setup rather than being skipped
			if hasNamespace(channel) {
				return nil, cfg, drift
			}
			continue
		}

		if metadata.kind == "main" {
			if main != nil {
				return nil, cfg, drift
			}
			main = channel
			cfg = metadata
		}
	}

	return main, cfg, nil
}

func (bot *Bot) category(ctx context.Context, guildID, name string) (string, error) {
	var channel discordgo.Channel
	err := bot.call(ctx, "POST", "/guilds/"+guildID+"/channels", object{
		"type": 4,
		"name": name,
	}, &channel)
	if err == nil && (channel.Type != 4 || channel.GuildID != guildID || !id(channel.ID)) {
		err = drift
	}

	return channel.ID, err
}

// Check both the administrator and bot permissions before writing
func (bot *Bot) setup(ctx context.Context, guildID, userID, target, categoryID string) (object, error) {
	unlock := bot.lock("guild:" + guildID)
	defer unlock()
	snapshot, err := bot.permissions(ctx, guildID)
	if err != nil {
		return nil, err
	}

	if err := bot.require(ctx, snapshot, nil, userID, administrator); err != nil {
		return nil, err
	}

	if err := bot.require(ctx, snapshot, nil, bot.id, provisionPermissions); err != nil {
		return nil, fmt.Errorf("Cannot apply the private channel overwrites. %w", err)
	}

	list, err := bot.channels(ctx, guildID)
	if err != nil {
		return nil, err
	}

	channel := findChannel(list, guildID, target)
	if channel == nil || channel.Type != 0 {
		return nil, errors.New("Choose a text channel for the panel.")
	}

	if err = bot.require(ctx, snapshot, channel, bot.id, operate); err != nil {
		return nil, err
	}

	old, metadata, err := bot.mainChannel(list, guildID)
	if err != nil {
		return nil, err
	}

	if hasNamespace(channel) && (old == nil || old.ID != channel.ID) {
		return nil, drift
	}

	var existing *message
	if old != nil {
		existing, err = bot.readPanel(ctx, metadata)
		if err != nil {
			return nil, err
		}
	}

	categories := metadata.categories
	if categoryID != "" {
		category := findChannel(list, guildID, categoryID)
		if category == nil || category.Type != 4 {
			return nil, drift
		}

		if err = bot.require(ctx, snapshot, category, bot.id, manage); err != nil {
			return nil, err
		}

		if strings.Split(categories, ",")[0] != categoryID {
			categories = categoryID
		}
	}

	if categories == "" {
		categories, err = bot.category(ctx, guildID, "Logs")
		if err != nil {
			return nil, err
		}
	}

	if old != nil && old.ID != channel.ID {
		if existing != nil {
			if err = bot.call(ctx, "DELETE", "/channels/"+old.ID+"/messages/"+metadata.panel, nil, nil); err != nil && !unknown(err, 10008) {
				return nil, err
			}
		}

		current, err := bot.channel(ctx, guildID, old.ID)
		if err != nil {
			return nil, err
		}

		if current.Topic != old.Topic {
			return nil, drift
		}

		updatedTopic, err := topic(old.Topic, "")
		if err != nil {
			return nil, err
		}

		if err = bot.call(ctx, "PATCH", "/channels/"+old.ID, object{"topic": updatedTopic}, nil); err != nil {
			return nil, err
		}
	}

	categoriesChanged := metadata.categories != categories
	if old == nil || old.ID != channel.ID {
		existing = nil
		metadata = marker{"main", bot.id, guildID, channel.ID, "-", "0", "creating", categories}
	} else {
		metadata.categories = categories
	}

	// New panels persist the category list with their message ID
	if existing != nil && categoriesChanged {
		if err = bot.mark(ctx, channel, metadata); err != nil {
			return nil, err
		}
	}
	_, err = bot.publishPanel(ctx, channel, metadata, access{}, existing, true)
	return reply("Log channel panel ready."), err
}

func findChannel(list []*discordgo.Channel, guildID, channelID string) *discordgo.Channel {
	for _, candidate := range list {
		if candidate != nil && candidate.GuildID == guildID && candidate.ID == channelID {
			return candidate
		}
	}

	return nil
}

// Reuse existing categories before creating another one
func (bot *Bot) available(ctx context.Context, channel *discordgo.Channel, metadata marker, list []*discordgo.Channel) (string, error) {
	ids := strings.Split(metadata.categories, ",")
	counts := map[string]int{}
	valid := map[string]bool{}
	for _, channelInfo := range list {
		if channelInfo == nil || channelInfo.GuildID != channel.GuildID {
			continue
		}
		counts[channelInfo.ParentID]++
		if channelInfo.Type == 4 {
			valid[channelInfo.ID] = true
		}
	}

	if !valid[ids[0]] {
		return "", errors.New("Configured category is missing. Run /setup again.")
	}

	for _, candidateID := range ids {
		if valid[candidateID] && counts[candidateID] < 50 {
			return candidateID, nil
		}
	}

	if len(list) >= 499 {
		return "", errors.New("This server has reached the channel limit.")
	}

	categoryID, err := bot.category(ctx, channel.GuildID, "Logs "+strconv.Itoa(len(ids)+1))
	if err != nil {
		return "", err
	}
	ids = slices.DeleteFunc(ids, func(candidateID string) bool { return !valid[candidateID] })
	metadata.categories = strings.Join(append(ids, categoryID), ",")
	return categoryID, bot.mark(ctx, channel, metadata)
}

// Serialize creation while counting available category slots
func (bot *Bot) create(ctx context.Context, guildID, userID, mainID, panelID, name string) (object, error) {
	name, err := channelName(name)
	if err != nil {
		return nil, err
	}

	if !bot.reserve("create:"+guildID+":"+userID, 5) {
		return nil, errors.New("Wait five seconds before creating another channel.")
	}

	release, ok := bot.tryLock("user:" + guildID + ":" + userID)
	if !ok {
		return nil, errors.New("Your channel is still being created.")
	}
	defer release()
	unlock := bot.lock("guild:" + guildID)
	defer unlock()
	list, err := bot.channels(ctx, guildID)
	if err != nil {
		return nil, err
	}

	main, metadata, err := bot.mainChannel(list, guildID)
	if err != nil {
		return nil, err
	}

	if main == nil || main.ID != mainID || metadata.panel != panelID || metadata.state != "ready" {
		return nil, stale
	}

	if err = bot.proof(ctx, metadata); err != nil {
		return nil, err
	}

	snapshot, err := bot.permissions(ctx, guildID)
	if err != nil {
		return nil, err
	}

	if err = bot.require(ctx, snapshot, main, userID, view); err != nil {
		return nil, err
	}

	if err = bot.require(ctx, snapshot, nil, bot.id, provisionPermissions); err != nil {
		return nil, err
	}

	categoryID, err := bot.available(ctx, main, metadata, list)
	if err != nil {
		return nil, err
	}

	category := findChannel(list, guildID, categoryID)
	if category == nil {
		// An overflow category created after the listing is absent from the snapshot
		category, err = bot.channel(ctx, guildID, categoryID)
		if err != nil {
			return nil, err
		}
	}

	if category.Type != 4 {
		return nil, drift
	}

	if err = bot.require(ctx, snapshot, category, bot.id, operate); err != nil {
		return nil, err
	}

	meta := marker{"log", bot.id, guildID, "0", userID, "0", "creating", "-"}
	topicText, err := bot.topicLine(meta)
	if err != nil {
		return nil, err
	}

	var channel discordgo.Channel
	// Apply every overwrite in the creation request to avoid a public interval
	payload := object{
		"type":                  0,
		"name":                  name,
		"parent_id":             categoryID,
		"topic":                 topicText,
		"permission_overwrites": overwrites(guildID, bot.id, userID),
	}
	err = bot.call(ctx, "POST", "/guilds/"+guildID+"/channels", payload, &channel)
	if err != nil {
		return nil, err
	}

	if !id(channel.ID) || channel.GuildID != guildID || channel.Type != 0 || channel.ParentID != categoryID || channel.Topic != topicText {
		return nil, drift
	}

	channelUnlock := bot.lock("channel:" + channel.ID)
	defer channelUnlock()
	meta.channel = channel.ID
	provision := func() error {
		accessList, err := inspect(&channel, bot.id)
		if err != nil || accessList.owner != userID {
			return drift
		}

		if _, err = bot.newHook(ctx, &channel); err != nil {
			return err
		}

		if _, err = bot.syncPanel(ctx, &channel, meta, accessList, true); err != nil {
			return err
		}
		_, err = bot.member(ctx, guildID, userID)
		return err
	}

	if err = provision(); err != nil {
		current, check := bot.channel(ctx, guildID, channel.ID)
		if check == nil && current.Topic == channel.Topic {
			check = bot.call(ctx, "DELETE", "/channels/"+channel.ID, nil, nil)
		} else if check == nil {
			check = drift
		}

		if check != nil && !unknown(check, 10003) {
			slog.Warn("Log channel rollback not confirmed", "guild", guildID, "channel", channel.ID, "reason", check)
			return nil, fmt.Errorf("Provisioning failed and rollback was not confirmed for <#%s>. %w", channel.ID, err)
		}
		slog.Warn("Log channel provisioning failed; channel removed", "guild", guildID, "channel", channel.ID, "reason", err)
		return nil, fmt.Errorf("Provisioning failed. The partial channel was removed. %w", err)
	}

	return reply("Created <#"+channel.ID+">", row(object{
		"type":  2,
		"style": 5,
		"label": "Open channel",
		"url":   "https://discord.com/channels/" + guildID + "/" + channel.ID,
	})), nil
}
