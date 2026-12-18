package bot

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/bwmarrin/discordgo"
)

const (
	administrator        int64 = discordgo.PermissionAdministrator
	view                 int64 = 1 << 10
	history              int64 = 1 << 16
	pin                  int64 = 1 << 51
	commands             int64 = 1 << 31
	manage               int64 = 1<<4 | 1<<28 | 1<<29
	writes               int64 = 1 | 1<<6 | 1<<11 | 1<<12 | 1<<13 | 1<<17 | 1<<18 | 1<<34 | 1<<35 | 1<<36 | 1<<37 | 1<<38 | 1<<39 | 1<<46 | 1<<49 | 1<<50 | 1<<52
	restricted                 = manage | writes
	read                       = view | history | commands
	operate                    = manage | pin | view | history | 1<<11 | 1<<14
	manageRoles          int64 = 1 << 28
	botAllow                   = operate &^ manageRoles
	everyoneDeny               = (restricted | view | history | pin) &^ manageRoles
	provisionPermissions       = restricted | operate | read
)

var (
	drift       = errors.New("Channel configuration needs administrator repair.")
	denied      = errors.New("Only the current channel owner can do that.")
	stale       = errors.New("This control has expired. Reopen the panel.")
	idPattern   = regexp.MustCompile("^[1-9][0-9]{0,19}$")
	namePattern = regexp.MustCompile(`^[\p{L}\p{N}\p{M}_-]+$`)
)

func id(text string) bool {
	_, err := strconv.ParseUint(text, 10, 64)
	return err == nil && idPattern.MatchString(text)
}

func channelName(text string) (string, error) {
	text = strings.ToLower(strings.Join(strings.Fields(text), "-"))
	if !namePattern.MatchString(text) || len(utf16.Encode([]rune(text))) > 80 || strings.Contains(text, "discord") || strings.Contains(text, "clyde") {
		return "", errors.New("Use 1–80 letters, digits, hyphens or underscores. Discord and Clyde are reserved.")
	}

	return text, nil
}

// Grant pinning only to the bot and channel owner
func overwrites(guildID, botID, ownerID string) []*discordgo.PermissionOverwrite {
	return []*discordgo.PermissionOverwrite{
		{ID: guildID, Type: 0, Deny: everyoneDeny},
		{ID: botID, Type: 1, Allow: botAllow},
		{ID: ownerID, Type: 1, Allow: read | pin, Deny: restricted},
	}
}

func viewer(who string) *discordgo.PermissionOverwrite {
	return &discordgo.PermissionOverwrite{ID: who, Type: 1, Allow: read, Deny: restricted | pin}
}

type access struct {
	owner   string
	viewers []string
}

// Reject ambiguous ownership and role grants before revealing a credential or
// deleting a channel. A missing owner is handled by the departure check
func inspect(channel *discordgo.Channel, bot string) (access, error) {
	var accessList access
	seen := map[string]bool{}
	for _, overwrite := range channel.PermissionOverwrites {
		if overwrite == nil || !id(overwrite.ID) || seen[overwrite.ID] || overwrite.Allow&overwrite.Deny != 0 {
			return accessList, drift
		}
		seen[overwrite.ID] = true
		switch {
		case overwrite.ID == channel.GuildID:
			if overwrite.Type != 0 || overwrite.Deny&everyoneDeny != everyoneDeny {
				return accessList, drift
			}
		case overwrite.ID == bot:
			if overwrite.Type != 1 || overwrite.Allow&botAllow != botAllow || overwrite.Deny&manageRoles != 0 {
				return accessList, drift
			}
		case overwrite.Type == 1 && overwrite.Allow&pin != 0:
			if accessList.owner != "" || overwrite.Allow&(read|pin) != read|pin || overwrite.Deny&restricted != restricted {
				return accessList, drift
			}
			accessList.owner = overwrite.ID
		case overwrite.Type == 1 && overwrite.Allow&view != 0:
			if overwrite.Allow != read || overwrite.Deny != restricted|pin {
				return accessList, drift
			}
			accessList.viewers = append(accessList.viewers, overwrite.ID)
		default:
			if overwrite.Allow&(restricted|view|pin) != 0 {
				return accessList, drift
			}
		}
	}

	if !seen[channel.GuildID] || !seen[bot] {
		return accessList, drift
	}
	slices.Sort(accessList.viewers)
	return accessList, nil
}

const (
	prefix       = "logbot:2;"
	legacyPrefix = "logbot:v2;"
)

// Accept both spellings of the legacy version
func topicPrefix(line string) string {
	for _, candidate := range []string{prefix, legacyPrefix, "logbot:V2;"} {
		if strings.HasPrefix(line, candidate) {
			return candidate
		}
	}

	return ""
}

type marker struct{ kind, app, guild, channel, owner, panel, state, categories string }

func (metadata marker) line() string {
	return strings.Join([]string{metadata.kind, metadata.app, metadata.guild, metadata.channel, metadata.owner, metadata.panel, metadata.state, metadata.categories}, ";")
}

// Replace only the managed line
func topic(old, line string) (string, error) {
	var out []string
	count := 0
	for _, existingLine := range strings.Split(old, "\n") {
		if strings.HasPrefix(existingLine, "logbot:") {
			count++
			if topicPrefix(existingLine) == "" || count > 1 {
				return "", drift
			}
			continue
		}
		out = append(out, existingLine)
	}

	result := strings.TrimSuffix(strings.Join(out, "\n"), "\n")
	if line != "" {
		if result != "" {
			result += "\n"
		}
		result += line
	}

	if len(utf16.Encode([]rune(result))) > 1024 {
		return "", errors.New("The channel topic has insufficient space.")
	}

	return result, nil
}

// parseMarker validates a decrypted marker against the channel it was found on
func parseMarker(plain string, channel *discordgo.Channel, guildID, botID string) (marker, error) {
	var metadata marker
	if channel == nil || channel.Type != 0 || channel.GuildID != guildID || !id(guildID) || !id(channel.ID) {
		return metadata, drift
	}

	fields := strings.Split(plain, ";")
	if len(fields) != 8 {
		return metadata, drift
	}
	metadata = marker{fields[0], fields[1], fields[2], fields[3], fields[4], fields[5], fields[6], fields[7]}
	if metadata.app != botID || metadata.guild != guildID || metadata.channel != channel.ID {
		return metadata, drift
	}

	if metadata.state != "ready" && metadata.state != "creating" {
		return metadata, drift
	}

	if !id(metadata.panel) && !(metadata.state == "creating" && metadata.panel == "0") {
		return metadata, drift
	}

	switch metadata.kind {
	case "log":
		if !id(metadata.owner) || metadata.owner == botID || metadata.categories != "-" {
			return metadata, drift
		}
	case "main":
		if metadata.owner != "-" {
			return metadata, drift
		}

		for _, categoryID := range strings.Split(metadata.categories, ",") {
			if !id(categoryID) {
				return metadata, drift
			}
		}
	default:
		return metadata, drift
	}

	return metadata, nil
}

func signature(key []byte, fields ...string) string {
	mac := hmac.New(sha256.New, key)
	fmt.Fprint(mac, strings.Join(fields, "|"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:12])
}
