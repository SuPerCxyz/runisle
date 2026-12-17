#!/bin/bash
# All persistent state belongs to this single deployment. No inline secrets.
set +x
set -euo pipefail
umask 077
ulimit -c 0
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
[[ $EUID = 0 ]]
units=/etc/systemd/system
service=runisle-repository.service
unit=$units/$service
state=/var/lib/runisle-repository
run=/run/runisle-repository
sock=$run/broker.sock
key=$state/master
limits=$state/limits.env
git=scripts/single-node/repository-git.sh
root=/usr/local/libexec/runisle/git
net=$units/runisle-native-host.service.d
clients=("$units"/runisle-{api,worker}.service.d/90-repository.conf)
absent(){ [[ ! -e $1 && ! -L $1 ]]; }
owned(){ [[ -f $1 && ! -L $1 && $(stat -c %u:%g:%a:%h "$1") = 0:0:644:1 ]]; }
identity(){
    local uid
    uid=$(id -u rirepo)
    [[ $uid -gt 0 && $uid != 1477 && $(id -gn rirepo) = rirepo ]]
    [[ $(getent passwd rirepo|cut -d: -f6,7) = /nonexistent:/sbin/nologin ]]
    [[ ! -L $state && $(stat -c %u:%g:%a "$state") = 0:0:711 ]]
    [[ -f $key && ! -L $key && $(stat -c %u:%g:%a:%h:%s "$key") = "$uid:$(id -g rirepo):400:1:32" ]]
}
prereqs(){
    for f in /usr/bin/{ssh-keygen,ssh,ssh-keyscan} /usr/sbin/debugfs;do [[ -x $f ]];done
    [[ $(findmnt -n -o FSTYPE -T /run) = tmpfs ]]
    [[ -f deploy/single-node/$service && -f $git ]]
    for f in "$unit" "$unit.d" "$run" "$limits" "${clients[@]}";do absent "$f"; absent "$f.next"; done
    [[ $(systemctl show -p LoadState --value "$service") = not-found ]]
    if absent "$state";then
        ! getent passwd rirepo >/dev/null || return 1
        ! getent group rirepo >/dev/null || return 1
        absent "$root"
    else
        # Only a verified, detached earlier attempt can be reused.
        identity
        [[ ! -L $state/prepared && $(stat -c %u:%a:%h "$state/prepared") = 0:600:1 ]]
        bash "$git" verify
    fi
}
prepare(){
    prereqs
    if absent "$state";then
        bash "$git" install "$@"
        useradd -r -U -M -d /nonexistent -s /sbin/nologin rirepo
        mkdir -m711 "$state"
        (set -C;openssl rand 32 >"$key")
        chmod 0400 "$key"; chown rirepo:rirepo "$key"
        restorecon -R "$state"
        identity
        (set -C;printf '0072\n' >"$state/prepared")
    fi
}
client_conf(){
    cat <<EOF
[Unit]
Wants=$service
After=$service
[Service]
Environment=RUNISLE_REPOSITORY_BROKER_SOCKET=$sock
EOF
}
limits_conf(){
    local conf=$net/85-runisle-limits.conf
    grep -Eq '^Environment=RUNISLE_RESERVED_CIDRS=[0-9.,/]+$' "$conf" || return 1
    # Preserve Host rules exactly, including multiple comma-separated prefixes.
    [[ $(grep -c '^Environment=' "$conf") = $(grep -Ec '^Environment=RUNISLE_(BUSINESS|RESERVED)_CIDRS=[0-9.,/]*$' "$conf") ]] || return 1
    sed -n 's/^Environment=\(RUNISLE_.*\)/\1/p' "$conf"
}
uplink_conf(){
    cat <<'EOF'
[Unit]
Requires=runisle-uplink.service
After=runisle-uplink.service
[Service]
NetworkNamespacePath=/run/netns/runisle-uplink
Environment=RUNISLE_UPLINK=1
EOF
}
unit_conf(){
    cat deploy/single-node/$service
    printf 'Environment=RUNISLE_REPOSITORY_CLIENT_UID=%s\n' "$(id -u riapi)"
    if [[ ${1:-auto} = uplink || ( ${1:-auto} = auto && -e $net/80-runisle-uplink.conf ) ]];then
        uplink_conf
        echo "EnvironmentFile=$limits"
    else
        # A fresh site has no dedicated egress until explicitly provisioned.
        echo PrivateNetwork=yes
    fi
}
check_files(){
    identity
    bash "$git" verify
    if [[ -e $net/80-runisle-uplink.conf ]];then
        [[ -f $limits && ! -L $limits && $(stat -c %u:%g:%a:%h "$limits") = 0:0:600:1 ]]
        limits_conf|cmp -s - "$limits"
    fi
    owned "$unit"; unit_conf|cmp -s - "$unit"
    for f in "${clients[@]}";do owned "$f";client_conf|cmp -s - "$f";done
}
check(){
    check_files
    local pid
    systemctl is-active --quiet "$service"
    pid=$(systemctl show "$service" -p MainPID --value)
    [[ $pid -gt 1 && /proc/$pid/exe -ef /usr/local/bin/runisle && ! /proc/$pid/ns/net -ef /proc/1/ns/net ]]
    if [[ -e $net/80-runisle-uplink.conf ]];then
        [[ /proc/$pid/ns/net -ef /run/netns/runisle-uplink ]]
    fi
    [[ -S $sock && ! -L $sock && $(stat -c %U:%G:%a "$sock") = rirepo:riapi:660 ]]
    [[ $(stat -c %U:%G:%a "$run") = rirepo:riapi:750 && $(stat -c %U:%a "$run/tmp") = rirepo:700 ]]
}
publish(){
    local dest=$1 maker=$2
    absent "$dest"; absent "$dest.next"
    (set -C; "$maker" >"$dest.next")
    chmod "${3:-0644}" "$dest.next";mv -Tn "$dest.next" "$dest"
    restorecon "$dest"
}
# Offline only. Copy the verified Host binding, never provision an interface.
sync_uplink(){
    local t pid backup mode=private drop=$net/80-runisle-uplink.conf conf=$net/85-runisle-limits.conf
    for t in runisle-api runisle-worker "$service";do
        [[ $(systemctl show "$t" -p ActiveState --value) = inactive ]]
    done
    identity; bash "$git" verify
    owned "$unit";absent "$unit.next";absent "$unit.d";absent "$limits.next"
    for t in "${clients[@]}";do owned "$t";client_conf|cmp -s - "$t";done
    if absent "$limits";then
        unit_conf private|cmp -s - "$unit"
    else
        [[ -f $limits && ! -L $limits && $(stat -c %u:%g:%a:%h "$limits") = 0:0:600:1 ]]
        unit_conf uplink|cmp -s - "$unit"
    fi
    systemctl is-active --quiet runisle-native-host
    pid=$(systemctl show runisle-native-host -p MainPID --value)
    [[ $pid -gt 1 && /proc/$pid/exe -ef /usr/local/bin/runisle-native-host && -z $(ip -4 route show default) ]]
    if ! absent "$drop";then
        owned "$drop";uplink_conf|cmp -s - "$drop"
        [[ /proc/$pid/ns/net -ef /run/netns/runisle-uplink && ! /proc/$pid/ns/net -ef /proc/1/ns/net ]]
        [[ -f $conf && ! -L $conf && $(stat -c %u:%g:%a:%h "$conf") = 0:0:600:1 ]]
        # A changed drop-in must already have been applied to Host.
        limits_conf | LC_ALL=C sort | cmp -s - <(tr '\0' '\n' <"/proc/$pid/environ" | grep -E '^RUNISLE_(BUSINESS|RESERVED)_CIDRS=' | LC_ALL=C sort)
        mode=uplink
    else
        [[ /proc/$pid/ns/net -ef /proc/1/ns/net ]]
    fi
    backup=$(mktemp -d "$state/network.XXXXXXXX")
    cp -p "$unit" "$backup/"
    if ! absent "$limits";then cp -p "$limits" "$backup/";fi
    (set -C; unit_conf "$mode" >"$unit.next")
    chmod 0644 "$unit.next"
    if [[ $mode = uplink ]];then
        (set -C; limits_conf >"$limits.next")
        mv -T "$limits.next" "$limits";restorecon "$limits"
    fi
    mv -T "$unit.next" "$unit";restorecon "$unit"
    if [[ $mode = private ]] && ! absent "$limits";then mv -T "$limits" "$backup/former.env";fi
    check_files
    systemctl daemon-reload
    echo "Repository binding synchronized ($mode); previous files retained under $backup."
}
case "$1" in
 sync-uplink) sync_uplink ;;
 preflight) prereqs ;;
 prepare) prepare "$2" ;;
 prepare-fresh) prepare "$2" "$3" ;;
 start)
    prereqs;identity
    [[ $(id -u riapi) = 1477 && $(id -g riapi) = 1477 ]]
    if [[ -e $net/80-runisle-uplink.conf ]];then publish "$limits" limits_conf 0600;fi
    publish "$unit" unit_conf
    for f in "${clients[@]}";do
        dir=${f%/*}
        if absent "$dir";then mkdir -m755 "$dir";fi
        [[ ! -L $dir && $(stat -c %u:%g:%a "$dir") = 0:0:755 ]]
        publish "$f" client_conf
    done
    check_files
    systemctl daemon-reload
    systemctl start "$service"
    for n in {1..80};do [[ -S $sock ]] && break;sleep .25;done
    check ;;
 check) check ;;
 detach)
    # No admission, no repository records. Preserve keys and all failed files.
    b=$2
    [[ $b =~ ^/root/ri-upgrade-[A-Za-z0-9_-]{4,64}$ && -d $b/failed && ! -e $b/admitted ]]
    for t in api worker;do [[ $(systemctl show runisle-$t -p ActiveState --value) = inactive ]];done
    if ! absent "$unit";then
        owned "$unit";unit_conf |cmp -s - "$unit"
        systemctl stop "$service"
        [[ $(systemctl show "$service" -p ActiveState --value) = inactive ]]
    fi
    for f in "${clients[@]}";do
        if ! absent "$f";then
            owned "$f";client_conf|cmp -s - "$f"
            mv "$f" "$b/failed/$(basename "${f%/*}").conf"
        fi
    done
    if ! absent "$limits";then
        limits_conf|cmp -s - "$limits"
        mv "$limits" "$b/failed/"
    fi
    if ! absent "$unit";then mv "$unit" "$b/failed/";fi
    systemctl daemon-reload ;;
 *) exit 2 ;;
esac
