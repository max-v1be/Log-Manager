package assets

import (
	_ "embed"
	"encoding/base64"
)

//go:embed webhookAvatar.png
var avatar []byte
var WebhookAvatar = "data:image/png;base64," + base64.StdEncoding.EncodeToString(avatar)
