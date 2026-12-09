# Cam Recorder

Cam Recorder is a software tool to record video from a Tapo C200 camera. It runs as an OpenRC service or as a systemd user service on Linux.

![preview](docs/cam-recorder.jpg)

## System requirements

You must have these items to operate this software:

- Linux x86_64 with OpenRC or systemd.
- An AMD GPU with VA-API support (for example, AMD Lucienne).
- A VA-API driver for your GPU.
- Go (to compile the software).
- FFmpeg (to record and to transcode video).

### Install the dependencies

The package names change with the distribution. These commands install Go 1.26 or later, Make, FFmpeg and the AMD VA-API driver:

| Package manager     | Command                                                        |
| ------------------- | -------------------------------------------------------------- |
| `apk` (Alpine)      | `sudo apk add go make ffmpeg mesa-va-gallium`                  |
| `pacman` (Arch)     | `sudo pacman -S go make ffmpeg mesa`                           |
| `apt` (Debian)      | `sudo apt install golang make ffmpeg mesa-va-drivers`          |

If your distribution has an older Go version, install Go from <https://go.dev/dl/>. To check that hardware acceleration works, run `vainfo` (package `libva-utils`) and look for H.264 and HEVC in the output.

## Installation

First clone this repo:

```shell
git clone https://github.com/franelfers/cam-recorder
```

### Option 1: Install for your user (no root)

1. Build the installer package:
   ```shell
   make installer
   ```
2. Run the generated installer script as your normal user (not with `sudo`):
   ```shell
   ./cam-recorder-install.sh
   ```
   It installs the binary in `~/.local/bin`, the web page and recordings in `~/.local/share/cam-recorder`, and the configuration in `~/.config/cam-recorder`. Then it detects the init system and asks if you want to enable the service at boot. The service runs as your user and reads your configuration.
   - **OpenRC**: this step asks for your `sudo` password, because it writes `/etc/init.d/cam-recorder`. Your user must be in the `video` group to use hardware acceleration.
   - **systemd**: it writes a user unit in `~/.config/systemd/user/cam-recorder.service` and runs `loginctl enable-linger`, so the service starts at boot without logging in. No `sudo` is needed.
3. Edit `~/.config/cam-recorder/config.json` (no `sudo` needed), then start or restart the service:
   ```shell
   # OpenRC
   sudo rc-service cam-recorder restart
   # systemd
   systemctl --user restart cam-recorder
   ```
   Without the service, run `cd ~/.local/share/cam-recorder && ~/.local/bin/cam-recorder` directly.
4. To remove the installation, run the uninstaller that `make installer` also generates. It asks if you want to stop and disable the service (`sudo` needed only for OpenRC). The configuration and recordings are kept:
   ```shell
   ./cam-recorder-uninstall.sh
   ```
5. Open a web browser and visit `http://<server-ip>:8080/`.

### Option 2: Run directly without installation

1. Build the binary:
   ```shell
   make build
   ```
2. Run the executable from the project directory:
   ```shell
   ./cam-recorder
   ```
3. Open a web browser and visit `http://localhost:8080/` (or use the configured IP address and port).

## Configuration

The software reads its settings from `~/.config/cam-recorder/config.json` (or `$XDG_CONFIG_HOME/cam-recorder/config.json`). Copy the `config.json` from this repository as a starting point:

```shell
mkdir -p ~/.config/cam-recorder && cp config.json ~/.config/cam-recorder/
```

| Config             | Description                                                                                                               |
| ------------------ | ------------------------------------------------------------------------------------------------------------------------- |
| `rtsp_url`         | URL of the camera RTSP stream                                                                                             |
| `output_dir`       | Directory to save the MP4 video files                                                                                     |
| `hls_output_dir`   | Directory to save the temporary HLS stream files                                                                          |
| `disk_limit_pct`   | Minimum free disk space percentage. If the free space is less than this value, the software deletes the oldest video file |
| `video_duration`   | Length of each video file in seconds                                                                                      |
| `compression_days` | Number of days before the software compresses a video file to the H.265 format                                            |
| `retention_days`   | Number of days before the software deletes a video file                                                                   |
| `port`             | Network port for the web interface                                                                                        |
| `hwaccel_device`   | Device path for hardware acceleration (for example, `/dev/dri/renderD128`)                                                |

## Web interface features

- **Watch live video**: Transcodes the RTSP stream to HLS on demand when you view the page.
- **Diagnose issues**: Shows real-time status of the RTSP camera connection, the FFmpeg recording process, disk space, and server uptime.
- **Inspect logs**: Expand the log viewer to see recent FFmpeg output and errors.
- **Restart the recorder**: Restart the FFmpeg recording process directly from the browser.
- **Play recordings**: Select and watch recorded MP4 files in the browser.
- **Download recordings**: Download recorded files to your computer.

## Maintenance tasks

The software does these tasks automatically every hour:

- It compresses old video files to use less disk space.
- It deletes video files that are older than the retention limit.
- It deletes the oldest video files if the free disk space is too low.

## API endpoints

- `GET /`: The main web page.
- `GET /videos`: JSON list of recorded MP4 files.
- `GET /download/<file>`: Downloads a recorded file.
- `GET /hls/stream.m3u8`: The live HLS video playlist.
- `GET /api/keepalive`: Keeps the live HLS stream running while viewers are active.
- `GET /api/stats`: Basic system statistics (uptime, disk space).
- `GET /api/diagnostics`: Detailed diagnostics (camera connectivity, recorder state, logs).
- `POST /api/recording/restart`: Restarts the FFmpeg recording process.

## Service logs

With OpenRC:

- Standard messages: `~/.local/state/cam-recorder/cam-recorder.log`
- Error messages: `~/.local/state/cam-recorder/cam-recorder.err`

```shell
tail -f ~/.local/state/cam-recorder/cam-recorder.err
```

With systemd:

```shell
journalctl --user -u cam-recorder -f
```
