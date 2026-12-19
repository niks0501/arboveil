#!/bin/sh
set -eu
umask 077
unset TAR_OPTIONS GZIP CDPATH
version=@VERSION@
fail() { printf '%s\n' "$*" >&2; exit 1; }
case ${1-install} in install|uninstall) action=${1-install} ;; *) fail 'Expected install or uninstall' ;; esac
case $(uname -s) in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) fail 'Unsupported operating system' ;;
esac
case $(uname -m) in
    x86_64|amd64) cpu=amd64 ;;
    arm64|aarch64) cpu=arm64 ;;
    *) fail 'Unsupported architecture' ;;
esac
case $os/$cpu in
@TARGETS@
esac
sha() {
    if command -v sha256sum >/dev/null; then sum=$(sha256sum <"$1") || return 1
    else sum=$(shasum -a 256 <"$1") || return 1; fi
    printf '%s\n' "${sum%% *}"
}
dir=${ARBOVEIL_INSTALL_DIR-"$HOME/.local/bin"}
case $dir in *:*|*'
'*) fail 'Invalid PATH directory' ;; /*) ;; *) fail 'Use an absolute install directory' ;; esac
bin=$dir/arboveil
receipt=$dir/.arboveil-direct
lock=$dir/.arboveil-install.lock
case $dir/ in *//*|*/./*|*/../*) fail 'Use a physical path without a trailing slash' ;; esac
parent=$dir
while [ ! -e "$parent" ] && [ ! -L "$parent" ]; do
    parent=${parent%/*}
    [ -n "$parent" ] || parent=/
done
[ "$(cd -P "$parent" && pwd -P)" = "$parent" ] || fail 'Use a directory without links'
[ "$action" = uninstall ] || mkdir -p "$dir"
mkdir "$lock" || fail 'Another install or interrupted transaction; inspect the lock directory'
rollback=none
cleanup() {
    status=$?
    trap - 0 HUP INT TERM
    case $rollback in
        restore) mv -f "$lock/old" "$bin" && mv -f "$lock/receipt" "$receipt" || fail "Recover previous files from $lock" ;;
        remove) rm -f "$bin" "$receipt" ;;
    esac
    rm -rf "$lock"
    exit "$status"
}
trap cleanup 0
trap 'exit 1' HUP INT TERM
regular() {
    [ -f "$1" ] && [ ! -L "$1" ] || return 1
    case $os in
        darwin) links=$(stat -f %l "$1") ;;
        linux) links=$(stat -c %h "$1") ;;
    esac
    [ "$links" = 1 ]
}
managed=no
if [ -e "$bin" ] || [ -L "$bin" ] || [ -e "$receipt" ] || [ -L "$receipt" ]; then
    regular "$bin" && regular "$receipt" || fail 'Not a direct install; use the original manager'
    IFS=' ' read -r marker old checksum <"$receipt"
    actual=$(sha "$bin")
    [ "$marker" = arboveil-direct ] && [ "$actual" = "$checksum" ] || fail 'Unrecognized or modified installation'
    printf 'arboveil-direct %s %s\n' "$old" "$actual" | cmp -s - "$receipt" || fail 'Invalid receipt'
    awk -v old="$old" -v new="$version" 'BEGIN {
        if (old !~ /^[0-9]+\.[0-9]+\.[0-9]+$/) exit 1
        split(old,a,"[.]"); split(new,b,"[.]")
        for (i=1;i<=3;i++) if (a[i]+0 != b[i]+0) exit (a[i]+0 > b[i]+0)
    }' || fail 'Refusing downgrade or invalid version'
    managed=yes
fi
if [ "$action" = uninstall ]; then
    [ "$managed" = yes ] || fail 'No direct install here'
    cp -p "$bin" "$lock/old"
    cp -p "$receipt" "$lock/receipt"
    rollback=restore
    rm "$bin" "$receipt"
    rollback=none
    printf 'Removed %s and its receipt only.\n' "$bin"
    exit 0
fi
archive=$lock/$name
curl -qfsSL --proto '=https' "https://github.com/niks0501/arboveil/releases/download/v$version/$name" -o "$archive"
[ "$(sha "$archive")" = "$expected" ] || fail 'Archive checksum mismatch'
# Stream only one regular member; never let tar choose a destination on disk.
tar -tzf "$archive" >"$lock/list"
printf 'arboveil\n' | cmp -s - "$lock/list" || fail 'Unexpected archive members'
listing=$(tar -tvzf "$archive")
case $listing in -*) ;; *) fail 'Not a regular executable' ;; esac
new=$lock/arboveil
tar -xOzf "$archive" arboveil >"$new"
chmod 700 "$new"
verify() {
    found=$("$1" --version) || fail 'Cannot launch Arboveil; check OS policy'
    [ "$found" = "arboveil $version ($os/$cpu)" ] || fail 'Wrong version or platform'
}
verify "$new"
hash=$(sha "$new")
printf 'arboveil-direct %s %s\n' "$version" "$hash" >"$lock/new-receipt"
if [ "$managed" = yes ]; then
    cp -p "$bin" "$lock/old"
    cp -p "$receipt" "$lock/receipt"
    rollback=restore
    mv -f "$new" "$bin"
else
    ln "$new" "$bin"
    rollback=remove
    rm "$new"
fi
mv -f "$lock/new-receipt" "$receipt"
resolved=$(PATH=$dir:$PATH command -v arboveil)
[ "$resolved" = "$bin" ] || fail 'Another command shadows Arboveil'
verify "$resolved"
rollback=none
printf '%s at %s\n' "$found" "$resolved"
quoted=$(printf '%s' "$dir" | sed "s/'/'\\\\''/g")
printf "Current shell: export PATH='%s':\"\$PATH\"; arboveil --version\n" "$quoted"
printf 'For future sessions add %s to your user or service PATH, or configure the absolute executable. Restart the agent or service.\n' "$dir"
printf 'To remove only this direct install, use the verified uninstall command with the same directory.\n'
