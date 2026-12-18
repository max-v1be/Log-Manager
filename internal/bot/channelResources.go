package bot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/bwmarrin/discordgo"

	"logmanager/internal/assets"
)

type message struct {
	ID         string
	ChannelID  string `json:"channel_id"`
	Author     *discordgo.User
	WebhookID  string `json:"webhook_id"`
	Flags      int
	Pinned     bool
	Components []component
}

type component struct {
	Type           int
	Label, Content string
	Style          int
	Disabled       bool
	AccentColor    int `json:"accent_color"`
	Emoji          *struct{ Name string }
	CustomID       string `json:"custom_id"`
	Components     []component
}

func authentic(msg message, channelID, botID, kind string) bool {
	if !id(msg.ID) || msg.ChannelID != channelID || msg.Author == nil || msg.Author.ID != botID || msg.WebhookID != "" {
		return false
	}

	if msg.Flags&(1<<15) == 0 || len(msg.Components) != 1 || msg.Components[0].Type != 17 {
		return false
	}

	key := componentPrefix + "create"
	if kind == "log" {
		key = componentPrefix + "show"
	}

	for _, rowItem := range msg.Components[0].Components {
		if rowItem.Type == 1 {
			for _, buttonItem := range rowItem.Components {
				if buttonItem.Type == 2 && buttonItem.CustomID == key {
					return true
				}
			}
		}
	}

	return false
}

// A missing message is repairable. Never edit a message with a different author or panel identity
func (bot *Bot) readPanel(ctx context.Context, metadata marker) (*message, error) {
	if metadata.panel == "0" {
		return nil, nil
	}

	var msg message
	err := bot.call(ctx, "GET", "/channels/"+metadata.channel+"/messages/"+metadata.panel, nil, &msg)
	if unknown(err, 10008) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	if !authentic(msg, metadata.channel, bot.id, metadata.kind) || msg.ID != metadata.panel {
		return nil, drift
	}

	return &msg, nil
}

func (bot *Bot) proof(ctx context.Context, metadata marker) error {
	current, err := bot.readPanel(ctx, metadata)
	if err == nil && current == nil {
		return stale
	}

	return err
}

// Compare only the fields we render. Discord assigns component IDs of its own
func matchesPanel(current *message, payload object) bool {
	data, err := json.Marshal(payload)
	var desired message
	return err == nil && json.Unmarshal(data, &desired) == nil && reflect.DeepEqual(current.Components, desired.Components)
}

// Verify the channel and webhook creator before using a token
func (bot *Bot) hookMatch(hook *discordgo.Webhook, channel *discordgo.Channel) bool {
	if hook == nil || !id(hook.ID) || hook.GuildID != channel.GuildID || hook.ChannelID != channel.ID || hook.Type != 1 {
		return false
	}

	// Either source can establish ownership. Reject conflicting identities
	if hook.ApplicationID != "" && hook.ApplicationID != bot.id {
		return false
	}

	if hook.User != nil {
		return hook.User.ID == bot.id
	}

	return hook.ApplicationID == bot.id
}

var ambiguous = errors.New("Multiple managed webhooks found. Administrator repair is required.")

func (bot *Bot) hook(ctx context.Context, channel *discordgo.Channel) (*discordgo.Webhook, error) {
	var hooks []*discordgo.Webhook
	if err := bot.call(ctx, "GET", "/channels/"+channel.ID+"/webhooks", nil, &hooks); err != nil {
		return nil, err
	}

	var result *discordgo.Webhook
	for _, hook := range hooks {
		if bot.hookMatch(hook, channel) {
			if result != nil {
				return nil, ambiguous
			}
			result = hook
		}
	}

	return result, nil
}

func (bot *Bot) newHook(ctx context.Context, channel *discordgo.Channel) (*discordgo.Webhook, error) {
	if index, err := channelName(channel.Name); err != nil || index != channel.Name {
		return nil, errors.New("The actual channel name cannot be used as the webhook name.")
	}

	var hook discordgo.Webhook
	err := bot.call(ctx, "POST", "/channels/"+channel.ID+"/webhooks", object{
		"name":   channel.Name,
		"avatar": assets.WebhookAvatar,
	}, &hook)
	if err == nil && (!bot.hookMatch(&hook, channel) || hook.Name != channel.Name) {
		err = drift
	}

	return &hook, err
}

var tokenPattern = regexp.MustCompile("^[A-Za-z0-9._-]{16,}$")

// Fetch missing tokens only on demand
func (bot *Bot) credential(ctx context.Context, channel *discordgo.Channel, hook *discordgo.Webhook) (object, error) {
	if hook == nil {
		return nil, errors.New("The webhook is missing. Select Regenerate webhook to create one.")
	}

	if hook.Token == "" {
		var full discordgo.Webhook
		if err := bot.call(ctx, "GET", "/webhooks/"+hook.ID, nil, &full); err != nil {
			return nil, err
		}

		if full.ID != hook.ID || !bot.hookMatch(&full, channel) {
			return nil, drift
		}
		hook = &full
	}

	if !tokenPattern.MatchString(hook.Token) {
		return nil, errors.New("Discord did not return a usable webhook token.")
	}

	return reply(webhookWarning + "\n```\nhttps://discord.com/api/webhooks/" + hook.ID + "/" + hook.Token + "\n```"), nil
}

func (bot *Bot) syncPanel(ctx context.Context, channel *discordgo.Channel, metadata marker, accessList access, forcePin bool) (marker, error) {
	current, err := bot.readPanel(ctx, metadata)
	if err != nil {
		return metadata, err
	}

	return bot.publishPanel(ctx, channel, metadata, accessList, current, forcePin)
}

// Save the message ID before pinning so interrupted setup can resume
func (bot *Bot) publishPanel(ctx context.Context, channel *discordgo.Channel, metadata marker, accessList access, current *message, forcePin bool) (marker, error) {
	payload := panel(metadata, accessList)
	path := "/channels/" + channel.ID + "/messages"
	create := current == nil
	if create {
		payload["nonce"] = signature(bot.key, "message", channel.ID, metadata.kind, metadata.panel)
		payload["enforce_nonce"] = true
		var msg message
		if err := bot.call(ctx, "POST", path, payload, &msg); err != nil {
			return metadata, err
		}

		if !authentic(msg, channel.ID, bot.id, metadata.kind) {
			return metadata, drift
		}
		metadata.panel = msg.ID
		if metadata.kind == "log" {
			metadata.state = "creating"
		}

		if err := bot.mark(ctx, channel, metadata); err != nil {
			return metadata, err
		}
	} else if !matchesPanel(current, payload) {
		if err := bot.call(ctx, "PATCH", path+"/"+metadata.panel, payload, nil); err != nil {
			return metadata, err
		}
	}

	if create || (forcePin || metadata.state == "creating") && !current.Pinned {
		if err := bot.call(ctx, "PUT", path+"/pins/"+metadata.panel, nil, nil); err != nil {
			return metadata, err
		}

		ok, err := bot.pinned(ctx, channel.ID, metadata.panel)
		if err != nil {
			return metadata, err
		}

		if !ok {
			return metadata, errors.New("Discord did not confirm the management panel pin.")
		}
	}

	if metadata.state != "ready" {
		metadata.state = "ready"
		return metadata, bot.mark(ctx, channel, metadata)
	}

	return metadata, nil
}

func (bot *Bot) logs(ctx context.Context, guildID, channelID string) (*discordgo.Channel, marker, access, error) {
	channel, err := bot.channel(ctx, guildID, channelID)
	if err != nil {
		return nil, marker{}, access{}, err
	}

	metadata, err := bot.metadata(channel, guildID)
	if err != nil || metadata.kind != "log" {
		return channel, metadata, access{}, drift
	}

	accessList, err := inspect(channel, bot.id)
	if err == nil && accessList.owner != "" && accessList.owner != metadata.owner {
		err = drift
	}

	return channel, metadata, accessList, err
}

func (bot *Bot) owner(ctx context.Context, guildID, channelID, userID string, repair bool) (*discordgo.Channel, marker, access, error) {
	channel, metadata, accessList, err := bot.logs(ctx, guildID, channelID)
	if err == nil && (accessList.owner != userID || metadata.state != "ready") {
		err = denied
	}

	if err == nil {
		var member *discordgo.Member
		member, err = bot.member(ctx, guildID, userID)
		if err == nil && member.User.Bot {
			err = denied
		}
	}

	// Repair reads and validates the panel in syncPanel
	if err == nil && !repair {
		err = bot.proof(ctx, metadata)
	}

	return channel, metadata, accessList, err
}

// Permission checks share one guild snapshot for a single operation. Role data
// and member credentials never persist across interactions
type permissions struct {
	guild   discordgo.Guild
	members map[string]*discordgo.Member
}

func (bot *Bot) permissions(ctx context.Context, guildID string) (*permissions, error) {
	snapshot := &permissions{members: make(map[string]*discordgo.Member)}
	if err := bot.call(ctx, "GET", "/guilds/"+guildID, nil, &snapshot.guild); err != nil {
		return nil, err
	}

	if snapshot.guild.ID != guildID {
		return nil, drift
	}

	return snapshot, nil
}

// Apply server roles, role overrides and individual overrides in order
func (snapshot *permissions) effective(channel *discordgo.Channel, member *discordgo.Member) int64 {
	guild := snapshot.guild
	guildID := guild.ID
	if guild.OwnerID == member.User.ID {
		return (1 << 62) - 1
	}

	var bits int64
	for _, role := range guild.Roles {
		if role.ID == guildID || slices.Contains(member.Roles, role.ID) {
			bits |= role.Permissions
		}
	}

	if bits&administrator != 0 {
		return (1 << 62) - 1
	}

	if channel == nil {
		return bits
	}

	var allow, deny int64
	for _, overwrite := range channel.PermissionOverwrites {
		if overwrite.ID == guildID {
			bits = bits&^overwrite.Deny | overwrite.Allow
		} else if overwrite.Type == 0 && slices.Contains(member.Roles, overwrite.ID) {
			allow |= overwrite.Allow
			deny |= overwrite.Deny
		}
	}
	bits = bits&^deny | allow
	for _, overwrite := range channel.PermissionOverwrites {
		if overwrite.Type == 1 && overwrite.ID == member.User.ID {
			bits = bits&^overwrite.Deny | overwrite.Allow
		}
	}

	return bits
}

func (bot *Bot) require(ctx context.Context, snapshot *permissions, channel *discordgo.Channel, userID string, mask int64) error {
	who := snapshot.members[userID]
	if who == nil {
		var err error
		who, err = bot.member(ctx, snapshot.guild.ID, userID)
		if err != nil {
			return err
		}
		snapshot.members[userID] = who
	}

	granted := snapshot.effective(channel, who)
	if granted&mask != mask {
		return errors.New("Required Discord permissions are missing. Check guild roles and channel overwrites.")
	}

	return nil
}

func hasNamespace(channel *discordgo.Channel) bool {
	for _, line := range strings.Split(channel.Topic, "\n") {
		if strings.HasPrefix(line, "logbot:") {
			return true
		}
	}

	return false
}
