#!/bin/bash
# First-time enablement after a consistent backup, with API and worker stopped.
set +x
set -euo pipefail
umask 077
ulimit -c 0
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
[[ $EUID = 0 && $# = 1 && $1 == --enable-studio ]]
/usr/local/sbin/runisle-node-check
for service in api worker; do
    [[ $(systemctl show "runisle-$service" -p ActiveState --value) = inactive ]]
done
systemctl is-active --quiet runisle-postgres
origins=$(python3 -IB -c '
import ipaddress,sys
raw=sys.stdin.buffer.read(2049)
if not raw.endswith(b"\n") or len(raw)>2048: sys.exit(2)
names=raw[:-1].decode("ascii").split(",")
if not 2<=len(names)<=16 or len(set(names))!=len(names): sys.exit(2)
hosts=set()
for name in names:
    host=name.removeprefix("https://").removesuffix(":18899")
    if name!="https://"+host+":18899": sys.exit(2)
    if host not in ("localhost","127.0.0.1"):
        ip=ipaddress.IPv4Address(host)
        if not any(ip in ipaddress.ip_network(net) for net in ("10.0.0.0/8","172.16.0.0/12","192.168.0.0/16")): sys.exit(2)
    hosts.add(host)
if not {"localhost","127.0.0.1"}<=hosts: sys.exit(2)
print(",".join(names))
')
admin=$(chroot --userspec=70:70 /opt/runisle-postgres /usr/local/bin/psql -X -qAt -v ON_ERROR_STOP=1 \
    -h /var/lib/postgresql -U postgres -d runisle <<'SQL'
BEGIN READ ONLY;
SELECT m.user_id FROM tenant_memberships m JOIN audit_logs a ON a.tenant_id=m.tenant_id AND a.actor_id=m.user_id
WHERE m.tenant_id='studio' AND a.action='tenant.bootstrap' AND a.outcome='created'
AND a.resource_id=m.tenant_id AND m.role='admin' AND m.revoked_at IS NULL;
COMMIT;
SQL
)
[[ $admin =~ ^[a-zA-Z0-9_-]{1,128}$ ]]
dir=/var/lib/runisle/private-web
unit=/etc/systemd/system/runisle-api.service.d/web-login.conf
[[ ! -e $unit && ! -L $unit ]]
set -C
cd /var/lib/runisle
app() {
    setpriv --reuid=riapi --regid=riapi --clear-groups --no-new-privs env -i HOME=/var/lib/runisle \
        PATH=/usr/local/bin:/usr/bin:/bin RUNISLE_DATABASE_URL_FILE=/var/lib/runisle/db \
        RUNISLE_OBJECT_DIR=/var/lib/runisle/objects "$@"
}
app mkdir -m 0700 "$dir"
app bash -c 'set -C; openssl rand -hex 32 >private-web/proxy.hex'
app /usr/local/bin/runisle init-web-admin studio "$admin" "$dir/admin.json" >/dev/null
for key in proxy.hex admin.json; do
    [[ $(stat -c %u:%g:%a:%h "$dir/$key") = 1477:1477:600:1 ]]
done
cat >"$unit" <<UNIT
[Service]
Environment=RUNISLE_WEB_LOGIN_TENANT=studio
Environment=RUNISLE_WEB_LOGIN_ORIGINS=$origins
Environment=RUNISLE_WEB_PROXY_TOKEN_FILE=$dir/proxy.hex
UNIT
chmod 0644 "$unit"
restorecon "$unit"
systemctl daemon-reload
