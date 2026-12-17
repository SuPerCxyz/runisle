#!/bin/bash
# Optional second, dedicated, outbound-only QEMU user NIC for a single Rocky node.
# Run stage before attaching the NIC. No primary default route is installed.
set -euo pipefail
umask 077
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
[[ $EUID = 0 && $# = 2 && $2 =~ ^52:54:00(:[0-9a-f]{2}){3}$ ]]
action=$1 mac=$2
nm=/etc/NetworkManager/conf.d/95-runisle-uplink.conf
unit=/etc/systemd/system/runisle-uplink.service
start=/usr/local/sbin/runisle-uplink
drop=/etc/systemd/system/runisle-native-host.service.d/80-runisle-uplink.conf
net=runisle-uplink
find_nic(){
    for a in /sys/class/net/*/address;do
        if [[ $(cat "$a") = "$mac" ]];then basename "$(dirname "$a")";fi
    done
}
nm_conf(){
    printf '%s\n' '[device-runisle-uplink]' "match-device=mac:$mac" managed=0
}
unit_conf(){
    cat <<EOF
[Unit]
Description=RunIsle isolated outbound interface
After=systemd-udevd.service NetworkManager.service
Before=runisle-native-host.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=$start up $mac
TimeoutStartSec=35s
EOF
}
host_conf(){
    cat <<'EOF'
[Unit]
Requires=runisle-uplink.service
After=runisle-uplink.service
[Service]
NetworkNamespacePath=/run/netns/runisle-uplink
Environment=RUNISLE_UPLINK=1
EOF
}
case "$action" in
stage)
    [[ -z $(find_nic) && -z $(ip -4 route show default) && ! -e /run/netns/$net ]]
    for p in "$nm" "$unit" "$start" "$drop";do [[ ! -e $p && ! -L $p ]];done
    # The helper will run as a system service. Only install root-owned input.
    [[ -f $0 && ! -L $0 && $(stat -c %u "$0") = 0 ]]
    set -C
    nm_conf >"$nm"
    cat "$0" >"$start"
    unit_conf >"$unit"
    chmod 0755 "$start"
    chmod 0644 "$nm" "$unit"
    restorecon "$nm" "$unit" "$start"
    systemctl daemon-reload
    ;;
up)
    [[ -z $(ip -4 route show default) ]]
    nm_conf | cmp -s - "$nm"
    if [[ ! -e /run/netns/$net ]];then
        for i in {1..60};do
            nic=$(find_nic)
            if [[ $nic =~ ^[[:alnum:]_.-]+$ ]];then break;fi
            sleep .25
        done
        [[ $nic =~ ^[[:alnum:]_.-]+$ ]]
        [[ -z $(ip -4 addr show dev "$nic" scope global) ]]
        ip netns add "$net"
        ip link set dev "$nic" netns "$net"
        ip -n "$net" link set "$nic" name ri-out
        ip -n "$net" addr add 10.223.71.15/24 dev ri-out
        ip -n "$net" link set ri-out up
        ip -n "$net" route add default via 10.223.71.2 dev ri-out
    fi
    ip -n "$net" link show ri-out | grep -Fq "ether $mac "
    ip -n "$net" -4 route show default | grep -Eq '^default via 10[.]223[.]71[.]2 dev ri-out( |$)'
    [[ -z $(ip -4 route show default) ]]
    ;;
bind)
    [[ ! -L $drop && ! -e $drop && $(systemctl show -p ActiveState --value runisle-native-host) = inactive ]]
    cmp -s "$0" "$start"
    unit_conf | cmp -s - "$unit"
    systemctl start runisle-uplink
    set -C
    host_conf >"$drop"
    chmod 0644 "$drop"
    restorecon "$drop"
    systemctl daemon-reload
    ;;
unbind)
    [[ -f $drop && ! -L $drop && $(systemctl show -p ActiveState --value runisle-native-host) = inactive ]]
    host_conf | cmp -s - "$drop"
    [[ ! -e $drop.disabled && ! -L $drop.disabled ]]
    mv -T "$drop" "$drop.disabled"
    systemctl daemon-reload
    ;;
*) exit 2;;
esac
