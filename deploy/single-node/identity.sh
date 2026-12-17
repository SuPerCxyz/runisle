#!/usr/bin/env bash
set -euo pipefail
umask 077
test "$(id -u)" = 1477
[[ -d $RUNISLE_OBJECT_DIR && ! -L $RUNISLE_OBJECT_DIR ]]
test "$(stat -c %u:%g:%a "$RUNISLE_OBJECT_DIR")" = 1477:1477:700
test "$(stat -c %d "$RUNISLE_OBJECT_DIR")" = "$(stat -c %d /)"
test "$(stat -c %i "$RUNISLE_OBJECT_DIR")" = "$RI_OBJECT_INODE"
[[ -f $RUNISLE_DATABASE_URL_FILE && ! -L $RUNISLE_DATABASE_URL_FILE ]]
test "$(stat -c %u:%g:%a:%h "$RUNISLE_DATABASE_URL_FILE")" = 1477:1477:600:1

# Type=exec returns before the Host checks its disks, then bind/chown/chmod
# create a short interval with root-only permissions. Never accept a stale
# type, unexpected owner or mode while waiting for that sequence.
socket=$RUNISLE_NATIVE_SOCKET
for ((attempt = 0; attempt <= 120; attempt++)); do
    if [[ -L $socket || ( -e $socket && ! -S $socket ) ]]; then
        echo 'Invalid Native Host socket path.' >&2
        exit 1
    fi
    if [[ -S $socket ]]; then
        case "$(stat -c %u:%g:%a:%h "$socket")" in
            0:1477:660:1) exit 0 ;;
            0:0:700:1|0:1477:700:1) ;;
            *) echo 'Invalid Native Host socket identity or mode.' >&2; exit 1 ;;
        esac
    fi
    if (( attempt < 120 )); then sleep .25; fi
done
echo 'Native Host socket was not ready within 30 seconds.' >&2
exit 1
