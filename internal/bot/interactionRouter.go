package bot

import (
	"context"
	"crypto/hmac"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

type ticket struct {
	action, panel, nonce string
	page                 int
}

// Bind each action to one user, channel and panel
func (bot *Bot) bind(interaction *discordgo.Interaction, actionName, panel string, page int) string {
	fields := strings.Join([]string{actionName, panel, strconv.Itoa(page), strconv.FormatInt(time.Now().Add(5*time.Minute).Unix(), 36), interaction.ID}, ".")
	return fields + "." + signature(bot.ticketKey, interaction.GuildID, interaction.ChannelID, interaction.Member.User.ID, fields)
}

func (bot *Bot) ticket(interaction *discordgo.Interaction, text string) (ticket, error) {
	var control ticket
	fields := strings.Split(text, ".")
	if len(text) > 96 || len(fields) != 6 || !id(fields[1]) || !id(fields[4]) {
		return control, stale
	}

	mac := signature(bot.ticketKey, interaction.GuildID, interaction.ChannelID, interaction.Member.User.ID, strings.Join(fields[:5], "."))
	exp, err := strconv.ParseInt(fields[3], 36, 64)
	page, pageErr := strconv.Atoi(fields[2])
	if err != nil || pageErr != nil || page < 0 || time.Now().Unix() > exp || !hmac.Equal([]byte(mac), []byte(fields[5])) {
		return control, stale
	}

	return ticket{fields[0], fields[1], fields[4], page}, nil
}

// Leave time for delivery before Discord's three-second deadline
func (bot *Bot) ack(ctx context.Context, interaction *discordgo.Interaction, responseType int, data object) error {
	ctx, cancel := context.WithTimeout(ctx, 2800*time.Millisecond)
	defer cancel()
	body := object{"type": responseType}
	if data != nil {
		body["data"] = data
	}

	return bot.call(ctx, "POST", "/interactions/"+interaction.ID+"/"+interaction.Token+"/callback", body, nil)
}

func (bot *Bot) interact(ctx context.Context, interaction *discordgo.Interaction) {
	started := time.Now()
	if interaction == nil || interaction.AppID != bot.id {
		return
	}

	immediate := func(text string) {
		payload := reply(text)
		payload["flags"] = 64
		if err := bot.ack(ctx, interaction, 4, payload); err != nil {
			slog.Warn("Interaction acknowledgement failed", "guild", interaction.GuildID, "reason", err)
		}
	}

	if !id(interaction.GuildID) || !id(interaction.ChannelID) || interaction.Member == nil || interaction.Member.User == nil || interaction.Member.User.Bot {
		immediate("Use this control in a server.")
		return
	}

	var actionName string
	var control ticket
	var values []string
	var name string
	var command discordgo.ApplicationCommandInteractionData
	bound := false
	switch input := interaction.Data.(type) {
	case discordgo.ApplicationCommandInteractionData:
		command = input
		actionName = input.Name
		// Server command overrides can expose /setup to a non-administrator
		if actionName == "setup" && interaction.Member.Permissions&administrator == 0 {
			immediate("You need Administrator permission to run /setup.")
			return
		}

		if actionName == "log" {
			if len(input.Options) != 1 || input.Options[0] == nil {
				immediate(stale.Error())
				return
			}
			actionName = input.Options[0].Name
			switch actionName {
			case "webhook":
				actionName = "show"
			case "members", "panel":
			default:
				immediate(stale.Error())
				return
			}
		} else if actionName != "setup" && actionName != "ping" {
			immediate(stale.Error())
			return
		}
	case discordgo.MessageComponentInteractionData:
		source := interaction.Message
		if !strings.HasPrefix(input.CustomID, componentPrefix) || source == nil || source.Author == nil ||
			source.Author.ID != bot.id || source.ChannelID != interaction.ChannelID || source.WebhookID != "" && source.Flags&64 == 0 {
			immediate(stale.Error())
			return
		}
		actionName = strings.TrimPrefix(input.CustomID, componentPrefix)
		if actionName == "create" {
			if interaction.Message.Flags&(1<<15) == 0 {
				immediate(stale.Error())
				return
			}

			err := bot.ack(ctx, interaction, 9, modal(bot.bind(interaction, "submit", interaction.Message.ID, 0)))
			if err != nil {
				slog.Warn("Modal acknowledgement failed", "guild", interaction.GuildID, "reason", err)
			}
			return
		}

		if strings.Contains(actionName, ".") {
			var err error
			control, err = bot.ticket(interaction, actionName)
			if err != nil || interaction.Message.Flags&64 == 0 {
				immediate(stale.Error())
				return
			}
			actionName = control.action
			bound = true
			values = input.Values
		} else {
			control.panel = interaction.Message.ID
		}
	case discordgo.ModalSubmitInteractionData:
		var err error
		control, err = bot.ticket(interaction, strings.TrimPrefix(input.CustomID, componentPrefix))
		if err != nil || control.action != "submit" {
			immediate(stale.Error())
			return
		}
		actionName = control.action
		name = nameFrom(input)
	default:
		return
	}

	responseType := 5
	data := object{"flags": 64}
	if bound {
		responseType = 6
		data = nil
	}

	if actionName == "submit" {
		responseType = 4
		data = reply("Creating channel…")
		data["flags"] = 64
	}

	if err := bot.ack(ctx, interaction, responseType, data); err != nil {
		slog.Warn("Interaction acknowledgement failed", "guild", interaction.GuildID, "reason", err)
		return
	}

	work := func() (object, error) {
		switch actionName {
		case "ping":
			return reply("Response time: " + time.Since(started).Round(time.Millisecond).String()), nil
		case "setup":
			target := interaction.ChannelID
			categoryID := ""
			for _, option := range command.Options {
				if option == nil {
					return nil, stale
				}

				input, ok := option.Value.(string)
				if !ok || !id(input) {
					return nil, stale
				}

				switch option.Name {
				case "channel":
					target = input
				case "category":
					categoryID = input
				default:
					return nil, stale
				}
			}

			return bot.setup(ctx, interaction.GuildID, interaction.Member.User.ID, target, categoryID)
		case "submit":
			if !bot.reserve("ticket:"+control.nonce, 305) {
				return nil, stale
			}

			return bot.create(ctx, interaction.GuildID, interaction.Member.User.ID, interaction.ChannelID, control.panel, name)
		}

		return bot.manageAction(ctx, interaction, actionName, control, bound, values)
	}

	var result object
	var err error
	select {
	case bot.slots <- struct{}{}:
		defer func() { <-bot.slots }()
		result, err = work()
	default:
		err = errors.New("The bot is busy. Try again shortly.")
	}

	if err != nil {
		slog.Warn("Interaction failed", "action", actionName, "guild", interaction.GuildID, "channel", interaction.ChannelID, "reason", err)
		result = reply(err.Error())
	}

	if err := bot.call(ctx, "PATCH", "/webhooks/"+bot.id+"/"+interaction.Token+"/messages/@original", result, nil); err != nil {
		slog.Warn("Private response edit failed", "guild", interaction.GuildID, "channel", interaction.ChannelID, "reason", err)
	}
}

// Recheck ownership under the channel lock
func (bot *Bot) manageAction(ctx context.Context, interaction *discordgo.Interaction, actionName string, control ticket, bound bool, values []string) (object, error) {
	unlock := bot.lock("channel:" + interaction.ChannelID)
	defer unlock()
	guildID, userID := interaction.GuildID, interaction.Member.User.ID
	channel, metadata, accessList, err := bot.owner(ctx, guildID, interaction.ChannelID, userID, actionName == "panel")
	if err != nil {
		if bound && actionName == "destroy" && unknown(err, 10003) {
			return reply("Channel is already deleted."), nil
		}

		return nil, err
	}

	if control.panel != "" && control.panel != metadata.panel {
		return nil, stale
	}

	bind := func(action string, pageIndex int) string {
		return bot.bind(interaction, action, metadata.panel, pageIndex)
	}

	switch actionName {
	case "show":
		hook, err := bot.hook(ctx, channel)
		if err != nil {
			return nil, err
		}

		return bot.credential(ctx, channel, hook)
	case "panel":
		_, err = bot.syncPanel(ctx, channel, metadata, accessList, true)
		return reply("Channel settings restored and pinned."), err
	case "members", "remove":
		return page(accessList, control.page, actionName == "remove", bind), nil
	case "add":
		return reply("Choose who can read this channel.", row(object{
			"type":       5,
			"custom_id":  componentPrefix + bind("grant", 0),
			"min_values": 1,
			"max_values": 25,
		})), nil
	case "regen", "delete":
		warning := "Regenerating disables the old webhook URL. Existing logs stay in this channel."
		label := "Regenerate webhook"
		action := "rotate"
		if actionName == "delete" {
			warning = "This permanently deletes the channel, its webhook and all messages. This action cannot be undone."
			label = "Delete channel"
			action = "destroy"
		}

		return reply(warning, row(button(label, bind(action, 0), 4), button("Cancel", bind("cancel", 0), 2))), nil
	}

	if !bound || !bot.reserve("ticket:"+control.nonce, 305) {
		return nil, stale
	}

	switch actionName {
	case "cancel":
		return reply("Cancelled."), nil
	case "destroy":
		err = bot.call(ctx, "DELETE", "/channels/"+channel.ID, nil, nil)
		if unknown(err, 10003) {
			err = nil
		}

		return reply("Channel deleted."), err
	case "rotate":
		hook, err := bot.hook(ctx, channel)
		if err != nil {
			return nil, err
		}

		if hook != nil {
			if err = bot.call(ctx, "DELETE", "/webhooks/"+hook.ID, nil, nil); err != nil && !unknown(err, 10015) {
				return nil, err
			}
		}
		hook, err = bot.newHook(ctx, channel)
		if err != nil {
			return reply("Replacement webhook was not confirmed. Check current state before retrying.", row(button("Regenerate webhook", bind("regen", 0), 2))), nil
		}

		return bot.credential(ctx, channel, hook)
	case "grant", "revoke":
		if len(values) == 0 || len(values) > 25 {
			return nil, stale
		}

		return bot.changeAccess(ctx, channel, metadata, accessList, actionName, values)
	default:
		return nil, stale
	}
}

// The channel lock spans the entire selection. Use the verified response to
// each write as the starting point for the next target, and stop on drift
func (bot *Bot) changeAccess(ctx context.Context, channel *discordgo.Channel, metadata marker, accessList access, action string, targets []string) (object, error) {
	var lines []string
	var snapshot *permissions
	guildID, channelID := channel.GuildID, channel.ID
	for _, target := range targets {
		if !id(target) || target == metadata.owner || target == bot.id {
			lines = append(lines, "Invalid viewer.")
			continue
		}

		label := "<@" + target + "> "
		grant := action == "grant"
		if grant && slices.ContainsFunc(channel.PermissionOverwrites, func(overwrite *discordgo.PermissionOverwrite) bool { return overwrite.ID == target }) {
			lines = append(lines, label+"An overwrite already exists.")
			continue
		}

		if !grant && !slices.Contains(accessList.viewers, target) {
			lines = append(lines, label+"Already removed.")
			continue
		}

		member, err := bot.member(ctx, guildID, target)
		if err != nil || member.User.Bot {
			lines = append(lines, label+"Could not verify this server member.")
			continue
		}

		path := "/channels/" + channelID + "/permissions/" + target
		if grant {
			err = bot.call(ctx, "PUT", path, viewer(target), nil)
		} else {
			err = bot.call(ctx, "DELETE", path, nil, nil)
		}

		if err != nil {
			lines = append(lines, label+"Change failed. Check access before retrying.")
			break
		}

		var current marker
		channel, current, accessList, err = bot.logs(ctx, guildID, channelID)
		if err != nil || current != metadata || accessList.owner != metadata.owner || slices.Contains(accessList.viewers, target) != grant {
			lines = append(lines, label+"Could not verify access. Check channel settings.")
			break
		}

		if grant {
			lines = append(lines, label+"Added.")
			continue
		}

		if snapshot == nil {
			snapshot, err = bot.permissions(ctx, guildID)
		}

		switch {
		case err != nil:
			lines = append(lines, label+"Removed. Effective access unverified.")
		case snapshot.effective(channel, member)&view != 0:
			lines = append(lines, label+"Removed. Server permissions still allow access.")
		default:
			lines = append(lines, label+"Removed.")
		}
	}

	if len(lines) < len(targets) {
		lines = append(lines, "Remaining changes skipped.")
	}

	return reply(strings.Join(lines, "\n")), nil
}
