// Package pluginkit is the plugin side of haaku's metadata-plugin contract: the
// manifest a plugin ships, the config schema the host renders, the handshake
// both sides must agree on, and the go-plugin server that serves
// contracts/plugin/v1.
//
// A plugin's whole main() is a manifest embed plus one Serve call:
//
//	//go:embed manifest.json
//	var manifestJSON []byte
//
//	func main() { pluginkit.Serve(pluginkit.Options{
//	    ManifestJSON: manifestJSON,
//	    Metadata:     &provider.Server{},
//	}) }
//
// The host spawns that binary, reads the same manifest from disk, calls
// Configure with the owner's configuration, and then asks it questions.
package pluginkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Capability types. A plugin advertises the ones it serves; the host routes a
// read to the highest-priority plugin in its chain that advertises it.
const (
	CapabilityMetadataProvider = "metadata_provider.v1"
	CapabilityImageResolver    = "image_resolver.v1"
)

// Manifest is the plugin's description of itself: manifest.json, shipped in the
// plugin dir (and embedded in the binary, so `plugin manifest` can print it
// without a side effect).
//
// The field names are the ones a silo plugin already uses, so a port keeps its
// manifest nearly verbatim — the differences are that haaku requires a config
// schema for anything that needs a credential, and reads the binary name from
// the package rather than a per-platform table.
type Manifest struct {
	PluginID     string       `json:"plugin_id"`
	Version      string       `json:"version"`
	Provider     string       `json:"provider"`
	APIVersion   string       `json:"haaku_api_version"`
	Presentation Presentation `json:"presentation"`
	Capabilities []Capability `json:"capabilities"`
	// GlobalConfigSchema is what the host renders at configure time and what the
	// plugin receives in Configure. A metadata plugin that talks to a paid API
	// MUST declare its key here: the key belongs to the deployment, not to the
	// source tree.
	GlobalConfigSchema []ConfigField `json:"global_config_schema"`
	// ConfigurationCheck promises that CheckConfiguration does something real
	// (a provider round trip with the supplied key). The host calls it at
	// configure time and refuses to route reads to a plugin that fails it.
	ConfigurationCheck bool `json:"configuration_check"`
	// Binary is the file name inside the plugin dir. Empty means "the plugin
	// dir's only executable", which is how the host normally finds it.
	Binary string `json:"binary,omitempty"`
}

// Presentation is the human-facing half of the manifest.
type Presentation struct {
	DisplayName   string `json:"display_name"`
	Summary       string `json:"summary"`
	DescriptionMD string `json:"description_markdown,omitempty"`
	SetupMD       string `json:"setup_markdown,omitempty"`
	HomepageURL   string `json:"homepage_url,omitempty"`
	SourceURL     string `json:"source_url,omitempty"`
	LicenseSPDX   string `json:"license_spdx,omitempty"`
	PublisherName string `json:"publisher_name,omitempty"`
}

// Capability is one thing a plugin can answer. Type is the contract service,
// ID is the provider slug it speaks for ("tmdb"), and Priority orders a chain
// when more than one plugin advertises the same capability for the same item
// type. Lower wins, mirroring how every metadata stack orders its providers.
type Capability struct {
	Type        string         `json:"type"`
	ID          string         `json:"id"`
	Provider    string         `json:"provider,omitempty"`
	DisplayName string         `json:"display_name"`
	Description string         `json:"description,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	Priority    int            `json:"priority,omitempty"`
}

// ConfigField is one entry of global_config_schema. Type is "string", "secret"
// or "bool"; the host never renders a "secret" value back to the browser.
type ConfigField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Type        string `json:"type,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	Default     string `json:"default,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// ParseManifest decodes and validates a manifest. Validation is deliberately
// strict: a plugin the host cannot route to should fail at install time, with a
// reason, rather than as an empty page later.
func ParseManifest(b []byte) (*Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate is the routing contract: an id, a provider slug, at least one known
// capability, and a config schema whose keys are usable.
func (m *Manifest) Validate() error {
	if !idPattern.MatchString(m.PluginID) {
		return fmt.Errorf("manifest: plugin_id %q is not a lowercase slug", m.PluginID)
	}
	if m.Provider == "" {
		return fmt.Errorf("manifest: plugin %s names no provider", m.PluginID)
	}
	if len(m.Capabilities) == 0 {
		return fmt.Errorf("manifest: plugin %s advertises no capability", m.PluginID)
	}
	known := 0
	for _, c := range m.Capabilities {
		if c.Type != CapabilityMetadataProvider && c.Type != CapabilityImageResolver {
			continue
		}
		known++
	}
	if known == 0 {
		return fmt.Errorf("manifest: plugin %s advertises no capability this host understands", m.PluginID)
	}
	seen := make(map[string]bool, len(m.GlobalConfigSchema))
	for _, f := range m.GlobalConfigSchema {
		if f.Key == "" || !idPattern.MatchString(f.Key) {
			return fmt.Errorf("manifest: plugin %s has a config key %q that is not a lowercase slug", m.PluginID, f.Key)
		}
		if seen[f.Key] {
			return fmt.Errorf("manifest: plugin %s declares config key %s twice", m.PluginID, f.Key)
		}
		seen[f.Key] = true
	}
	return nil
}

// RequiredConfigKeys is the set of keys Configure must receive. The host
// enforces the same list before it spawns the plugin, so a missing key is a
// configuration error with a name, not a plugin whose every call fails.
func (m *Manifest) RequiredConfigKeys() []string {
	out := make([]string, 0, len(m.GlobalConfigSchema))
	for _, f := range m.GlobalConfigSchema {
		if f.Required {
			out = append(out, f.Key)
		}
	}
	sort.Strings(out)
	return out
}

// Supports reports whether the manifest advertises a capability type for this
// provider.
func (m *Manifest) Supports(capabilityType string) bool {
	for _, c := range m.Capabilities {
		if c.Type == capabilityType {
			return true
		}
	}
	return false
}

// LoadManifest reads <dir>/manifest.json.
func LoadManifest(dir string) (*Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("read manifest in %s: %w", dir, err)
	}
	return ParseManifest(b)
}
