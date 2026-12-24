package localfs

import (
	"runtime"
	"strings"
)

// reservedSuffix is not allowed in the directory name of a keyspace, so a renamed one never matches another keyspace
const reservedSuffix = "~"

// toDiskPath returns the slash-separated path with the names Windows reserves for devices renamed, "blocks/con/a.block"
// is stored in "blocks/con~/a.block". Only the local name changes, the object storage keeps the original one
func toDiskPath(name string) string {
	if runtime.GOOS != "windows" {
		return name
	}
	return renameReserved(name)
}

// fromDiskName is the reverse of toDiskPath for the name of a single file or directory
func fromDiskName(name string) string {
	if runtime.GOOS != "windows" {
		return name
	}
	return restoreReserved(name)
}

func renameReserved(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		if isReserved(part) {
			parts[i] = part + reservedSuffix
		}
	}
	return strings.Join(parts, "/")
}

func restoreReserved(name string) string {
	if original, ok := strings.CutSuffix(name, reservedSuffix); ok && isReserved(original) {
		return original
	}
	return name
}

// isReserved reports whether Windows reserves the name, see
// https://learn.microsoft.com/windows/win32/fileio/naming-a-file#naming-conventions
func isReserved(name string) bool {
	switch name = strings.ToLower(name); name {
	case "con", "prn", "aux", "nul":
		return true
	}

	// com0-com9 and lpt0-lpt9
	return len(name) == 4 && (strings.HasPrefix(name, "com") || strings.HasPrefix(name, "lpt")) &&
		name[3] >= '0' && name[3] <= '9'
}
