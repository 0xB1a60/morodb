#!/usr/bin/env bash
# Downloads small models and some pictures, and creates the vectors in testdata/vectors.
#
#   scripts/vectors/generate.sh                            everything, about 1 GB of downloads
#   scripts/vectors/generate.sh --skip bge-base-en-v1.5    without the largest model
#   scripts/vectors/generate.sh --download-only            no vectors, a later run uses the downloads
#
# The downloads and the Python environment are in WORK_DIR, ~/.cache/morodb-vectors when it is not set.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="${WORK_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/morodb-vectors}"

mkdir -p "$work"
# without pip in the environment, as Debian and Ubuntu do not install what it needs
python3 -m venv --without-pip "$work/venv"
pip=(python3 -m pip --python "$work/venv/bin/python" install --quiet)
"${pip[@]}" --index-url https://download.pytorch.org/whl/cpu torch==2.16.0
"${pip[@]}" -r "$here/requirements.txt"

export HF_HOME="$work/huggingface"
export HF_HUB_DISABLE_TELEMETRY=1
exec "$work/venv/bin/python" "$here/generate.py" --work "$work" --out "$here/../../testdata/vectors" "$@"
