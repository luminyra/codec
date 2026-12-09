package yaml

import "github.com/luminyra/codec/internal/format"

// Codec reads and writes YAML configuration documents.
var Codec = format.New("application/yaml", Marshal, Unmarshal)
