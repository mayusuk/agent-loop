#!/bin/sh
# The handler container's entry in a docker run (work plan #164 D1, D2, D5).
# It loads the run's secrets file (GH_TOKEN and the passed-on worker
# variables), removes it, waits until the credential relay and the egress
# tunnel listen, and then runs the handler.
set -e
d=/tmp/agent-loop
if [ -f "$d/env" ]; then
	. "$d/env"
	rm -f "$d/env"
fi
i=0
while [ ! -S "$d/git.sock" ] || [ ! -e "$d/tunnel.ready" ]; do
	i=$((i + 1))
	if [ "$i" -gt 300 ]; then
		echo "agent-loop: the run's credential helper or egress tunnel didn't start" >&2
		exit 125
	fi
	sleep 0.1
done
exec "$@"
