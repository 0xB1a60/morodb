package block

import (
	"crypto/sha256"
	"encoding/base32"
	"path"
	"strings"
)

// hashedKeyspaceDirPrefix starts every hashed directory, a keyspace used as it is never starts with it
const hashedKeyspaceDirPrefix = "_"

var keyspaceDirEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// KeyspaceDir returns the directory name of the keyspace, the same locally and in the object storage.
// A keyspace of up to 64 characters of a-z, 0-9, - and _ that does not start with _ is used as it is,
// any other is _ followed by the lowercase base32 of its SHA-256 (53 characters).
func KeyspaceDir(keyspace string) string {
	if isSafeKeyspaceDir(keyspace) {
		return keyspace
	}

	sum := sha256.Sum256([]byte(keyspace))
	return hashedKeyspaceDirPrefix + strings.ToLower(keyspaceDirEncoding.EncodeToString(sum[:]))
}

// BasePath returns the path of a block from its stored keyspace path and name, without an extension,
// the same locally and in the object storage
func BasePath(keyspacePath string, name string) string {
	return path.Join(Dir, keyspacePath, name)
}

func isSafeKeyspaceDir(keyspace string) bool {
	const keyspaceDirMaxLength = 64
	if len(keyspace) == 0 || len(keyspace) > keyspaceDirMaxLength {
		return false
	}

	if strings.HasPrefix(keyspace, hashedKeyspaceDirPrefix) {
		return false
	}

	for i := range len(keyspace) {
		c := keyspace[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}
