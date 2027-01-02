#!/usr/bin/env bash
# Downloads the source of sqlite-vec and adds the functions that internal/sqlitevec calls
#
# The Go module of sqlite-vec, github.com/asg017/sqlite-vec-go-bindings, is not used instead, because it
#  - needs sqlite3.h from the system, also for everyone who imports morodb as a library
#  - has no distance functions for Go, only for SQL
#  - is behind: its latest release has sqlite-vec 0.1.6
#  - compiles no NEON version for arm64
set -euo pipefail

VERSION=0.1.9
SHA256=b87cdda12112657ba5ab8842f0088a4090982eaf41f22b2bd6d495b81765a8c9

cd "$(dirname "$0")/../internal/sqlitevec"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

curl -fsSL "https://github.com/asg017/sqlite-vec/releases/download/v$VERSION/sqlite-vec-$VERSION-amalgamation.zip" -o "$work/source.zip"
echo "$SHA256  $work/source.zip" | sha256sum --check --quiet
unzip -q "$work/source.zip" -d "$work"

cp "$work/sqlite-vec.h" sqlite-vec.h
# the distance functions are static, so what calls them has to be in the same file.
# GCC needs the casts for the NEON int8 functions, clang does not
{
    sed -E 's/vpaddlq_u16\(vpaddlq_u8\((diff[0-9]*)\)\)/vreinterpretq_s32_u32(vpaddlq_u16(vpaddlq_u8(vreinterpretq_u8_s8(\1))))/' "$work/sqlite-vec.c"
    cat <<'C'

/* Added by morodb, see scripts/generate_sqlitevec.sh */

float morodb_vec_cosine(const void *a, const void *b, size_t dimensions) {
  return distance_cosine_float(a, b, &dimensions);
}

float morodb_vec_euclidean(const void *a, const void *b, size_t dimensions) {
  return distance_l2_sqr_float(a, b, &dimensions);
}

/* only the two functions that are used, and not the virtual table */
static int morodb_vec_init(sqlite3 *db, char **pzErrMsg, const sqlite3_api_routines *pApi) {
  const int flags = SQLITE_UTF8 | SQLITE_DETERMINISTIC | SQLITE_INNOCUOUS;
  int rc = sqlite3_create_function_v2(db, "vec_distance_cosine", 2, flags, 0, vec_distance_cosine, 0, 0, 0);
  if (rc == SQLITE_OK) {
    rc = sqlite3_create_function_v2(db, "vec_distance_L2", 2, flags, 0, vec_distance_l2, 0, 0, 0);
  }
  return rc;
}

int morodb_vec_register(void) {
  return sqlite3_auto_extension((void (*)(void))morodb_vec_init);
}
C
} > sqlite-vec.c
