#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 4 || $# -gt 5 ]]; then
  echo "Usage: $0 openflix|openserver VERSION linux|windows|darwin amd64|arm64 [OUTPUT_DIRECTORY]" >&2
  exit 2
fi

product=$1
version=$2
platform=$3
arch=$4
module_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
destination=${5:-"$module_dir/dist"}
go_bin=${GO_BIN:-go}

case $product in
  openflix) title=OpenFlix ;;
  openserver) title=OpenServer ;;
  *) echo "Unknown product: $product" >&2; exit 2 ;;
esac
case $platform in
  linux|windows) label=$platform ;;
  darwin) label=macos ;;
  *) echo "Unknown platform: $platform" >&2; exit 2 ;;
esac
case $arch in
  amd64|arm64) ;;
  *) echo "Unknown architecture: $arch" >&2; exit 2 ;;
esac
if ! [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$ ]]; then
  echo 'Use a version like 1.0.0 or 1.0.0-beta.1.' >&2
  exit 2
fi
if [[ ! -f $module_dir/VERSION ]] || [[ $(cat "$module_dir/VERSION") != "$version" ]]; then
  echo "Requested version must match $module_dir/VERSION." >&2
  exit 2
fi

mkdir -p -- "$destination"
destination=$(cd -- "$destination" && pwd)
stage=$(mktemp -d "${TMPDIR:-/tmp}/${product}-package.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT

cd -- "$module_dir"
asset="$title-$version-$label-$arch"
binary="$stage/$product"
if [[ $platform == windows ]]; then
  binary="$binary.exe"
fi
CGO_ENABLED=0 GOOS="$platform" GOARCH="$arch" GOAMD64=v1 GOARM64=v8.0 \
  "$go_bin" build -trimpath -buildvcs=false -ldflags="-s -w -buildid= -X main.version=$version" \
  -o "$binary" "./cmd/$product"

host_os=$("$go_bin" env GOHOSTOS)
host_arch=$("$go_bin" env GOHOSTARCH)
if [[ $platform == "$host_os" && $arch == "$host_arch" ]]; then
  actual_version=$("$binary" --version)
  case $actual_version in
    "$version"|"$title $version"|"v$version"|"$title v$version") ;;
    *) printf 'Unexpected version from packaged binary: %s\n' "$actual_version" >&2; exit 1 ;;
  esac
fi

case $platform in
  windows)
    filename="$asset.exe"
    mv -- "$binary" "$stage/$filename"
    ;;
  linux)
    filename="$asset.tar.gz"
    archive_root="$stage/$asset"
    mkdir -- "$archive_root"
    install -m 0755 "$binary" "$archive_root/$product"
    cat > "$archive_root/README.txt" <<TEXT
$title $version for Linux

Extract the archive and run ./$product. The application opens the local
browser interface. Add --no-open when running on a server without a desktop.
Run ./$product --help for settings. Press Ctrl+C in the launch terminal to stop.
TEXT
    chmod 0644 "$archive_root/README.txt"
    if [[ -f LICENSE ]]; then
      install -m 0644 LICENSE "$archive_root/LICENSE"
    fi
    if tar --version | grep -q 'GNU tar'; then
      LC_ALL=C tar --sort=name --mtime=@946684800 --owner=0 --group=0 --numeric-owner \
        --format=ustar -C "$stage" -cf - "$asset" | gzip -n > "$stage/$filename"
    else
      TZ=UTC find "$archive_root" -exec touch -t 200001010000 {} +
      COPYFILE_DISABLE=1 tar -C "$stage" -cf - "$asset" | gzip -n > "$stage/$filename"
    fi
    ;;
  darwin)
    filename="$asset.dmg"
    bundle="$stage/image/$title.app"
    mkdir -p -- "$bundle/Contents/MacOS" "$bundle/Contents/Resources"
    install -m 0755 "$binary" "$bundle/Contents/MacOS/$product"
    icon_entry=
    if [[ -f packaging/OpenFlix.icns ]]; then
      install -m 0644 packaging/OpenFlix.icns "$bundle/Contents/Resources/OpenFlix.icns"
      icon_entry='  <key>CFBundleIconFile</key><string>OpenFlix.icns</string>'
    fi
    short_version=${version%%-*}
    cat > "$bundle/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "https://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>$title</string>
  <key>CFBundleDisplayName</key><string>$title</string>
  <key>CFBundleIdentifier</key><string>io.github.joshgrul.$product</string>
  <key>CFBundleExecutable</key><string>$product</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>$short_version</string>
  <key>CFBundleVersion</key><string>$short_version</string>
$icon_entry
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
PLIST
    if [[ -f app/web/logo.svg ]]; then
      install -m 0644 app/web/logo.svg "$bundle/Contents/Resources/OpenFlix.svg"
    fi
    if [[ -f LICENSE ]]; then
      install -m 0644 LICENSE "$bundle/Contents/Resources/LICENSE"
    fi
    if command -v hdiutil >/dev/null; then
      if command -v codesign >/dev/null; then
        codesign --force --sign - "$bundle"
        codesign --verify --deep --strict "$bundle"
      fi
      ln -s /Applications "$stage/image/Applications"
      hdiutil create -quiet -volname "$title" -srcfolder "$stage/image" \
        -format UDZO -fs HFS+ "$stage/$filename"
      hdiutil verify -quiet "$stage/$filename"
    else
      # This dependency is used only by the optional cross-platform packager.
      "$go_bin" run github.com/leaanthony/dmg/cmd/mkdmg@v0.0.0-20260731075144-3d3581c3dfa3 \
        -app "$bundle" -volname "$title" -output "$stage/$filename"
    fi
    ;;
esac

mv -- "$stage/$filename" "$destination/$filename"
(
  cd -- "$destination"
  if command -v sha256sum >/dev/null; then
    sha256sum "$filename"
  else
    shasum -a 256 "$filename"
  fi
) > "$destination/$filename.sha256"
printf '%s\n' "$destination/$filename"
