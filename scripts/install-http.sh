#!/bin/sh
# Offline CPython 3.12/Linux amd64 install; caller supplies the frozen wheels.
set -eu
release=${1:?release root required}
wheels=${2:?frozen HTTP wheel directory required}
source_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
python3 -m pip install --no-index --require-hashes --no-compile --upgrade \
    --find-links "$wheels" --target "$release/runtime/site-packages" \
    -r "$source_root/scripts/http-requirements.txt"
mkdir -p "$release/runtime/bin"
install -m 0755 "$source_root/scripts/curl-cffi" "$release/runtime/bin/curl-cffi"
# Retire only Trace's byte-identical legacy wrapper in an existing release.
legacy="$release/runtime/bin/curl"
if [ -f "$legacy" ] && [ ! -L "$legacy" ] &&
    printf '%s  %s\n' 65192e785e2cfda6bf7168ecef80ba3e9ab11090ae0ef84fbae8112b1bae88c3 "$legacy" | sha256sum --check --status; then
    rm -- "$legacy"
fi
# A custom executable is never deleted; fail the install if it still shadows curl.
PATH="$release/runtime/bin:$PATH" curl --version | grep -q '^curl '
