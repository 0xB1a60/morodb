package table

import _ "embed"

//go:embed blocks.sql
var Blocks string

//go:embed metadata.sql
var Metadata string

//go:embed write_timestamps.sql
var WriteTimestamps string

//go:embed kvs.sql
var KVs string

// Vectors is in an uploaded log only when the write has a vector
//
//go:embed vectors.sql
var Vectors string
