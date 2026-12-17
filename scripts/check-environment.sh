#!/usr/bin/env bash
set -euo pipefail

if [[ $# -gt 0 ]]; then
    [[ $# -eq 2 && $1 == --single-disk ]] || { echo 'Usage: check-environment.sh [--single-disk STATE_DIR]' >&2; exit 2; }
    exec bash "$(dirname -- "$0")/control-plane.sh" check-disk "$2"
fi

python3 - <<'PY'
import fcntl
import json
import os
import platform
import shutil
import subprocess


def command(program, *args):
    if not shutil.which(program):
        return None
    try:
        run = subprocess.run([program, *args], check=True, capture_output=True, text=True, timeout=6)
        return run.stdout.strip()
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
        return None


def device(path, probe=None):
    try:
        with open(path, 'r+b', buffering=0) as handle:
            if probe is not None:
                return {'accessible': True, 'api_version': fcntl.ioctl(handle, probe, 0)}
            return {'accessible': True}
    except OSError as err:
        return {'accessible': False, 'errno': err.errno}


with open('/proc/meminfo') as memory:
    available_kib = next(int(row.split()[1]) for row in memory if row.startswith('MemAvailable:'))

disk = shutil.disk_usage('.')
print(json.dumps({
    'system': platform.system(), 'kernel': platform.release(), 'architecture': platform.machine(),
    'page_size': os.sysconf('SC_PAGE_SIZE'), 'cpu_count': os.cpu_count(),
    'available_memory_kib': available_kib, 'free_disk_bytes': disk.free,
    'cgroup_v2': os.path.isfile('/sys/fs/cgroup/cgroup.controllers'),
    'kvm': device('/dev/kvm', 0xAE00),  # Linux KVM_GET_API_VERSION
    'tun': device('/dev/net/tun'),
    'go': command('go', 'version'), 'node': command('node', '--version'), 'pnpm': command('pnpm', '--version'),
    'docker': command('docker', 'version', '--format', '{{.Server.Version}}'),
    'docker_compose': command('docker', 'compose', 'version', '--short'),
    'firecracker': command('firecracker', '--version'), 'jailer': command('jailer', '--version'),
}, indent=2))
PY
