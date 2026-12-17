#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077
ulimit -c 0
[[ $(id -u) = 0 && $# = 3 && $1 =~ ^(preflight|install)$ && $2 = /* && $3 =~ ^[0-9a-f]{64}$ ]]
[[ -c /dev/net/tun && -x /usr/sbin/ip ]]
bundle=$2
node=scripts/single-node/node.py
source scripts/single-node/output-agent.sh
services=deploy/single-node
units=/etc/systemd/system
for tool in chroot openssl setpriv restorecon python3 getent groupadd useradd curl tar systemctl \
    mkfs.ext4 systemd-run systemd-analyze findmnt ss; do command -v "$tool" >/dev/null; done
python3 -IB "$node" verify "$bundle" "$3"
python3 -IB "$node" fresh
output_preflight
bash scripts/single-node/repository-service.sh preflight
if [[ $1 = preflight ]]; then echo 'Fresh Rocky VM and bundle checks passed.'; exit 0; fi
phase=provisioning
trap 'echo "Installation halted during $phase. Keep all files, diagnose the dedicated VM before continuing." >&2' ERR

# First successful mkdir also excludes concurrent installs. No reset or implicit re-enrolment.
mkdir -m 0700 /etc/runisle /opt/runisle
printf '%s\n' "$3" > /etc/runisle/bundle.sha256
for row in 70:ridb 1477:riapi; do
    num=${row%:*}
    user=${row#*:}
    groupadd -r -g "$num" "$user"
    useradd -r -u "$num" -g "$user" --no-create-home -d /nonexistent --shell /sbin/nologin "$user"
done
phase=database
pg=/opt/runisle-postgres
mkdir -m 0700 "$pg"
tar --no-same-owner -xpzf "$bundle/pg-root.tar.gz" -C "$pg"
chmod 0755 "$pg"
test "$(stat -c %d "$pg")" = "$(stat -c %d /)"
test ! -L "$pg/var/lib/postgresql" && test ! -L "$pg/usr/local/bin/postgres"
if [[ -e "$pg/var/lib/postgresql/data" ]]; then
    [[ -d "$pg/var/lib/postgresql/data" && ! -L "$pg/var/lib/postgresql/data" ]]
    [[ -z $(ls -A "$pg/var/lib/postgresql/data") ]]
fi
chown 70:70 "$pg/var/lib/postgresql"
chmod 0700 "$pg/var/lib/postgresql"
chmod 1777 "$pg/tmp"
install -m 0700 -o 70 -g 70 -d "$pg/var/lib/postgresql/data"
[[ $(chroot --userspec=70:70 "$pg" /usr/local/bin/postgres --version) = 'postgres (PostgreSQL) 17.12' ]]
(
    set -C
    openssl rand -hex 32 > "$pg/var/lib/postgresql/.bootstrap"
)
chown 70:70 "$pg/var/lib/postgresql/.bootstrap"
systemd-run --quiet --wait --pipe --collect -p RootDirectory="$pg" -p MountAPIVFS=yes -p User=ridb -p Group=ridb \
    -p LimitCORE=0 -E LC_ALL=C -E PATH=/usr/local/bin:/bin:/usr/bin /usr/local/bin/initdb --no-instructions \
    -D /var/lib/postgresql/data --encoding=UTF8 --locale=C --username=postgres --pwfile=/var/lib/postgresql/.bootstrap \
    --auth-local=peer --auth-host=scram-sha-256
rm -- "$pg/var/lib/postgresql/.bootstrap"
cluster=$(chroot --userspec=70:70 "$pg" /usr/local/bin/pg_controldata /var/lib/postgresql/data |
    awk '/Database system identifier:/ {print $NF}')
[[ $cluster =~ ^[0-9]+$ ]]
install -m 0644 "$services/runisle-postgres.service" "$units/"
restorecon "$units/runisle-postgres.service"
systemctl daemon-reload
systemctl start runisle-postgres.service
for i in {1..120}; do
    if chroot --userspec=70:70 "$pg" /usr/local/bin/pg_isready -q -h /var/lib/postgresql -U postgres -d postgres; then break; fi
    [[ $i != 120 ]] || exit 1
    sleep .25
done
local_sql() {
    chroot --userspec=70:70 "$pg" /usr/local/bin/psql -h /var/lib/postgresql -U postgres -X -qAt -v ON_ERROR_STOP=1 -d postgres "$@"
}
[[ $(local_sql -c 'SELECT system_identifier FROM pg_control_system()') = "$cluster" ]]
[[ $(local_sql -c "SELECT 1 FROM pg_roles WHERE rolname='runisle'") = "" ]]
[[ $(local_sql -c "SELECT 1 FROM pg_database WHERE datname='runisle'") = "" ]]
install -d -m 0700 -o riapi -g riapi /var/lib/runisle /var/lib/runisle/objects /var/lib/runisle/image-store
password=$(openssl rand -hex 33)
[[ "$password" =~ ^[0-9a-f]{66}$ ]]
printf 'postgres://runisle:%s@127.0.0.1:5432/runisle?sslmode=disable\n' "$password" > /var/lib/runisle/db
chown riapi:riapi /var/lib/runisle/db
# psql never receives the generated credential as an argument, an environment variable or a log.
printf '%s\n' "CREATE ROLE runisle LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD '$password';" \
    'CREATE DATABASE runisle OWNER runisle;' 'REVOKE CONNECT ON DATABASE runisle FROM PUBLIC;' |
    local_sql >/dev/null 2>&1
unset password

phase=native
for name in firecracker jailer; do install -m 0500 "$bundle/$name" /opt/runisle/; done
for name in root.ext4 work.ext4 marker vmlinux; do install -m 0400 "$bundle/$name" /opt/runisle/; done
install -m 0500 "$bundle/runisle-native-host" /usr/local/bin/
install -m 0555 "$bundle/runisle" /usr/local/bin/
install -m 0500 "$services/cgroup.sh" /usr/local/sbin/runisle-prepare
install -m 0555 "$services/identity.sh" /usr/local/sbin/runisle-identity
install -m 0500 "$node" /usr/local/sbin/runisle-node-check
install -m 0644 deploy/runisle-native-host.service "$services/runisle-cgroup.service" "$units/"
mkdir -m 0755 "$units/runisle-native-host.service.d"
printf '%s\n' '[Unit]' Requires=runisle-cgroup.service After=runisle-cgroup.service > "$units/runisle-native-host.service.d/host.conf"
mkdir -m0755 "$units"/runisle-{api,worker}.service.d
output_install
printf '%s\n' '[Service]' 'Environment=RUNISLE_NATIVE_IMAGE_FACTORY=/opt/runisle/image-factory-0074/image-factory.json' > "$units/runisle-native-host.service.d/factory.conf"
chmod 0644 "$units/runisle-native-host.service.d/factory.conf"
(set -C; printf '%s\n' '[Service]' 'Environment=RUNISLE_NATIVE_EGRESS=1' > "$units/runisle-native-host.service.d/70-runisle-egress.conf")
chmod 0644 "$units/runisle-native-host.service.d/70-runisle-egress.conf"
python3 -IB "$node" configure
restorecon /usr/local/sbin/runisle-{prepare,identity,node-check} /usr/local/bin/runisle{,-native-host} \
    "$units"/runisle-{native-host,cgroup}.service "$units"/runisle-native-host.service.d{,/*}
restorecon -R /etc/runisle /opt/runisle
bash scripts/single-node/cgroup-boot.sh stage
systemd-analyze verify "$units"/runisle-{native-host,cgroup}.service
systemctl daemon-reload
systemctl start runisle-native-host.service
for i in {1..120}; do
    [[ ! -S /run/runisle-native/control.sock ]] || break
    [[ $i != 120 ]] || exit 1
    sleep .25
done
[[ $(stat -c %u:%g:%a /run/runisle-native/control.sock) = 0:1477:660 ]]
web=/opt/runisle-web
mkdir -m 0755 "$web" "$web/assets"
python3 -IB "$node" bind
/usr/local/sbin/runisle-node-check

phase=control
install -m 0644 "$bundle/web/index.html" "$web/"
install -m 0644 "$bundle/web/assets/"* "$web/assets/"
agent=$(sha256sum "$bundle/guest-agent" | cut -d' ' -f1)
cat >/etc/runisle/worker.env <<UNIT
RUNISLE_DATABASE_URL_FILE=/var/lib/runisle/db
RUNISLE_OBJECT_DIR=/var/lib/runisle/objects
RUNISLE_NATIVE_SOCKET=/run/runisle-native/control.sock
RUNISLE_NATIVE_TENANT=studio
RUNISLE_NATIVE_INSTANCE=rocky-local
RUNISLE_IMAGE_STORE=/var/lib/runisle/image-store
RUNISLE_NATIVE_TEMPLATE_REVISION=go-git-v4-local
RUNISLE_NATIVE_GUEST_AGENT_SHA256=$agent
RI_OBJECT_INODE=$(stat -c %i /var/lib/runisle/objects)
UNIT
install -m 0644 "$services"/runisle-{disk,api,worker}.service "$units/"
pg_vendor=$(systemctl show runisle-postgres.service -p DropInPaths --value)
for path in $pg_vendor; do
    [[ $path == /usr/lib/systemd/system/service.d/*.conf && -f $path && ! -L $path && $(stat -c %u "$path") = 0 ]]
done
for service in postgres native-host api worker; do
    drop="$units/runisle-$service.service.d"
    if [[ $service = postgres ]]; then mkdir -m 0755 "$drop"; fi
    printf '%s\n' '[Unit]' Requires=runisle-disk.service After=runisle-disk.service >"$drop/disk.conf"
    chmod 0644 "$drop/disk.conf"
    restorecon -R "$drop"
done
restorecon "$units"/runisle-{disk,worker,api}.service /etc/runisle/{worker.env,single-node.json}
restorecon -R "$web"
systemctl daemon-reload
# systemd-analyze verify resolves ExecStart on the outer root. For this
# RootDirectory service verify the actual image paths and loaded process.
[[ $(systemctl show runisle-postgres.service -p LoadState --value) = loaded ]]
[[ $(systemctl show runisle-postgres.service -p RootDirectory --value) = "$pg" ]]
pg_expected="$units/runisle-postgres.service.d/disk.conf $pg_vendor"
pg_loaded=$(systemctl show runisle-postgres.service -p DropInPaths --value)
[[ $(printf '%s\n' $pg_loaded | sort) = "$(printf '%s\n' $pg_expected | sort)" ]]
pg_pid=$(systemctl show runisle-postgres.service -p MainPID --value)
[[ $pg_pid =~ ^[1-9][0-9]+$ && /proc/$pg_pid/root -ef "$pg" && /proc/$pg_pid/exe -ef "$pg/usr/local/bin/postgres" ]]
[[ -x "$pg/usr/local/bin/pg_controldata" && $(local_sql -c 'SELECT system_identifier FROM pg_control_system()') = "$cluster" ]]
systemd-analyze verify --recursive-errors=no "$units"/runisle-{native-host,disk,worker,api}.service
app() {
    (cd /var/lib/runisle && setpriv --reuid=riapi --regid=riapi --clear-groups --no-new-privs env -i \
        HOME=/var/lib/runisle PATH=/usr/local/bin:/usr/bin:/bin RUNISLE_DATABASE_URL_FILE=/var/lib/runisle/db \
        RUNISLE_OBJECT_DIR=/var/lib/runisle/objects /usr/local/bin/runisle "$@")
}
app migrate
phase=bootstrap
# The administrative token is printed only to the private root-owned file.
(
    set -C
    app init-admin studio RunIsle Administrator > /etc/runisle/initial-admin.json
)
[[ $(stat -c %a:%u:%h /etc/runisle/initial-admin.json) = 600:0:1 ]]
phase=repository
bash scripts/single-node/repository-service.sh prepare-fresh "$bundle/root.ext4" "$3"
bash scripts/single-node/repository-service.sh start
phase=startup
systemctl enable runisle-{postgres,native-host,worker,api}.service
systemctl start runisle-worker.service runisle-api.service
for i in {1..80}; do
    if curl --noproxy '*' -fsS --max-time 2 http://127.0.0.1:8080/readyz >/dev/null 2>&1; then break; fi
    [[ $i != 80 ]] || exit 1
    sleep .25
done
curl --noproxy '*' -fsS --max-time 3 http://127.0.0.1:8080/ | cmp -s - "$web/index.html"
bash scripts/install-v4-single.sh status
output_running native-host api worker
echo 'Admin file /etc/runisle/initial-admin.json (0600 root), initial validity 24h.'
