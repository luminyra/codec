package yaml

import "github.com/luminyra/codec"

// Codec reads and writes YAML configuration documents.
var Codec = codec.New("application/yaml", Marshal, Unmarshal)
