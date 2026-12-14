#!/bin/sh
set -eu

: "${PREFIX:?set PREFIX to the package directory}"
case "$PREFIX" in
    /*) ;;
    *)
        printf '%s\n' 'PREFIX must be an absolute path' >&2
        exit 2
        ;;
esac

case "$(uname -m)" in
    x86_64)
        arch=x86_64
        sha256=0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0
        ;;
    aarch64|arm64)
        arch=arm64
        sha256=898c0cff975f898a33e8c4580bdafb0e7c02c7faa33374e946762f97c4ab7110
        ;;
    *)
        printf '%s\n' 'Unsupported architecture for crane' >&2
        exit 1
        ;;
esac

asset="go-containerregistry_Linux_${arch}.tar.gz"
release=https://github.com/google/go-containerregistry/releases/download/v0.22.1
mkdir -p "$PREFIX/bin"
tmp=$(mktemp -d "$PREFIX/.crane.XXXXXXXX")
trap 'rm -f -- "$tmp/$asset" "$tmp/crane"; rmdir -- "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

curl -fsSL "$release/$asset" -o "$tmp/$asset"
printf '%s  %s\n' "$sha256" "$tmp/$asset" | sha256sum -c -
tar -xzf "$tmp/$asset" -C "$tmp" crane
chmod 0755 "$tmp/crane"
mv -f -- "$tmp/crane" "$PREFIX/bin/crane"
