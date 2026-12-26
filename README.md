# OpenFlix

![OpenFlix logo](app/web/logo.svg)

OpenFlix is a local media library, player and upload desk for your own movies,
shows and music. The program opens its interface in your browser and works
offline. It runs independently of OpenBot.

[Download OpenFlix](https://github.com/joshgrul/openflix/releases/latest) ·
[Full OpenServer project](https://github.com/joshgrul/grullon-server) (repository access required)

## Start here

1. Download the release for your system. Use **amd64** for Intel or AMD and
   **arm64** for Apple Silicon or Windows/Linux on ARM.
2. On Windows, run the matching **.exe**. On macOS, open the **.dmg**, copy
   **OpenFlix.app** to Applications, and launch it. On Linux, extract the
   archive and run `./openflix`.
3. Open `http://127.0.0.1:8096` if the browser does not open. Create the admin
   password, then open **Settings** and enter an existing drive folder's
   absolute path. Choose a dedicated folder on NTFS, APFS, ext4 or another
   writable filesystem with hard links. Drives formatted as exFAT or FAT
   will need a different destination.
4. Add several files or folders in **Uploads** and choose Movies, Shows or
   Music. You can also place your existing files directly inside the selected
   folder. For Shows, put them under `Shows`. Folder structure is preserved.

Windows packages are unsigned. The macOS packages are not notarized. Your
system might require approval from its security settings before it will run
them. Check the corresponding release checksum before launching a download.
**Status** is available while the program is running. Stop from
the local app or press Ctrl+C in the launcher terminal.

## Player and library

Browse Movies, Shows and Music, filter by name or folder, and play from the
original file. Videos support seeking, playback speed, fullscreen and
same-browser resume. Drop a `.vtt` file beside a video with the same base
name for captions, and a `.jpg`, `.png` or `.webp` with that base name for
a poster. The browser determines codec support. H.264/AAC in MP4 is a good
starting point. Unsupported originals can be downloaded. This release
does not include a transcoder, automatic metadata fetches or media.

An upload sends one 4 MiB piece per request and keeps originals add-only.
When the destination already has a file with the same name and size, the
uploader skips it before sending bytes. After a new video or audio transfer,
OpenFlix checks same-size library files for identical bytes before publishing
it. A cancelled or failed upload never appears in the playable library. Start
that file again after a browser or app restart. Previously saved files stay in
place. The status screen shows available, used and total space on the library
filesystem, including other files stored there.

## Use your own domain

The program listens only on its own computer. For another device, place a
trusted HTTPS reverse proxy on the same host. For example, after setting up
your local admin account:

```sh
./openflix --no-open --domain media.example.com
```

A [Caddy reverse-proxy configuration](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy)
for that hostname can look like this:

```caddyfile
media.example.com {
    reverse_proxy 127.0.0.1:8096
}
```

Replace the example hostname and configure DNS and TLS for your network.
Keep the upstream HTTP port private. The proxy must preserve the configured
Host and set `X-Forwarded-Proto: https` itself. Initially set up the admin
and dedicate storage using the loopback address. The domain uses the same
admin sign-in. For access beyond your private network, put it behind a trusted
login gateway or VPN. The app does not change DNS, request remote access, or
open firewall ports.

## Build locally

Install Go 1.25 or newer. From the repository root:

```sh
go test ./...
go vet ./...
go build -o openflix ./cmd/openflix
./openflix --help
```

For platform packages, run
`bash packaging/package.sh openflix 1.0.0 linux amd64`
with your target OS and architecture. The script builds a single executable
and writes a checksum for the platform download. macOS builds use `hdiutil`
on macOS. The Linux cross-builder supports a pinned disk-image writer.

OpenFlix stores settings in the operating system's per-user application
config directory. Run as a regular account with only the filesystem access
the server needs. You can select another settings directory using
`--data-dir`. Media files always stay in the dedicated folder.
