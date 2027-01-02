package changelog

import (
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/0xB1a60/morodb/internal/changelog/storage"
	"github.com/0xB1a60/morodb/internal/primitive"
)

const (
	// object
	checksumObjectField       = "checksum"
	compactionTypeObjectField = "compaction_type"
	contentSizeObjectField    = "content_size"
	hasVectorsObjectField     = "has_vectors"

	// database
	versionField = "version"

	// shared
	lowVersionField    = "low_version"
	blockVersionField  = "block_version"
	expiredBeforeField = "expired_before"

	currentSettingsCompressionField = "current_compression"
	currentSettingsBlockIndexField  = "current_block_index"

	nextSettingsCompressionField = "next_compression"
	nextSettingsBlockIndexField  = "next_block_index"
)

// Object fields are translated into header pairs, and header size is not unlimited (2KB)
// Keep the names short to leave room for future expansion
// The tests verify that there are no collisions between the shortened names
var (
	longToShortObjectFields = map[string]string{
		checksumObjectField:       shorten(checksumObjectField),
		compactionTypeObjectField: shorten(compactionTypeObjectField),
		contentSizeObjectField:    shorten(contentSizeObjectField),
		hasVectorsObjectField:     shorten(hasVectorsObjectField),

		versionField: shorten(versionField),

		lowVersionField:    shorten(lowVersionField),
		blockVersionField:  shorten(blockVersionField),
		expiredBeforeField: shorten(expiredBeforeField),

		currentSettingsCompressionField: shorten(currentSettingsCompressionField),
		currentSettingsBlockIndexField:  shorten(currentSettingsBlockIndexField),

		nextSettingsCompressionField: shorten(nextSettingsCompressionField),
		nextSettingsBlockIndexField:  shorten(nextSettingsBlockIndexField),
	}

	shortToLongObjectFields = lo.Invert(longToShortObjectFields)
)

type CompactionType = string

const (
	BlockCompactionType CompactionType = "block"
)

func parseCompactionType(value string) CompactionType {
	if value == BlockCompactionType {
		return BlockCompactionType
	}
	log.Panicf("BUG: unknown compact type: %s", value)
	return "" // not reachable, here to satisfy the compiler
}

var (
	forbiddenObjectFields = []string{
		versionField,
	}

	forbiddenDatabaseFields = []string{
		checksumObjectField,
		compactionTypeObjectField,
		contentSizeObjectField,
		hasVectorsObjectField,
	}
)

type DatabaseSettings struct {
	Compression bool
	BlockIndex  bool
}

type StorageMetadata struct {
	Version uint64

	BlockVersion uint64
	Blocks       []storage.BlockFile

	LowVersion    uint64
	ExpiredBefore *time.Time

	Settings DatabaseSettings

	NextSettingsCompression *bool
	NextSettingsBlockIndex  *bool
}

func (sm *StorageMetadata) ApplyChange(mc MetadataChange) {
	if mc.Version != nil {
		sm.Version = *mc.Version
	}

	if mc.LowVersion != nil {
		sm.LowVersion = *mc.LowVersion
	}

	if mc.BlockVersion != nil {
		sm.BlockVersion = *mc.BlockVersion
	}

	if mc.ExpiredBefore != nil {
		sm.ExpiredBefore = mc.ExpiredBefore
	}

	if mc.SettingsBlockIndex != nil {
		sm.Settings.BlockIndex = *mc.SettingsBlockIndex
	}

	if mc.SettingsCompression != nil {
		sm.Settings.Compression = *mc.SettingsCompression
	}

	if mc.NextSettingsCompression != nil {
		sm.NextSettingsCompression = mc.NextSettingsCompression.Value
	}

	if mc.NextSettingsBlockIndex != nil {
		sm.NextSettingsBlockIndex = mc.NextSettingsBlockIndex.Value
	}
}

type BoolChange struct {
	// When Value is nil, set the changed value to nil
	Value *bool
}

func (b BoolChange) Format() string {
	if b.Value == nil {
		return "-1"
	}
	return primitive.FormatBool(*b.Value)
}

func parseBoolChange(value string) BoolChange {
	if value == "-1" {
		return BoolChange{}
	}
	return BoolChange{
		Value: new(primitive.MustBool(value)),
	}
}

type MetadataChange struct {
	// object only
	Checksum       *string
	CompactionType *CompactionType
	ContentSize    *uint64
	// HasVectors is set only when the log has a table of vectors
	HasVectors *bool

	// database only
	Version *uint64

	// shared
	LowVersion   *uint64
	BlockVersion *uint64

	ExpiredBefore *time.Time

	SettingsCompression *bool
	SettingsBlockIndex  *bool

	NextSettingsCompression *BoolChange
	NextSettingsBlockIndex  *BoolChange
}

func (mc MetadataChange) ToObject() map[string]string {
	if mc.Checksum == nil {
		log.Panic("BUG: Checksum must be set for object")
	}

	if mc.Version != nil {
		log.Panic("BUG: Version must not be set for object")
	}

	base := mc.sharedFields()
	base[checksumObjectField] = *mc.Checksum

	if mc.CompactionType != nil {
		base[compactionTypeObjectField] = *mc.CompactionType
	}

	if mc.ContentSize != nil {
		base[contentSizeObjectField] = strconv.FormatUint(*mc.ContentSize, 10)
	}

	if mc.HasVectors != nil {
		base[hasVectorsObjectField] = primitive.FormatBool(*mc.HasVectors)
	}

	mapping := make(map[string]string, len(base))
	for k, v := range base {

		newName, ok := longToShortObjectFields[k]
		if !ok {
			log.Panicf("BUG: invalid metadata change: unknown field %q", k)
		}
		mapping[newName] = v
	}
	return mapping
}

func (mc MetadataChange) ToDatabase() map[string]string {
	if mc.Checksum != nil {
		log.Panic("BUG: Checksum must not be set for database")
	}

	if mc.Version == nil {
		log.Panic("BUG: Version must be set for database")
	}

	base := mc.sharedFields()
	base[versionField] = strconv.FormatUint(*mc.Version, 10)

	return base
}

func (mc MetadataChange) sharedFields() map[string]string {
	base := make(map[string]string, 4)

	if mc.LowVersion != nil {
		base[lowVersionField] = strconv.FormatUint(*mc.LowVersion, 10)
	}

	if mc.BlockVersion != nil {
		base[blockVersionField] = strconv.FormatUint(*mc.BlockVersion, 10)
	}

	if mc.ExpiredBefore != nil {
		// server times come from the Date header, whole seconds
		base[expiredBeforeField] = strconv.FormatInt(mc.ExpiredBefore.Unix(), 10)
	}

	if mc.SettingsCompression != nil {
		base[currentSettingsCompressionField] = primitive.FormatBool(*mc.SettingsCompression)
	}

	if mc.SettingsBlockIndex != nil {
		base[currentSettingsBlockIndexField] = primitive.FormatBool(*mc.SettingsBlockIndex)
	}

	if mc.NextSettingsCompression != nil {
		base[nextSettingsCompressionField] = mc.NextSettingsCompression.Format()
	}

	if mc.NextSettingsBlockIndex != nil {
		base[nextSettingsBlockIndexField] = mc.NextSettingsBlockIndex.Format()
	}

	return base
}

// ParseObjectMetadata parses the metadata of a log object, stored under the short field names
func ParseObjectMetadata(values map[string]string) MetadataChange {
	fields := make(map[string]string, len(values))
	for k, v := range values {
		newName, ok := shortToLongObjectFields[k]
		if !ok {
			// ignore content-type and such
			continue
		}
		fields[newName] = v
	}

	for _, field := range forbiddenObjectFields {
		if _, ok := fields[field]; ok {
			log.Panicf("BUG: '%s' must not be set for object", field)
		}
	}

	val, ok := fields[checksumObjectField]
	if !ok {
		log.Panic("BUG: Checksum must be set for object")
	}

	mc := parseSharedFields(fields)
	mc.Checksum = new(val)

	if val, ok = fields[compactionTypeObjectField]; ok {
		mc.CompactionType = new(parseCompactionType(val))
	}

	if val, ok = fields[contentSizeObjectField]; ok {
		mc.ContentSize = new(primitive.MustUint64(val))
	}

	if val, ok = fields[hasVectorsObjectField]; ok {
		mc.HasVectors = new(primitive.MustBool(val))
	}
	return mc
}

// ParseDatabaseMetadata parses the metadata stored in the metadata table of a log
func ParseDatabaseMetadata(values map[string]string) MetadataChange {
	for _, field := range forbiddenDatabaseFields {
		if _, ok := values[field]; ok {
			log.Panicf("BUG: '%s' must not be set for database", field)
		}
	}

	val, ok := values[versionField]
	if !ok {
		log.Panic("BUG: Version must be set for database")
	}

	mc := parseSharedFields(values)
	mc.Version = new(primitive.MustUint64(val))
	return mc
}

func parseSharedFields(fields map[string]string) MetadataChange {
	var mc MetadataChange

	if val, ok := fields[lowVersionField]; ok {
		mc.LowVersion = new(primitive.MustUint64(val))
	}

	if val, ok := fields[blockVersionField]; ok {
		mc.BlockVersion = new(primitive.MustUint64(val))
	}

	if val, ok := fields[expiredBeforeField]; ok {
		unix, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			log.Panicf("BUG: invalid %s %q: %v", expiredBeforeField, val, err)
		}
		mc.ExpiredBefore = new(time.Unix(unix, 0).UTC())
	}

	if val, ok := fields[currentSettingsCompressionField]; ok {
		mc.SettingsCompression = new(primitive.MustBool(val))
	}

	if val, ok := fields[currentSettingsBlockIndexField]; ok {
		mc.SettingsBlockIndex = new(primitive.MustBool(val))
	}

	if val, ok := fields[nextSettingsCompressionField]; ok {
		mc.NextSettingsCompression = new(parseBoolChange(val))
	}

	if val, ok := fields[nextSettingsBlockIndexField]; ok {
		mc.NextSettingsBlockIndex = new(parseBoolChange(val))
	}
	return mc
}

func shorten(value string) string {
	startParts := strings.Split(value, "_")
	endParts := make([]string, 0, len(startParts))

	for _, part := range startParts {
		endParts = append(endParts, part[:1])
	}
	return strings.Join(endParts, "_")
}
