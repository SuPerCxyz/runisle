#!/bin/bash
# Source only from the installer or upgrade after verifying the release manifest.
# Site-specific drop-ins and the previous factory are never overwritten.
output_name=zz-runisle-output.conf
output_factory=/opt/runisle/image-factory-0074
output_services=(native-host api worker)
output_file(){
    printf '/etc/systemd/system/runisle-%s.service.d/%s\n' "$1" "$output_name"
}
output_environment(){
    printf '[Service]\nEnvironment=RUNISLE_OUTPUT_AGENT_SHA256=%s\n' "$(sha256sum "$bundle/output-guest-agent"|cut -d' ' -f1)"
    if [[ $1 = native-host ]];then
        echo "Environment=RUNISLE_NATIVE_IMAGE_FACTORY=$output_factory/image-factory.json"
    fi
}
output_preflight(){
    local unit file
    command -v debugfs >/dev/null
    [[ ! -e $output_factory && ! -L $output_factory ]]
    for unit in "${output_services[@]}";do
        file=$(output_file "$unit")
        [[ ! -e $file && ! -L $file && ! -L ${file%/*} ]]
    done
}
output_install(){
    local unit file
    output_preflight
    bash scripts/single-node/image-factory.sh "$bundle" "$output_factory"
    restorecon -R "$output_factory"
    for unit in "${output_services[@]}";do
        file=$(output_file "$unit")
        [[ -d ${file%/*} && $(stat -c %u:%g "${file%/*}") = 0:0 ]]
        (set -C;output_environment "$unit" >"$file")
        chmod 0644 "$file"
        restorecon "$file"
    done
    output_check
}
output_check(){
    local file unit
    for unit in "${output_services[@]}";do
        file=$(output_file "$unit")
        [[ ! -L $file && -f $file && $(stat -c %u:%g:%a:%h "$file") = 0:0:644:1 ]]
        output_environment "$unit" | cmp -s - "$file"
    done
    bash scripts/single-node/image-factory.sh "$bundle" "$output_factory" verify
}
output_running(){
    local unit pid digest
    digest=$(sha256sum "$bundle/output-guest-agent"|cut -d' ' -f1)
    for unit in "$@";do
        pid=$(systemctl show "runisle-$unit" -p MainPID --value)
        [[ $pid -gt 1 ]]
        grep -zFxq "RUNISLE_OUTPUT_AGENT_SHA256=$digest" "/proc/$pid/environ"
        if [[ $unit = native-host ]];then
            grep -zFxq "RUNISLE_NATIVE_IMAGE_FACTORY=$output_factory/image-factory.json" "/proc/$pid/environ"
        fi
    done
}
output_rollback(){
    local unit file
    for unit in "${output_services[@]}";do
        file=$(output_file "$unit")
        [[ ! -L $file ]]
        if [[ -e $file ]];then
            output_environment "$unit" | cmp -s - "$file"
            mv -T "$file" "$b/failed/$unit-$output_name"
        fi
    done
    [[ ! -L $output_factory ]]
    if [[ -d $output_factory ]];then
        mv -T "$output_factory" "$b/failed/image-factory-0074"
    fi
    systemctl daemon-reload
    output_preflight
}
