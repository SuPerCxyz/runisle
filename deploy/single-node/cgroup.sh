#!/usr/bin/env bash
set -euo pipefail
umask 077
test -c /dev/kvm && test -c /dev/net/tun
[[ $(stat -fc %T /sys/fs/cgroup) = cgroup2fs ]]
for ctl in cpu pids memory;do grep -qw "$ctl" /sys/fs/cgroup/cgroup.subtree_control; done
cg=/sys/fs/cgroup/runisle-native
test ! -L "$cg"
if [[ ! -e "$cg" ]]; then mkdir -m 0700 "$cg";fi
[[ $(stat -c %u:%a "$cg") == 0:700 && $(cat "$cg/cgroup.procs") = "" ]]
printf '%s\n' '+cpu +memory +pids' >"$cg/cgroup.subtree_control"
for ctl in cpu pids memory;do grep -qw "$ctl" "$cg/cgroup.subtree_control";done
