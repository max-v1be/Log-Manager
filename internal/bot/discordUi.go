package bot

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
)

const (
	componentPrefix = "lm1:"
	webhookWarning  = "Anyone with it can post here."
)

var mentions = object{"parse": []string{}}

func row(parts ...object) object {
	return object{
		"type":       1,
		"components": parts,
	}
}

func button(label, action string, style int) object {
	return object{
		"type":      2,
		"label":     label,
		"custom_id": componentPrefix + action,
		"style":     style,
	}
}

func iconButton(icon, label, action string, style int) object {
	control := button(label, action, style)
	control["emoji"] = object{"name": icon}
	return control
}

func textBlock(text string) object {
	return object{
		"type":    10,
		"content": text,
	}
}

func divider() object {
	return object{"type": 14}
}

func panelMessage(parts ...object) object {
	return object{
		"flags":            1 << 15,
		"allowed_mentions": mentions,
		"components": []object{{
			"type":         17,
			"accent_color": 0xe0474c,
			"components":   parts,
		}},
	}
}

// Keep credentials and the live viewer list out of shared panels
func panel(metadata marker, permissions access) object {
	if metadata.kind == "main" {
		return panelMessage(
			textBlock("## 📋 Log channels\nCreate a channel to receive logs from your app."),
			divider(),
			row(iconButton("➕", "Create channel", "create", 3)),
		)
	}

	return panelMessage(
		textBlock(fmt.Sprintf("## ⚙️ Channel settings\n**Owner** <@%s>", permissions.owner)),
		divider(),

		textBlock("### 🔗 Webhook\n"+webhookWarning),
		row(
			button("Show webhook", "show", 1),
			button("Regenerate webhook", "regen", 2),
		),
		divider(),

		textBlock("### 👥 Viewers\nViewers can read logs but can't post messages."),
		row(
			button("Add", "add", 3),
			button("Remove", "remove", 2),
			button("View list", "members", 2),
		),
		divider(),

		row(iconButton("🗑", "Delete channel", "delete", 4)),
	)
}

func reply(text string, rows ...object) object {
	if rows == nil {
		rows = []object{}
	}

	return object{
		"content":          text,
		"components":       rows,
		"allowed_mentions": mentions,
	}
}

func modal(custom string) object {
	input := object{
		"type":        4,
		"style":       1,
		"custom_id":   "name",
		"placeholder": "my-project-logs",
		"required":    true,
		"min_length":  1,
		"max_length":  80,
	}
	label := object{
		"type":      18,
		"label":     "Channel name",
		"component": input,
	}
	return object{
		"title":      "Create log channel",
		"custom_id":  componentPrefix + custom,
		"components": []object{label},
	}
}

// DiscordGo 0.29 decodes the interaction envelope but cannot decode Label (18)
// Recover just the name field from the raw event and keep the same ticket checks
// for both modern labels and older action rows
func gatewayInteraction(event *discordgo.Event) *discordgo.Interaction {
	update, ok := event.Struct.(*discordgo.InteractionCreate)
	if !ok || update.Interaction == nil {
		return nil
	}

	if update.Type != discordgo.InteractionModalSubmit || update.Data != nil {
		return update.Interaction
	}

	var submission struct {
		Data struct {
			CustomID   string `json:"custom_id"`
			Components []struct {
				Type      int
				Component struct {
					Type     int
					CustomID string `json:"custom_id"`
					Value    string
				}
			}
		}
	}

	if json.Unmarshal(event.RawData, &submission) != nil || len(submission.Data.Components) != 1 {
		return nil
	}

	label := submission.Data.Components[0]
	if label.Type != 18 || label.Component.Type != 4 || label.Component.CustomID != "name" {
		return nil
	}

	input := &discordgo.TextInput{CustomID: "name", Value: label.Component.Value}
	interaction := *update.Interaction
	interaction.Data = discordgo.ModalSubmitInteractionData{
		CustomID: submission.Data.CustomID,
		Components: []discordgo.MessageComponent{
			&discordgo.ActionsRow{Components: []discordgo.MessageComponent{input}},
		},
	}

	return &interaction
}

func nameFrom(data discordgo.ModalSubmitInteractionData) string {
	if len(data.Components) == 1 {
		if inputRow, ok := data.Components[0].(*discordgo.ActionsRow); ok && len(inputRow.Components) == 1 {
			if input, ok := inputRow.Components[0].(*discordgo.TextInput); ok && input.CustomID == "name" {
				return input.Value
			}
		}
	}

	return ""
}

// Discord allows up to 25 options per select menu
func page(accessList access, pageIndex int, remove bool, bind func(string, int) string) object {
	if len(accessList.viewers) == 0 {
		return reply("No viewers yet.")
	}

	endPage := (len(accessList.viewers) - 1) / 25
	pageIndex = max(0, min(pageIndex, endPage))
	ids := accessList.viewers[pageIndex*25 : min(len(accessList.viewers), (pageIndex+1)*25)]
	action := "members"
	var rows []object
	var lines []string
	if remove {
		action = "remove"
		var options []object
		for _, userID := range ids {
			options = append(options, object{
				"label": "ID " + userID,
				"value": userID,
			})
		}
		rows = append(rows, row(object{
			"type":        3,
			"custom_id":   componentPrefix + bind("revoke", pageIndex),
			"placeholder": "Select viewers to remove",
			"options":     options,
			"min_values":  1,
			"max_values":  len(options),
		}))
	} else {
		for _, userID := range ids {
			lines = append(lines, "<@"+userID+">  `"+userID+"`")
		}
	}

	var nav []object
	if pageIndex > 0 {
		nav = append(nav, button("Previous", bind(action, pageIndex-1), 2))
	}

	if pageIndex < endPage {
		nav = append(nav, button("Next", bind(action, pageIndex+1), 2))
	}

	if len(nav) > 0 {
		rows = append(rows, row(nav...))
	}

	title := fmt.Sprintf("**Viewers (%d)**", len(accessList.viewers))
	if endPage > 0 {
		title += fmt.Sprintf("> Page %d of %d", pageIndex+1, endPage+1)
	}

	return reply(strings.Join(append([]string{title}, lines...), "\n"), rows...)
}

// Register all commands for server use only
func commandSet() []object {
	guildOnly := []int{0}
	subcommand := func(name, description string) object {
		return object{
			"type":        1,
			"name":        name,
			"description": description,
		}
	}

	return []object{
		{
			"name":                       "setup",
			"description":                "Set up log channels",
			"contexts":                   guildOnly,
			"integration_types":          guildOnly,
			"default_member_permissions": strconv.FormatInt(administrator, 10),
			"options": []object{
				{
					"type":          7,
					"name":          "channel",
					"description":   "Channel for the creation panel",
					"channel_types": []int{0},
				},
				{
					"type":          7,
					"name":          "category",
					"description":   "Category for new log channels",
					"channel_types": []int{4},
				},
			},
		},
		{
			"name":              "log",
			"description":       "Manage your log channel",
			"contexts":          guildOnly,
			"integration_types": guildOnly,
			"options": []object{
				subcommand("panel", "Restore and pin the channel settings"),
				subcommand("webhook", "Show the webhook URL privately"),
				subcommand("members", "List viewers"),
			},
		},
		{
			"name":              "ping",
			"description":       "Check response time",
			"contexts":          guildOnly,
			"integration_types": guildOnly,
		},
	}
}
