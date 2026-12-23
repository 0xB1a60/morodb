cd "$(dirname "$0")/../pkg/cksumvfs"

# 1. Header from your exact go-sqlite3 version (it ships it as sqlite3-binding.h)
go mod download github.com/mattn/go-sqlite3
D=$(go list -m -f '{{.Dir}}' github.com/mattn/go-sqlite3)
cp "$D/sqlite3-binding.h" sqlite3.h && chmod u+w sqlite3.h

# 2. Checksum VFS source that matches that SQLite version
VER=$(sed -n 's/^#define SQLITE_VERSION[[:space:]]*"\(.*\)"/\1/p' sqlite3.h)
curl -fsSL "https://raw.githubusercontent.com/sqlite/sqlite/version-$VER/ext/misc/cksumvfs.c" -o cksumvfs.orig.c

# 3. Add the two #defines the static build needs, in front of the original source
{ printf '#define SQLITE_CKSUMVFS_STATIC 1\n#define SQLITE_CKSUMVFS_INIT_FUNCNAME "cksum_init"\n\n'; cat cksumvfs.orig.c; } > cksumvfs.c
rm cksumvfs.orig.c