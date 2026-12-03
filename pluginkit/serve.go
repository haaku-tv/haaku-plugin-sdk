package pluginkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/haaku-tv/haaku-plugin-contract/plugin/v1"
)

// The handshake both sides must agree on. A process that prints a handshake
// line without the cookie is not a plugin this host started; go-plugin refuses
// to speak to it.
const (
	MagicCookieKey   = "HAAKU_PLUGIN"
	MagicCookieValue = "haaku-metadata-plugin-v1"
	ProtocolVersion  = 1
)

// Service names on the wire. They are the plugin map keys, so a host asks for
// "metadata_provider" by name.
const (
	ServiceMetadataProvider = "metadata_provider"
	ServiceImageResolver    = "image_resolver"
	ServicePlugin           = "plugin"
)

// Handshake is the config both the host's ClientConfig and the plugin's
// ServeConfig must carry.
var Handshake = plugin.HandshakeConfig{
	ProtocolVersion:  ProtocolVersion,
	MagicCookieKey:   MagicCookieKey,
	MagicCookieValue: MagicCookieValue,
}

// Options is what a plugin's main() passes to Serve. Only the halves the
// manifest advertises need to be set.
type Options struct {
	// ManifestJSON is the embedded manifest. Serve prints it for
	// `plugin manifest` so packaging scripts never guess.
	ManifestJSON []byte
	// Metadata serves metadata_provider.v1. A plugin that only resolves images
	// leaves this nil.
	Metadata pluginv1.MetadataProviderServer
	// Images serves image_resolver.v1. Nil means Metadata's two resolve calls
	// are used when it implements them, else the capability is not served.
	Images pluginv1.ImageResolverServer
	// Lifecycle serves Plugin (Configure/CheckConfiguration/GetInfo). Nil
	// installs a Lifecycle that accepts every configuration, which is right
	// only for a plugin with no credential.
	Lifecycle pluginv1.PluginServer
}

// Serve is a plugin's entire main body. It answers `manifest` on the command
// line (no side effects: no spawn, no config, no network) and otherwise starts
// the go-plugin server.
func Serve(opts Options) {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		if _, err := os.Stdout.Write(opts.ManifestJSON); err != nil {
			fmt.Fprintln(os.Stderr, "manifest:", err)
			os.Exit(1)
		}
		return
	}

	plugins := make(map[string]plugin.Plugin, 3)
	if opts.Metadata != nil {
		plugins[ServiceMetadataProvider] = &metadataGRPC{impl: opts.Metadata}
	}
	if opts.Images == nil {
		if ir, ok := opts.Metadata.(pluginv1.ImageResolverServer); ok {
			opts.Images = ir
		}
	}
	if opts.Images != nil {
		plugins[ServiceImageResolver] = &imageResolverGRPC{impl: opts.Images}
	}
	lifecycle := opts.Lifecycle
	if lifecycle == nil {
		lifecycle = OpenLifecycle{}
	}
	plugins[ServicePlugin] = &lifecycleGRPC{impl: lifecycle}

	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: Handshake,
		Plugins:         plugins,
		GRPCServer:      plugin.DefaultGRPCServer,
	})
}

// ---------------------------------------------------------------------------
// go-plugin adapters
// ---------------------------------------------------------------------------

// Compile-time proof that each adapter is the interface go-plugin's server
// type-switches on to pick gRPC over net/rpc.
var (
	_ plugin.GRPCPlugin = (*metadataGRPC)(nil)
	_ plugin.GRPCPlugin = (*imageResolverGRPC)(nil)
	_ plugin.GRPCPlugin = (*lifecycleGRPC)(nil)
)

type metadataGRPC struct {
	plugin.NetRPCUnsupportedPlugin
	impl pluginv1.MetadataProviderServer
}

func (p *metadataGRPC) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	pluginv1.RegisterMetadataProviderServer(s, p.impl)
	return nil
}

func (p *metadataGRPC) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, conn *grpc.ClientConn) (any, error) {
	return pluginv1.NewMetadataProviderClient(conn), nil
}

type imageResolverGRPC struct {
	plugin.NetRPCUnsupportedPlugin
	impl pluginv1.ImageResolverServer
}

func (p *imageResolverGRPC) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	pluginv1.RegisterImageResolverServer(s, p.impl)
	return nil
}

func (p *imageResolverGRPC) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, conn *grpc.ClientConn) (any, error) {
	return pluginv1.NewImageResolverClient(conn), nil
}

type lifecycleGRPC struct {
	plugin.NetRPCUnsupportedPlugin
	impl pluginv1.PluginServer
}

func (p *lifecycleGRPC) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	pluginv1.RegisterPluginServer(s, p.impl)
	return nil
}

func (p *lifecycleGRPC) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, conn *grpc.ClientConn) (any, error) {
	return pluginv1.NewPluginClient(conn), nil
}

// ---------------------------------------------------------------------------
// lifecycle a plugin can embed
// ---------------------------------------------------------------------------

// Config is the plugin's in-memory configuration: what the host sent in
// Configure, keyed by the manifest's schema keys.
//
// It exists because the alternative — reading a credential from the process
// environment — is how a key ends up in a container spec, a log line and a bug
// report. The value lives here and nowhere else.
type Config struct {
	mu     sync.RWMutex
	values map[string]string
	set    bool
}

// Set installs the configuration. A nil value is stored as empty, so a caller
// can tell "configured with an empty key" from "never configured".
func (c *Config) Set(values map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values = make(map[string]string, len(values))
	for k, v := range values {
		c.values[k] = v
	}
	c.set = true
}

// Get returns one configured value.
func (c *Config) Get(key string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.values[key]
}

// Configured reports whether Configure has been called at all. A plugin must
// answer FailedPrecondition to every metadata call before that, because a
// half-configured plugin answering with an empty title is worse than an error
// the host can name.
func (c *Config) Configured() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.set
}

// ErrNotConfigured is what a plugin returns for a metadata call before
// Configure. The host turns it into "plugin not configured", never a 500.
var ErrNotConfigured = errors.New("plugin is not configured")

// OpenLifecycle is the lifecycle a credential-less plugin gets for free: it
// accepts any configuration and has nothing to check.
type OpenLifecycle struct {
	pluginv1.UnimplementedPluginServer
}

func (OpenLifecycle) Configure(context.Context, *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	return &pluginv1.ConfigureResponse{Ok: true}, nil
}

func (OpenLifecycle) CheckConfiguration(context.Context, *pluginv1.CheckConfigurationRequest) (*pluginv1.CheckConfigurationResponse, error) {
	return &pluginv1.CheckConfigurationResponse{Ok: true}, nil
}

func (OpenLifecycle) GetInfo(context.Context, *pluginv1.GetInfoRequest) (*pluginv1.GetInfoResponse, error) {
	return &pluginv1.GetInfoResponse{}, nil
}

// ConfigMap flattens a Configure request's Struct into the string map a plugin
// keeps. Numbers and bools are rendered, because a config schema is strings at
// the edge even when a field is a number.
func ConfigMap(s *structpb.Struct) map[string]string {
	out := make(map[string]string, len(s.GetFields()))
	for k, v := range s.GetFields() {
		switch got := v.GetKind().(type) {
		case *structpb.Value_StringValue:
			out[k] = got.StringValue
		case *structpb.Value_BoolValue:
			out[k] = fmt.Sprintf("%t", got.BoolValue)
		case *structpb.Value_NumberValue:
			out[k] = fmt.Sprintf("%v", got.NumberValue)
		case *structpb.Value_NullValue:
			out[k] = ""
		default:
			// A nested value is a config the plugin did not declare; JSON keeps
			// it legible instead of dropping it silently.
			b, err := json.Marshal(v.AsInterface())
			if err != nil {
				continue
			}
			out[k] = string(b)
		}
	}
	return out
}

// SortedKeys is the deterministic order of a config map's keys, for logs and
// error messages. Never log a value from it.
func SortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// StringMap renders a provider_ids map for a proto Struct. The host builds
// these on every call, so this is the one place the conversion lives.
func StringMap(ids map[string]string) (*structpb.Struct, error) {
	if ids == nil {
		return nil, nil
	}
	fields := make(map[string]*structpb.Value, len(ids))
	for k, v := range ids {
		fields[k] = structpb.NewStringValue(v)
	}
	return &structpb.Struct{Fields: fields}, nil
}

// StringMapFrom flattens a provider_ids Struct back into a string map.
func StringMapFrom(s *structpb.Struct) map[string]string {
	out := make(map[string]string, len(s.GetFields()))
	for k, v := range s.GetFields() {
		out[k] = v.GetStringValue()
	}
	return out
}
