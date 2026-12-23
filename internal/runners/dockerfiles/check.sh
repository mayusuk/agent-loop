#!/bin/sh
# The container's entry in an environment check (TECHNICAL-SPEC §7.2). It has
# no secrets and no credential relay: it waits only for the egress tunnel, and
# leaves a mark that tells the command's own exit 125 from its own.
d=/tmp/agent-loop
i=0
while [ ! -e "$d/tunnel.ready" ]; do
	i=$((i + 1))
	if [ "$i" -gt 300 ]; then
		echo "agent-loop: the environment check's egress tunnel didn't start" >&2
		exit 125
	fi
	sleep 0.1
done
: >"$d/started" || exit 125
exec "$@"
