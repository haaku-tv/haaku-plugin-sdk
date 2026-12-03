# haaku plugin contract

The wire contract between the haaku server and its metadata plugins: one
protobuf service set, and the small Go kit a plugin uses to serve it.

This module exists so a plugin is a **separate, buildable repository**. A plugin
author needs this module and nothing else — no access to the server, no copy of
its schema, no dependency on its internals.

```
plugin/v1/    metadata_provider.proto — MetadataProvider, ImageResolver, Plugin
pluginkit/    Manifest (manifest.json), ConfigField (global_config_schema),
              Config, Serve(), the go-plugin handshake
```

## Pin it

```go
require github.com/haaku-tv/haaku-plugin-contract v0.x.y
```

The server and every plugin pin the same version. A contract change is a
breaking change for plugins, so it is versioned on its own cadence rather than
following the server's releases.

## Regenerate

`buf` builds the protos; no local `protoc` install is needed beyond the two
plugins.

```bash
go install github.com/bufbuild/buf/cmd/buf@latest
go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
buf generate
```

`make generate` in this repository runs exactly that.

## Shape

`MetadataProvider` answers the questions a catalogue asks: `Search`,
`GetMetadata`, `GetPersonDetail`, `GetSeasons`, `GetEpisodes`, `GetImages`,
`GetList`, `GetWatchProviders`. `ImageResolver` turns a provider's own image
handle into a URL. `Plugin` is the lifecycle every host drives: `Configure`,
`CheckConfiguration`, `GetInfo`.

The host owns storage and identity; a plugin answers questions and holds no
state the host depends on.

## License

GPL-3.0. See LICENSE.
