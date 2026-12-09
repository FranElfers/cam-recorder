#!/bin/sh
# User-level installer. Supports OpenRC and systemd.
# Only the optional OpenRC service asks for sudo; the systemd service is a user unit.
set -e
BIN_DIR="$HOME/.local/bin"
DATA_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/cam-recorder"
CONF_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/cam-recorder"
STATE_DIR="${XDG_STATE_HOME:-$HOME/.local/state}/cam-recorder"
INITD=/etc/init.d/cam-recorder
UNIT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"

if [ "$(id -u)" -eq 0 ]; then
	echo "Run this installer as your normal user, not as root." >&2
	exit 1
fi

if [ -d /run/systemd/system ]; then
	INIT=systemd
elif command -v openrc-run >/dev/null 2>&1 || [ -x /sbin/openrc-run ]; then
	INIT=openrc
else
	INIT=none
fi

PAYLOAD_LINE=$(awk '/^__PAYLOAD_BELOW__/ {print NR + 1; exit 0; }' "$0")
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
tail -n +"$PAYLOAD_LINE" "$0" | tar -xz -C "$TMP"

mkdir -p "$BIN_DIR" "$DATA_DIR/videos" "$DATA_DIR/hls" "$CONF_DIR" "$STATE_DIR"
install -m 755 "$TMP/cam-recorder" "$BIN_DIR/"
install -m 644 "$TMP/index.html" "$DATA_DIR/"
if [ ! -f "$CONF_DIR/config.json" ]; then
	sed "s|/var/lib/cam-recorder|$DATA_DIR|" "$TMP/config.json" > "$CONF_DIR/config.json"
	chmod 600 "$CONF_DIR/config.json"
fi

echo "Installation complete."
command -v ffmpeg >/dev/null || echo "WARNING: ffmpeg not found. Install it with your package manager."
echo "Edit $CONF_DIR/config.json before starting."

install_openrc() {
	# The service runs as this user and reads this user's configuration.
	cat > "$TMP/cam-recorder.initd" <<SERVICE
#!/sbin/openrc-run

name="cam-recorder"
description="Tapo C200 RTSP Recorder Service"
command="$BIN_DIR/cam-recorder"
command_user="$(id -u):$(id -g)"
command_background="yes"
pidfile="/run/\${RC_SVCNAME}.pid"
output_log="$STATE_DIR/cam-recorder.log"
error_log="$STATE_DIR/cam-recorder.err"
directory="$DATA_DIR"

export HOME="$HOME"

depend() {
    need net
    use logger
}
SERVICE
	sudo install -m 755 "$TMP/cam-recorder.initd" "$INITD"
	sudo rc-update add cam-recorder default
	echo "Service enabled. Manage it with:"
	echo "  sudo rc-service cam-recorder start|stop|restart|status"
	printf "Start service now? Make sure config.json is edited first. [y/N] "
	read -r ANSWER || true
	case "$ANSWER" in y|Y|yes|YES) sudo rc-service cam-recorder restart ;; esac
}

install_systemd() {
	mkdir -p "$UNIT_DIR"
	cat > "$UNIT_DIR/cam-recorder.service" <<SERVICE
[Unit]
Description=Tapo C200 RTSP Recorder Service

[Service]
ExecStart=$BIN_DIR/cam-recorder
WorkingDirectory=$DATA_DIR
Restart=always
RestartSec=10

[Install]
WantedBy=default.target
SERVICE
	systemctl --user daemon-reload
	systemctl --user enable cam-recorder.service
	# Linger starts the user service at boot, before you log in.
	loginctl enable-linger "$(id -un)" || echo "WARNING: could not enable linger; the service starts only after you log in."
	echo "Service enabled. Manage it with:"
	echo "  systemctl --user start|stop|restart|status cam-recorder"
	echo "  journalctl --user -u cam-recorder -f"
	printf "Start service now? Make sure config.json is edited first. [y/N] "
	read -r ANSWER || true
	case "$ANSWER" in y|Y|yes|YES) systemctl --user restart cam-recorder ;; esac
}

if [ "$INIT" = none ]; then
	echo "No OpenRC or systemd found. Run it directly with: cd $DATA_DIR && $BIN_DIR/cam-recorder"
	exit 0
fi

printf "Enable %s service? [y/N] " "$INIT"
read -r ANSWER || true
case "$ANSWER" in
	y|Y|yes|YES) "install_$INIT" ;;
	*) echo "Service not enabled. Run it directly with: cd $DATA_DIR && $BIN_DIR/cam-recorder" ;;
esac
exit 0
__PAYLOAD_BELOW__
