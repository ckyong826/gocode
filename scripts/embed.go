// Package scripts embeds the same installer scripts used for initial installs.
package scripts

import _ "embed"

//go:embed install.sh
var LinuxInstaller string

//go:embed install.ps1
var WindowsInstaller string
