// Package dman holds the d-man component identity: the embedded operating doc
// and the mechanical facts it renders with. internal/cli reads from here, so
// the doc, the config-resolution order, and the error hints cannot drift from
// the defaults the code actually uses (docs/adr/0009).
package dman

import "github.com/mad01/thismoon/kit/agentdoc"

// Component is the name d-man registers under in the shared config directory
// (kit/confdir); Facts reports the same name.
const Component = "d-man"

// DefaultRoutesPath is the per-user routes file when --config and DMAN_CONFIG
// are unset, and what the operating doc names. Setting XDG_CONFIG_HOME moves
// the directory; the CLI resolves it through kit/confdir. The leading ~ is
// expanded at runtime, never at build time.
const DefaultRoutesPath = "~/.config/d-man/routes.toml"

// SystemRoutesPath is the routes file a bare `d-man serve` falls back to as
// root, where the per-user default finds no routes (docs/adr/0011).
const SystemRoutesPath = "/etc/d-man/routes.toml"

// SettingsFile is the name of the UI settings file serve keeps beside the
// routes file unless --settings-file moves it (docs/adr/0011).
const SettingsFile = "ui-settings.json"

// Facts returns the mechanical facts rendered into OperatingDoc and error
// hints. BaseURL stays empty: d-man is the proxy under every .this host and
// has no address of its own.
func Facts() agentdoc.Facts {
	return agentdoc.Facts{
		Name:      Component,
		Bin:       Component,
		Purpose:   "local domain front door routing *.this hostnames to localhost services",
		StorePath: DefaultRoutesPath,
		HasDoctor: true,
	}
}
