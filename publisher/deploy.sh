#!/bin/sh
set -eu
umask 077
action=$1
id=$2
mode=$3
project=proxy-lab-$id
target="$HOME/.$project"
backup="$target/.previous"

test "$(uname -s)" = Linux
case "$(uname -m)" in x86_64|aarch64) ;; *) exit 11 ;; esac
docker info >/dev/null 2>&1
docker compose version >/dev/null 2>&1
if [ "$action" = preflight ]; then
    printf 'Docker and Compose ready\n'
    exit 0
fi

compose() {
    set -- --project-name "$project" --project-directory "$target" -f "$target/compose.yaml" "$@"
    if [ "$mode" = automatic ]; then
        set -- -f "$target/compose.tls.yaml" "$@"
    fi
    docker compose "$@"
}

no_resources() {
    resources=$(docker container ls -aq --filter "label=com.docker.compose.project=$project") || return 1
    test -z "$resources" || return 1
    for kind in network volume; do
        resources=$(docker "$kind" ls -q --filter "label=com.docker.compose.project=$project") || return 1
        test -z "$resources" || return 1
    done
}

if [ "$action" = install ]; then
    if [ ! -e "$target" ]; then
        no_resources || exit 12
        mkdir "$target"
        printf '%s\n' "$id" > "$target/owner"
    fi
fi

if [ "$action" = remove ] && [ ! -e "$target" ] && [ ! -L "$target" ]; then
    no_resources || exit 14
    exit 0
fi

test -d "$target"
test ! -L "$target"
test -f "$target/owner"
test ! -L "$target/owner"
test "$(cat "$target/owner")" = "$id"
mkdir "$target/.lock"
stage=
cleanup() {
    if [ -n "$stage" ]; then rm -rf -- "$stage"; fi
    rmdir "$target/.lock" 2>/dev/null || true
}
trap cleanup EXIT

case "$action" in
install|update)
    stage=$(mktemp -d "$target/.stage-XXXXXX")
    tar -xf - -C "$stage"
    files='compose.yaml compose.tls.yaml managed.py Caddyfile .env'
    if [ "$action" = update ]; then
        test -f "$target/credentials/admin"
        test ! -e "$backup"
        mkdir "$backup"
        for file in $files; do cp "$target/$file" "$backup/$file"; done
    else
        if [ ! -e "$target/credentials" ]; then
            mkdir "$target/credentials"
            mv "$stage/admin" "$stage/upload" "$target/credentials/"
        fi
    fi
    for file in $files; do mv "$stage/$file" "$target/$file"; done
    if compose up -d --force-recreate --wait --wait-timeout 120 >/dev/null; then
        if [ "$action" = update ]; then rm -rf -- "$backup"; fi
    else
        if [ "$action" = update ]; then
            for file in $files; do cp "$backup/$file" "$target/$file"; done
            compose up -d --force-recreate --wait --wait-timeout 120 >/dev/null
            rm -rf -- "$backup"
        fi
        exit 13
    fi
    ;;
remove)
    if [ -f "$target/compose.yaml" ]; then
        compose down --volumes >/dev/null
    fi
    no_resources || exit 14
    rm -rf -- "$target"
    ;;
*) exit 15 ;;
esac
