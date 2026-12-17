#!/bin/bash
# Stage before a maintenance reboot, preserving the 0069 prepare script.
# The default weight requests systemd to delegate cpu before ExecStart.
set -euo pipefail
umask 077
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
[[ $EUID = 0 && $# = 1 ]]
dir=/etc/systemd/system/runisle-cgroup.service.d
file=$dir/70-runisle-cpu.conf
[[ ! -L $dir && ! -L $file ]]
[[ $(sha256sum /usr/local/sbin/runisle-prepare |cut -d' ' -f1) = 73bb3288c1382d7327f5bf04b1f52a54a3743bfbf8503f67b46cde933f9d56cd ]]
[[ $(sha256sum /etc/systemd/system/runisle-cgroup.service |cut -d' ' -f1) = 610d84af4f3296505da70e3092df4b8ce03b95874d2d836568ed179c7c9bed3d ]]
emit(){ printf '%s\n' '[Service]' 'CPUWeight=100'; }
case "$1" in
stage)
    [[ ! -e $file && ! -e $file.disabled ]]
    if [[ ! -d $dir ]]; then mkdir -m0755 "$dir"; fi
    [[ $(stat -c %u:%g "$dir") = 0:0 ]]
    (set -C; emit >"$file")
    chmod 0644 "$file"
    restorecon "$dir" "$file"
    ;;
unstage)
    [[ -f $file && ! -e $file.disabled && ! -L $file.disabled ]]
    emit | cmp -s - "$file"
    mv -T "$file" "$file.disabled"
    ;;
*) exit 2 ;;
esac
systemctl daemon-reload
