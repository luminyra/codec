package toml

import "github.com/luminyra/codec"

// Codec reads and writes TOML configuration documents.
var Codec = codec.New("application/toml", Marshal, Unmarshal)
