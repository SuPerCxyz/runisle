#!/usr/bin/env bash
# Only the two local smoke tests create these --rm containers and anonymous PGDATA volumes.
runisle_stop_test_postgres() {
    local cid=$1 metadata volume containers volumes attempt
    [[ -n "$cid" ]] || return 0
    [[ "$cid" =~ ^[0-9a-f]{64}$ ]] || return 1
    metadata=$(docker container inspect --format '{{.Id}} {{.HostConfig.AutoRemove}} {{len .Mounts}}{{range .Mounts}} {{.Type}} {{.Destination}} {{.Name}}{{end}}' "$cid") || return 1
    volume=${metadata##* }
    [[ "$volume" =~ ^[0-9a-f]{64}$ && "$metadata" == "$cid true 1 volume /var/lib/postgresql/data $volume" ]] || return 1

    # AutoRemove owns the volume. Forcing container removal can leave PGDATA behind.
    docker stop --time 5 "$cid" >/dev/null || return 1
    for attempt in {1..20}; do
        containers=$(docker ps -aq --no-trunc --filter "id=$cid") || return 1
        volumes=$(docker volume ls -q --filter "name=^$volume$") || return 1
        [[ -z "$containers" && -z "$volumes" ]] && return 0
        sleep 0.1
    done
    printf '%s\n' 'Test PostgreSQL cleanup could not be confirmed.' >&2
    return 1
}
