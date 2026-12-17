#!/bin/bash
# Only a validated, pinned release's stock ext4 is eligible. Never a tenant root.
set +x
set -euo pipefail
umask 077
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
base=/usr/local/libexec/runisle/git
files(){
cat <<'FILES'
2a8c18fbf43da9f692d75474c72bea9dfd796c260b0f3dfe456376abc3bbd668 usr/bin/git
1cd555ac46b7887edeaf3c42aac5408c8135e52f6b37870da2cf82d5fe14e829 lib/x86_64-linux-gnu/ld-linux-x86-64.so.2
d8db8739a1633c972cec6a4fe0566bdcec6fd088f98723492ab0361f66238f75 lib/x86_64-linux-gnu/libc.so.6
e00576d71d81d3ba0cfa4903c835a44a8723aac96f72f79ff75200b4cff9071b lib/x86_64-linux-gnu/libpcre2-8.so.0
9b64150b28505a33d6bc3ecf709c279f6de97a1c184dbda65d06ee4537f6d286 lib/x86_64-linux-gnu/libz.so.1
FILES
}
wrapper(){
    cat <<'EOF'
#!/bin/sh
set -eu
unset LD_LIBRARY_PATH LD_PRELOAD LD_AUDIT
root=/usr/local/libexec/runisle/git
lib=$root/lib/x86_64-linux-gnu
export GIT_EXEC_PATH=$root/bin
case "$0" in
 */git-upload-pack) set -- upload-pack "$@" ;;
esac
exec "$lib/ld-linux-x86-64.so.2" --library-path "$lib" "$root/usr/bin/git" "$@"
EOF
}
verify(){
    (cd "$base";files | sha256sum --quiet -c -)
    for bin in git git-upload-pack;do wrapper | cmp -s - "$base/bin/$bin";done
    [[ -z $(find "$base" ! -user root -o ! -group root -o ! \( -type d -o -type f \) -o -perm /022) ]]
    [[ $("$base/bin/git" --version) = 'git version 2.43.0' ]]
}
[[ $EUID = 0 ]]
case "$1" in
 verify) verify ;;
 install)
    [[ $2 = /* && -f $2 && ! -L $2 && ! -e $base && ! -L $base ]]
    expected=6208bcc95e4b6b50912a57e24d24adce06c6005d4d3cb28eaa34eb18ad8f0d70
    if [[ $# = 3 ]];then
        # A fresh prepare has its own ext4 UUID. Accept only the root of that
        # exact validated release, and still require all five fixed Git digests.
        [[ $2 = */root.ext4 && $3 =~ ^[0-9a-f]{64}$ && $(cat /etc/runisle/bundle.sha256) = "$3" ]]
        python3 -IB scripts/single-node/node.py verify "${2%/*}" "$3"
        expected=$(awk '$2=="root.ext4" {print $1}' "${2%/*}/SHA256SUMS")
    fi
    [[ $expected =~ ^[0-9a-f]{64}$ && $(sha256sum <"$2"|cut -d' ' -f1) = "$expected" ]]
    for p in /usr/local/libexec /usr/local/libexec/runisle;do
        if [[ ! -e $p ]];then mkdir -m755 "$p";fi
        [[ ! -L $p && $(stat -c %u:%g:%a "$p") = 0:0:755 ]]
    done
    mkdir -m755 "$base" "$base/bin" "$base/usr" "$base/usr/bin" "$base/lib" "$base/lib/x86_64-linux-gnu"
    while read -r digest name;do
        debugfs -R "dump /$name $base/$name" "$2" >/dev/null
        [[ $(sha256sum <"$base/$name"|cut -d' ' -f1) = "$digest" ]]
        chmod 0555 "$base/$name"
    done < <(files)
    for bin in git git-upload-pack;do wrapper >"$base/bin/$bin";chmod 0555 "$base/bin/$bin";done
    restorecon -R "$base"
    verify ;;
 *) exit 2 ;;
esac
