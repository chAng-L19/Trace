#!/bin/sh
# Frozen Ubuntu 22.04 amd64 build input, never a runtime network installer.
set -eu
# Shared with offline packing: hash only regular files, never follow image links.
check_curl_entries() {
    for entry do
        dir=${entry%/*}
        while [ "${dir#/}" != "$dir" ]; do
            if [ -L "$dir" ]; then printf 'linked entry directory: %s\n' "$dir" >&2; return 2; fi
            dir=${dir%/*}
        done
        if [ ! -L "$entry" ]; then
            [ -e "$entry" ] || continue
            if [ -f "$entry" ]; then
                sum=$(sha256sum < "$entry") || return 2
                case ${sum%% *}:${entry##*/} in
                    # 375-byte Trace wrapper (installed historically under both names).
                    65192e785e2cfda6bf7168ecef80ba3e9ab11090ae0ef84fbae8112b1bae88c3:*) continue ;;
                    # Frozen curl_cffi.cli:main pip stub, host venv / image python3 shebang.
                    ffbf77fa4dc5ecb9cd6bbd3e8445fe56c88c6ce2496f6cab112f222ecf1be7ac:*|\
                    8f4dfc10def3d23ca854865fdfe5fbc453fbca5b9f48a94b2e1ea79b681417bb:*) continue ;;
                    # Standalone scripts/curl-cffi is managed only under its new name.
                    6cd7b62627c52067546bd87d259829650ce0dbfe432f98475a92ac7acc4b9b2d:curl-cffi) continue ;;
                esac
            fi
        fi
        printf 'unrecognized curl entry preserved: %s\n' "$entry" >&2
        return 2
    done
}
if [ "${1:-}" = --check-curl-entries ]; then
    shift
    check_curl_entries "$@"
    exit 0
fi
bundle=${1:?frozen capability bundle required}
lock=${2:?source-controlled sha256 lock required}
cd "$bundle"
sha256sum -c "$lock"
# Include pip's target before --upgrade can replace its bin directory.
generated=/opt/trace/runtime/site-packages/bin/curl-cffi
set -- /usr/local/bin/curl /opt/trace/runtime/bin/curl \
    /usr/local/bin/curl-cffi /opt/trace/runtime/bin/curl-cffi "$generated"
check_curl_entries "$@"
font_dir=/usr/local/share/fonts/trace-noto-cjk
license_dir=/opt/trace/licenses/noto-cjk
mkdir -p "$font_dir" "$license_dir"
chmod 0755 "$font_dir" "$license_dir"
install -m 0644 ./NotoSansCJK-Regular.ttc "$font_dir/NotoSansCJK-Regular.ttc"
install -m 0644 ./NotoSansCJK-LICENSE.txt "$license_dir/LICENSE.txt"
# Fontconfig scans the standard font directory even when its optional CLI is
# absent from the frozen image. No download or browser/persona change occurs.
if command -v fc-cache >/dev/null 2>&1; then fc-cache -f "$font_dir"; fi
dpkg -i ./libcbor0.8_0.8.0-2ubuntu1_amd64.deb ./libfido2-1_1.10.0-1_amd64.deb \
    './openssh-client_1%3a8.9p1-3ubuntu0.18_amd64.deb' ./sshpass_1.09-1_amd64.deb \
    './xxd_2%3a8.2.3995-1ubuntu2.36_amd64.deb'
python3 -m pip install --no-index --no-deps --no-compile --target /opt/trace/runtime/site-packages \
    ./pydash-8.0.5-py3-none-any.whl
python3 -m pip install --no-index --require-hashes --find-links "$bundle" --no-compile --upgrade \
    --target /opt/trace/runtime/site-packages -r "$(dirname "$lock")/http-requirements.txt"
check_curl_entries "$@"
install -m 0755 /opt/trace/runtime/site-packages/bin/curl-cffi /usr/local/bin/curl-cffi
rm -f -- /usr/local/bin/curl /opt/trace/runtime/bin/curl
/usr/bin/curl --version | grep -q '^curl '
command -v ssh sshpass xxd
python3 -c 'import importlib.metadata,pydash; assert importlib.metadata.version("pydash")=="8.0.5"; d={}; pydash.set_(d,"a.b",7); assert d=={"a":{"b":7}}'
