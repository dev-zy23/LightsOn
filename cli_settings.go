package lightson

import _ "embed"

//go:embed config/settings.json
var SettingsJSON []byte

//go:embed cli/version.json
var CLIVersionJSON []byte
