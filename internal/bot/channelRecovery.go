package bot

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/bwmarrin/discordgo"
)

type event struct{ guild, user, channel string }

// Recover missed events with one sweep after the bounded queue overflows
func (bot *Bot) sweep(ctx context.Context) {
	after := "0"
	for ctx.Err() == nil {
		var guilds []struct {
			ID          string
			Unavailable bool
		}

		if err := bot.call(ctx, "GET", "/users/@me/guilds?limit=200&after="+after, nil, &guilds); err != nil {
			slog.Warn("Recovery guild listing failed")
			return
		}

		for _, server := range guilds {
			if !id(server.ID) {
				return
			}

			if !server.Unavailable {
				bot.reconcile(ctx, event{guild: server.ID})
			}
		}

		if len(guilds) < 200 || guilds[len(guilds)-1].ID == after {
			return
		}
		after = guilds[len(guilds)-1].ID
	}
}

// Limit departure checks to affected channels
func (bot *Bot) reconcile(ctx context.Context, job event) {
	if job.channel != "" {
		if err := bot.reconcileLog(ctx, job.guild, job.channel, ""); err != nil && !unknown(err, 10003) {
			slog.Warn("Changed channel needs attention", "guild", job.guild, "channel", job.channel, "reason", err)
		}
		return
	}

	list, err := bot.channels(ctx, job.guild)
	if err != nil {
		slog.Warn("Guild scan unavailable", "guild", job.guild)
		return
	}

	for _, channelInfo := range list {
		if ctx.Err() != nil {
			return
		}

		if channelInfo == nil || !hasNamespace(channelInfo) || channelInfo.GuildID != job.guild {
			continue
		}

		metadata, err := bot.metadata(channelInfo, job.guild)
		if err != nil {
			slog.Warn("Unverified channel metadata", "guild", job.guild, "channel", channelInfo.ID)
			continue
		}

		if metadata.kind == "main" {
			if job.user != "" {
				continue
			}
			func() {
				unlock := bot.lock("guild:" + job.guild)
				defer unlock()
				current, err := bot.channel(ctx, job.guild, channelInfo.ID)
				if err == nil {
					metadata, err = bot.metadata(current, job.guild)
				}

				if err == nil && metadata.kind == "main" {
					_, err = bot.syncPanel(ctx, current, metadata, access{}, false)
				}

				if err != nil {
					slog.Warn("Main panel needs attention", "channel", channelInfo.ID)
				}
			}()
			continue
		}

		if job.user != "" && metadata.owner != job.user && !slices.ContainsFunc(channelInfo.PermissionOverwrites, func(overwrite *discordgo.PermissionOverwrite) bool {
			return overwrite != nil && overwrite.ID == job.user
		}) {
			continue
		}
		err = bot.reconcileLog(ctx, job.guild, channelInfo.ID, job.user)
		if err != nil {
			slog.Warn("Channel reconciliation incomplete", "guild", job.guild, "channel", channelInfo.ID, "reason", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(120 * time.Millisecond):
		}
	}
}

// Confirm membership before removing access or deleting a channel
func (bot *Bot) reconcileLog(ctx context.Context, guildID, channelID, departed string) error {
	unlock := bot.lock("channel:" + channelID)
	defer unlock()
	channel, metadata, accessList, err := bot.logs(ctx, guildID, channelID)
	if err != nil {
		if channel != nil && err == drift {
			bot.warnPrivacy(ctx, channel, guildID)
		}

		return err
	}

	current, err := bot.readPanel(ctx, metadata)
	if err != nil {
		return err
	}

	if departed == "" || departed == metadata.owner {
		member, err := bot.member(ctx, guildID, metadata.owner)
		if err != nil {
			if !unknown(err, 10007) {
				return err
			}

			if accessList.owner == "" {
				for _, overwrite := range channel.PermissionOverwrites {
					if overwrite.ID == metadata.owner {
						return drift
					}
				}
			}

			return bot.call(ctx, "DELETE", "/channels/"+channelID, nil, nil)
		}

		if member.User.Bot || accessList.owner != metadata.owner {
			bot.warnPrivacy(ctx, channel, guildID)
			return drift
		}
	}

	if accessList.owner != metadata.owner {
		return drift
	}

	changed := false
	for _, userID := range accessList.viewers {
		if departed != "" && departed != userID {
			continue
		}
		_, err = bot.member(ctx, guildID, userID)
		if unknown(err, 10007) {
			if err = bot.call(ctx, "DELETE", "/channels/"+channelID+"/permissions/"+userID, nil, nil); err != nil {
				return err
			}
			changed = true
		} else if err != nil {
			return err
		}
	}

	if departed != "" && metadata.state == "ready" {
		return nil
	}

	if changed {
		channel, metadata, accessList, err = bot.logs(ctx, guildID, channelID)
		if err != nil || accessList.owner != metadata.owner {
			return drift
		}
	}

	if metadata.state == "creating" {
		hook, err := bot.hook(ctx, channel)
		if err != nil {
			return err
		}

		if hook == nil {
			if _, err = bot.newHook(ctx, channel); err != nil {
				return err
			}
		}
	}
	_, err = bot.publishPanel(ctx, channel, metadata, accessList, current, metadata.state == "creating")
	return err
}

// Disable controls until an administrator repairs access
func (bot *Bot) warnPrivacy(ctx context.Context, channel *discordgo.Channel, guildID string) {
	metadata, err := bot.metadata(channel, guildID)
	if err != nil || metadata.kind != "log" || metadata.panel == "0" || bot.proof(ctx, metadata) != nil {
		return
	}

	control := button("Show webhook", "show", 2)
	control["disabled"] = true
	body := panelMessage(
		textBlock("## ⚙️ Channel settings\n⚠️ Controls are disabled. Ask an administrator to review channel access."),
		divider(),
		row(control),
	)
	if err = bot.call(ctx, "PATCH", "/channels/"+channel.ID+"/messages/"+metadata.panel, body, nil); err != nil {
		slog.Warn("Could not update privacy warning", "channel", channel.ID)
	}
}
