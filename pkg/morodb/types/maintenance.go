package types

type CompactionConfig struct {
	MinSize   int64
	BlockSize int64
}

type CompactionResult struct {
	Skipped bool

	LogCount   uint64
	BlockCount uint64
}

type GarbageCollectionResult struct {
	Skipped bool

	LogCount   uint64
	BlockCount uint64
}

type LockerSanitizationResult struct {
	Skipped bool

	Maintenance     bool
	Watchers        uint64
	SnapshotFreezes uint64
}
